package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homeagent/internal/broker"
	"homeagent/internal/device"
	"homeagent/internal/registry"
)

func TestWakeDevice(t *testing.T) {
	r, _ := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	b := broker.New()
	s := &Server{Registry: r, Broker: b, Token: "secret", AdminPublicKey: "ssh-ed25519 ADMIN", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	h := s.Handler()

	devWithMAC := device.Device{
		ID:        "dev-wol",
		Hostname:  "win-box",
		MAC:       "02:00:00:11:22:33",
		OS:        "windows",
		Arch:      "amd64",
		SSHUser:   "user",
		SSHPort:   22,
		PublicKey: "ssh-ed25519 KEY1",
		Addresses: []string{"192.168.1.100"},
	}
	devNoMAC := device.Device{
		ID:        "dev-nomac",
		Hostname:  "nomac-box",
		OS:        "linux",
		Arch:      "amd64",
		SSHUser:   "user",
		SSHPort:   22,
		PublicKey: "ssh-ed25519 KEY2",
		Addresses: []string{"192.168.1.101"},
	}
	_, _ = r.Save(devWithMAC)
	_, _ = r.Save(devNoMAC)

	// 1. Unauthorized
	req := httptest.NewRequest("POST", "/api/v1/devices/dev-wol/wake", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// 2. Non-existent device -> 404
	req = httptest.NewRequest("POST", "/api/v1/devices/nonexistent/wake", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", w.Code)
	}

	// 3. Device without MAC -> 400
	req = httptest.NewRequest("POST", "/api/v1/devices/dev-nomac/wake", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}

	// 4. Invalid broadcast address -> 400
	req = httptest.NewRequest("POST", "/api/v1/devices/dev-wol/wake", strings.NewReader(`{"broadcast":"invalid-ip"}`))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}

	// 5. Valid wake request -> 200 OK
	req = httptest.NewRequest("POST", "/api/v1/devices/dev-wol/wake", strings.NewReader(`{"broadcast":"127.0.0.1"}`))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var respMap map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &respMap); err != nil {
		t.Fatal(err)
	}
	if respMap["status"] != "ok" || respMap["mac"] != "02:00:00:11:22:33" {
		t.Fatalf("unexpected wake response: %+v", respMap)
	}

	// 6. Rate limit (subsequent request within 5s) -> 429 Too Many Requests
	req2 := httptest.NewRequest("POST", "/api/v1/devices/dev-wol/wake", nil)
	req2.Header.Set("Authorization", "Bearer secret")
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, req2)
	if w2.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 rate limited, got %d", w2.Code)
	}
}

