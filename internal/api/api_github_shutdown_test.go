package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homeagent/internal/broker"
	"homeagent/internal/daemon"
	"homeagent/internal/device"
	"homeagent/internal/githubsync"
	"homeagent/internal/registry"
)

func TestGitHubCredentialSync_EndToEndAPI(t *testing.T) {
	tempDir := t.TempDir()
	r, _ := registry.Open(filepath.Join(tempDir, "devices.json"))
	b := broker.New()

	// Fake GitHub Server
	fakeGitHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.URL.Path == "/login/device/code":
			_ = json.NewEncoder(w).Encode(githubsync.DeviceCodeResponse{
				DeviceCode:      "dc-100",
				UserCode:        "USER-100",
				VerificationURI: "https://github.com/login/device",
				ExpiresIn:       10,
				Interval:        1,
			})
		case req.URL.Path == "/login/oauth/access_token":
			_ = json.NewEncoder(w).Encode(githubsync.TokenResponse{
				AccessToken: "gho_test_mock_token_12345",
				TokenType:   "bearer",
				Scope:       "repo",
			})
		case req.URL.Path == "/user":
			_ = json.NewEncoder(w).Encode(githubsync.GitHubUser{
				Login: "tester",
				ID:    1122,
			})
		case req.URL.Path == "/user/keys" && req.Method == "POST":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":    556677,
				"title": "homeagent-dev-mac",
				"key":   "ssh-ed25519 AAAAC3Nza...",
			})
		case strings.HasPrefix(req.URL.Path, "/user/keys/") && req.Method == "DELETE":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer fakeGitHub.Close()

	ghClient := githubsync.NewClient(fakeGitHub.Client())
	ghClient.OAuthBase = fakeGitHub.URL
	ghClient.APIBase = fakeGitHub.URL

	ghSvc, err := githubsync.NewService(tempDir, ghClient, nil)
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}

	s := &Server{
		Registry:          r,
		Broker:            b,
		Token:             "secret",
		GitHubSyncService: ghSvc,
		Log:               slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	h := s.Handler()

	// 1. Initial status -> disconnected
	req := httptest.NewRequest("GET", "/api/v1/github/status", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("GET /api/v1/github/status: %d", w.Code)
	}
	var statusRes githubsync.StatusResponse
	_ = json.Unmarshal(w.Body.Bytes(), &statusRes)
	if statusRes.Connected {
		t.Fatalf("expected disconnected")
	}

	// 2. Start device-code flow
	req = httptest.NewRequest("POST", "/api/v1/github/auth/device-code", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("POST /api/v1/github/auth/device-code: %d", w.Code)
	}
	var devCode githubsync.DeviceCodeResponse
	_ = json.Unmarshal(w.Body.Bytes(), &devCode)
	if devCode.UserCode != "USER-100" {
		t.Fatalf("expected USER-100, got: %s", devCode.UserCode)
	}

	// Wait briefly for background poller to finish
	time.Sleep(1200 * time.Millisecond)

	if !ghSvc.IsConnected() {
		// Manually trigger if background poller didn't hit in time
		_, _ = ghSvc.PollAndSaveDeviceFlow(context.Background())
	}
	if !ghSvc.IsConnected() {
		t.Fatalf("expected GitHub service to be connected")
	}

	// Status should now be connected with redacted token
	req = httptest.NewRequest("GET", "/api/v1/github/status", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	_ = json.Unmarshal(w.Body.Bytes(), &statusRes)
	if !statusRes.Connected || statusRes.User.Login != "tester" {
		t.Fatalf("unexpected status: %+v", statusRes)
	}
	if !strings.HasPrefix(statusRes.RedactedToken, "gho_****") {
		t.Fatalf("expected redacted token, got: %s", statusRes.RedactedToken)
	}

	// 3. Register a device with GitHubSyncEnabled = false
	d := device.Device{ID: "dev-mac", Hostname: "dev-mac", OS: "darwin", Arch: "arm64", SSHUser: "u", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA", Addresses: []string{"192.168.1.10"}}
	_, _ = r.Save(d)

	ch, unsub := b.Subscribe("dev-mac")
	defer unsub()

	// 4. Try to register SSH key before enabling sync -> should be 403 Forbidden
	sshKeyBody := `{"public_key":"ssh-ed25519 AAAAC3Nza... test","fingerprint":"SHA256:abcd"}`
	req = httptest.NewRequest("POST", "/api/v1/devices/dev-mac/github/ssh-key", strings.NewReader(sshKeyBody))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden, got: %d", w.Code)
	}

	// 5. Enable GitHub Sync via PATCH /api/v1/devices/{id}
	patchBody := `{"github_sync_enabled":true}`
	req = httptest.NewRequest("PATCH", "/api/v1/devices/dev-mac", strings.NewReader(patchBody))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("PATCH status: %d (%s)", w.Code, w.Body.String())
	}

	// Verify broker received github_credentials_sync event
	select {
	case ev := <-ch:
		if ev.Type != "github_credentials_sync" {
			t.Fatalf("expected event github_credentials_sync, got: %s", ev.Type)
		}
		if !strings.Contains(ev.Data, "gho_test_mock_token_12345") {
			t.Fatalf("unexpected sync event data: %s", ev.Data)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for github_credentials_sync event")
	}

	// 6. Register SSH key after enabling sync -> 200 OK
	req = httptest.NewRequest("POST", "/api/v1/devices/dev-mac/github/ssh-key", strings.NewReader(sshKeyBody))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("POST ssh-key status: %d (%s)", w.Code, w.Body.String())
	}
	var keyResp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &keyResp)
	if keyResp["status"] != "ok" || keyResp["github_key_id"] != float64(556677) {
		t.Fatalf("unexpected ssh-key response: %+v", keyResp)
	}

	// 7. ACK with status "synced"
	ackBody := `{"module":"github_credentials","status":"synced","applied_version":1,"applied_hash":"h1","ssh_fingerprint":"SHA256:abcd"}`
	req = httptest.NewRequest("POST", "/api/v1/devices/dev-mac/ack", strings.NewReader(ackBody))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("ACK status: %d", w.Code)
	}

	devRecord, _ := r.Get("dev-mac")
	if devRecord.GitHubStatus != "synced" || devRecord.GitHubFingerprint != "SHA256:abcd" {
		t.Fatalf("unexpected device github status in registry: %+v", devRecord)
	}

	// 8. Disable GitHub Sync via PATCH -> receives github_credentials_revoke
	// Drain any pending sync events in channel first
	for len(ch) > 0 {
		<-ch
	}

	patchBody = `{"github_sync_enabled":false}`
	req = httptest.NewRequest("PATCH", "/api/v1/devices/dev-mac", strings.NewReader(patchBody))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("PATCH status: %d", w.Code)
	}

	select {
	case ev := <-ch:
		if ev.Type != "github_credentials_revoke" {
			t.Fatalf("expected event github_credentials_revoke, got: %s", ev.Type)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for github_credentials_revoke event")
	}

	// 9. Re-enable sync and test Disconnect
	for len(ch) > 0 {
		<-ch
	}
	patchBody = `{"github_sync_enabled":true}`
	req = httptest.NewRequest("PATCH", "/api/v1/devices/dev-mac", strings.NewReader(patchBody))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)

	// Consume sync event
	select {
	case ev := <-ch:
		if ev.Type != "github_credentials_sync" {
			t.Fatalf("expected github_credentials_sync, got: %s", ev.Type)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for sync on re-enable")
	}

	for len(ch) > 0 {
		<-ch
	}

	// Disconnect GitHub account
	req = httptest.NewRequest("POST", "/api/v1/github/disconnect", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("POST /api/v1/github/disconnect status: %d (%s)", w.Code, w.Body.String())
	}

	select {
	case ev := <-ch:
		if ev.Type != "github_credentials_revoke" {
			t.Fatalf("expected revoke event on disconnect, got: %s", ev.Type)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for revoke on disconnect")
	}
}

func TestShutdownEndpoint(t *testing.T) {
	r, _ := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	b := broker.New()
	s := &Server{
		Registry:       r,
		Broker:         b,
		Token:          "secret",
		AdminPublicKey: "ssh-ed25519 ADMIN",
		Log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	h := s.Handler()

	dev := device.Device{
		ID:        "dev-shutdown",
		Hostname:  "host-shutdown",
		OS:        "linux",
		Arch:      "amd64",
		SSHUser:   "root",
		SSHPort:   22,
		PublicKey: "ssh-ed25519 AAAA",
		Addresses: []string{"192.168.1.100"},
	}
	_, _ = r.Save(dev)

	// 1. Unauthorized -> 401
	req := httptest.NewRequest("POST", "/api/v1/devices/dev-shutdown/shutdown", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// 2. Non-existent device -> 404
	req = httptest.NewRequest("POST", "/api/v1/devices/nonexistent/shutdown", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", w.Code)
	}

	// 3. Device offline (no active SSE subscriber) -> 400 Bad Request
	req = httptest.NewRequest("POST", "/api/v1/devices/dev-shutdown/shutdown", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for offline device, got %d: %s", w.Code, w.Body.String())
	}

	// 4. Online device -> 200 OK and receives SSE event
	ch, unsub := b.Subscribe("dev-shutdown")
	defer unsub()

	reqBody := `{"reason":"test_shutdown_api","delay_seconds":2,"force":true}`
	req = httptest.NewRequest("POST", "/api/v1/devices/dev-shutdown/shutdown", strings.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", w.Code, w.Body.String())
	}

	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	if resp["status"] != "shutting_down" || resp["device_id"] != "dev-shutdown" {
		t.Fatalf("unexpected shutdown response: %+v", resp)
	}

	select {
	case ev := <-ch:
		if ev.Type != "shutdown" {
			t.Fatalf("expected shutdown event, got: %s", ev.Type)
		}
		var payload daemon.ShutdownPayload
		if err := json.Unmarshal([]byte(ev.Data), &payload); err != nil {
			t.Fatalf("failed to parse event data: %v", err)
		}
		if payload.Reason != "test_shutdown_api" || payload.DelaySeconds != 2 || !payload.Force {
			t.Fatalf("unexpected payload in event: %+v", payload)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for shutdown event")
	}
}

func TestResolveUpgradePayload_LoopbackHostRewrite(t *testing.T) {
	tempDir := t.TempDir()
	binName := "homeagent-agent-linux-amd64"
	binPath := filepath.Join(tempDir, binName)
	if err := os.WriteFile(binPath, []byte("dummy-binary-content"), 0755); err != nil {
		t.Fatal(err)
	}

	s := &Server{
		DownloadsDir: tempDir,
	}

	dev := device.Device{
		ID:   "dev-remote-1",
		OS:   "linux",
		Arch: "amd64",
	}

	// 1. Request with 127.0.0.1:8888
	req := httptest.NewRequest("POST", "/api/v1/devices/upgrade-all", nil)
	req.Host = "127.0.0.1:8888"

	payload, err := s.ResolveUpgradePayload(dev, UpgradeRequest{}, req)
	if err != nil {
		t.Fatalf("ResolveUpgradePayload failed: %v", err)
	}

	// Host should NOT be 127.0.0.1 if LAN IP is detected
	if strings.Contains(payload.URL, "127.0.0.1") && detectPrimaryLANIP() != "" {
		t.Fatalf("expected loopback 127.0.0.1 to be rewritten to LAN IP, got: %s", payload.URL)
	}

	// 2. Request with explicit non-loopback host header
	req2 := httptest.NewRequest("POST", "/api/v1/devices/upgrade-all", nil)
	req2.Host = "192.168.1.100:9999"

	payload2, err := s.ResolveUpgradePayload(dev, UpgradeRequest{}, req2)
	if err != nil {
		t.Fatalf("ResolveUpgradePayload failed: %v", err)
	}
	if !strings.HasPrefix(payload2.URL, "http://192.168.1.100:9999/downloads/") {
		t.Fatalf("expected explicit host to be preserved, got: %s", payload2.URL)
	}
}