func TestUpgradeEndpoints(t *testing.T) {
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
		ID:        "node-upgrade",
		Hostname:  "node-upgrade",
		OS:        "linux",
		Arch:      "amd64",
		SSHUser:   "root",
		SSHPort:   22,
		PublicKey: "ssh-ed25519 AAAA",
		Addresses: []string{"192.168.1.50"},
	}
	if _, err := r.Save(dev); err != nil {
		t.Fatal(err)
	}

	// 1. Unauthorized -> 401
	req := httptest.NewRequest("POST", "/api/v1/devices/node-upgrade/upgrade", nil)
	req.Header.Set("Authorization", "Bearer wrong")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// 2. Nonexistent device -> 404
	req = httptest.NewRequest("POST", "/api/v1/devices/nonexistent/upgrade", strings.NewReader(`{"url":"http://example.com/bin"}`))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", w.Code)
	}

	// 3. Subscribe device to SSE broker and trigger upgrade
	ch, unsubscribe := b.Subscribe("node-upgrade")
	defer unsubscribe()

	upgradeBody := `{"version":"v1.5.0","url":"http://192.168.1.10:8080/downloads/homeagent-agent-linux-amd64","sha256":"abcdef123456","force":true}`
	req = httptest.NewRequest("POST", "/api/v1/devices/node-upgrade/upgrade", strings.NewReader(upgradeBody))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var res map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res["status"] != "ok" || res["target_version"] != "v1.5.0" || res["active_listeners"] != float64(1) {
		t.Fatalf("unexpected upgrade response: %+v", res)
	}

	// Check broker received event
	select {
	case ev := <-ch:
		if ev.Type != "upgrade" {
			t.Fatalf("expected event type 'upgrade', got %q", ev.Type)
		}
		if !strings.Contains(ev.Data, "v1.5.0") || !strings.Contains(ev.Data, "abcdef123456") {
			t.Fatalf("unexpected event data: %s", ev.Data)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for upgrade event in broker channel")
	}

	// 4. Test Upgrade-All
	req = httptest.NewRequest("POST", "/api/v1/devices/upgrade-all", strings.NewReader(upgradeBody))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var allRes map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &allRes); err != nil {
		t.Fatal(err)
	}
	if allRes["status"] != "ok" || allRes["total"] != float64(1) || allRes["dispatched_count"] != float64(1) {
		t.Fatalf("unexpected upgrade-all response: %+v", allRes)
	}

	// 5. Upgrade ACK preserves runtime AgentVersion; a subsequent facts report owns that projection.
	ackBody := `{"module":"upgrade","status":"upgraded","applied_version":0,"applied_hash":"","agent_version":"v1.5.0","error_message":""}`
	ackReq := httptest.NewRequest("POST", "/api/v1/devices/node-upgrade/ack", strings.NewReader(ackBody))
	ackReq.Header.Set("Authorization", "Bearer secret")
	wAck := httptest.NewRecorder()
	h.ServeHTTP(wAck, ackReq)
	if wAck.Code != http.StatusOK {
		t.Fatalf("expected 200 on ack, got %d: %s", wAck.Code, wAck.Body.String())
	}

	updatedDev, err := r.Get("node-upgrade")
	if err != nil {
		t.Fatal(err)
	}
	if updatedDev.AgentVersion != "" {
		t.Fatalf("upgrade ACK must not infer runtime AgentVersion, got %q", updatedDev.AgentVersion)
	}
}

func TestDeviceAck_ModuleIsolation(t *testing.T) {
	tempDir := t.TempDir()
	r, _ := registry.Open(filepath.Join(tempDir, "devices.json"))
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
		ID:             "dev-isolation",
		Hostname:       "dev-isolation",
		OS:             "darwin",
		Arch:           "arm64",
		SSHUser:        "exampleuser",
		SSHPort:        22,
		PublicKey:      "ssh-ed25519 AAAA",
		Addresses:      []string{"192.168.1.80"},
		SyncStatus:     "synced",
		AppliedVersion: 3,
		AppliedHash:    "hash-v3",
		AgentVersion:   "v0.4.0",
	}
	if _, err := r.Save(dev); err != nil {
		t.Fatal(err)
	}

	// 1. Upgrade module ACK with 0 version and empty hash should NOT overwrite AppliedVersion/AppliedHash
	upgradeAck := `{"module":"upgrade","status":"synced","applied_version":0,"applied_hash":"","agent_version":"v0.4.3","error_message":"already up to date (v0.4.3)"}`
	req := httptest.NewRequest("POST", "/api/v1/devices/dev-isolation/ack", strings.NewReader(upgradeAck))
	req.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	d, err := r.Get("dev-isolation")
	if err != nil {
		t.Fatal(err)
	}
	if d.AgentVersion != "v0.4.0" {
		t.Fatalf("ACK must preserve facts-owned AgentVersion v0.4.0, got %q", d.AgentVersion)
	}
	if d.AppliedVersion != 3 || d.AppliedHash != "hash-v3" || d.SyncStatus != "synced" {
		t.Fatalf("upgrade ACK corrupted SSH sync status: AppliedVersion=%d, AppliedHash=%q, SyncStatus=%q", d.AppliedVersion, d.AppliedHash, d.SyncStatus)
	}

	// 2. Shutdown module ACK should also NOT overwrite AppliedVersion/AppliedHash
	shutdownAck := `{"module":"shutdown","status":"shutting_down","applied_version":0,"applied_hash":"","agent_version":"v0.4.3","error_message":"reboot"}`
	req = httptest.NewRequest("POST", "/api/v1/devices/dev-isolation/ack", strings.NewReader(shutdownAck))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	d, err = r.Get("dev-isolation")
	if err != nil {
		t.Fatal(err)
	}
	if d.AppliedVersion != 3 || d.AppliedHash != "hash-v3" {
		t.Fatalf("shutdown ACK corrupted SSH sync status: AppliedVersion=%d, AppliedHash=%q", d.AppliedVersion, d.AppliedHash)
	}

	// 3. ssh_keys module ACK SHOULD update AppliedVersion/AppliedHash
	sshKeysAck := `{"module":"ssh_keys","status":"synced","applied_version":4,"applied_hash":"hash-v4","agent_version":"v0.4.3","error_message":""}`
	req = httptest.NewRequest("POST", "/api/v1/devices/dev-isolation/ack", strings.NewReader(sshKeysAck))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	d, err = r.Get("dev-isolation")
	if err != nil {
		t.Fatal(err)
	}
	if d.AppliedVersion != 4 || d.AppliedHash != "hash-v4" {
		t.Fatalf("expected AppliedVersion=4, AppliedHash=hash-v4, got %d, %q", d.AppliedVersion, d.AppliedHash)
	}
}

func TestDeviceAck_SucceededNormalizedToSynced(t *testing.T) {
	tempDir := t.TempDir()
	r, err := registry.Open(filepath.Join(tempDir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{
		Registry: r,
		Token:    "secret",
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	h := s.Handler()

	dev := device.Device{
		ID:         "dev-succeeded-test",
		Hostname:   "dev-succeeded-test",
		OS:         "darwin",
		Arch:       "arm64",
		SSHUser:    "exampleuser",
		SSHPort:    22,
		PublicKey:  "ssh-ed25519 AAAA",
		Addresses:  []string{"192.168.1.90"},
		SyncStatus: "pending",
	}
	if _, err := r.Save(dev); err != nil {
		t.Fatal(err)
	}

	// 1. Two-phase Command ACK with status: "succeeded" for ssh_keys
	sshKeysAck := `{"module":"ssh_keys","status":"succeeded","applied_version":5,"applied_hash":"hash-v5","error_message":""}`
	req := httptest.NewRequest("POST", "/api/v1/devices/dev-succeeded-test/ack", strings.NewReader(sshKeysAck))
	req.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	d, err := r.Get("dev-succeeded-test")
	if err != nil {
		t.Fatal(err)
	}
	if d.SyncStatus != "synced" {
		t.Fatalf("expected SyncStatus to be normalized to 'synced', got %q", d.SyncStatus)
	}
	if d.AppliedVersion != 5 || d.AppliedHash != "hash-v5" {
		t.Fatalf("expected version=5, hash=hash-v5, got version=%d, hash=%q", d.AppliedVersion, d.AppliedHash)
	}

	// 2. Two-phase Command ACK with status: "succeeded" for github_credentials
	ghAck := `{"module":"github_credentials","status":"succeeded","ssh_fingerprint":"SHA256:abc","error_message":""}`
	req = httptest.NewRequest("POST", "/api/v1/devices/dev-succeeded-test/ack", strings.NewReader(ghAck))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	d, err = r.Get("dev-succeeded-test")
	if err != nil {
		t.Fatal(err)
	}
	if d.GitHubStatus != "synced" {
		t.Fatalf("expected GitHubStatus to be normalized to 'synced', got %q", d.GitHubStatus)
	}
}
