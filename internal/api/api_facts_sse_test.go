package api

import (
	"bufio"
	"bytes"
	"context"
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
	"homeagent/internal/sshsync"
)

func TestPutDeviceFactsPersistsOnlyHardwareFingerprint(t *testing.T) {
	r, err := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	original := device.Device{ID: "dev-hardware", Hostname: "host", OS: "darwin", Arch: "arm64", SSHUser: "user", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA"}
	if _, err := r.Save(original); err != nil {
		t.Fatal(err)
	}
	s := &Server{Registry: r, Token: "device-token", HardwareFingerprintKey: bytes.Repeat([]byte{9}, 32)}
	body := `{"hostname":"host","os":"darwin","arch":"arm64","ssh_user":"user","ssh_port":22,"addresses":[],"hardware_identity":{"version":1,"source":"io_platform_uuid","value":"11111111-2222-3333-4444-555555555555"}}`
	req := httptest.NewRequest(http.MethodPut, "/api/v1/devices/dev-hardware/facts", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer device-token")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	got, err := r.Get("dev-hardware")
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(got)
	if got.HardwareIdentity == nil || strings.Contains(string(encoded), "11111111-2222-3333-4444-555555555555") {
		t.Fatalf("raw hardware identity persisted: %s", encoded)
	}
}

func TestPutDeviceFactsSSHUserProtection(t *testing.T) {
	r, err := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	original := device.Device{
		ID: "dev-ssh-protect", Hostname: "win-host", MAC: "02:00:00:00:00:02",
		AgentVersion: "v0.6.8", OS: "windows", Arch: "amd64", SSHUser: "Administrator",
		SSHPort: 22, PublicKey: "ssh-ed25519 AAAA", Addresses: []string{"192.168.1.50"},
	}
	if _, err := r.Save(original); err != nil {
		t.Fatal(err)
	}
	s := &Server{Registry: r, Token: "device-token", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	h := s.Handler()

	// 1. Negative test: reporting a Windows machine account ending with $ must NOT overwrite existing SSHUser
	machinePayload := `{"hostname":"win-host","os":"windows","arch":"amd64","ssh_user":"ROKILAI$","ssh_port":22,"addresses":["192.168.1.50"]}`
	req1 := httptest.NewRequest(http.MethodPut, "/api/v1/devices/dev-ssh-protect/facts", strings.NewReader(machinePayload))
	req1.Header.Set("Authorization", "Bearer device-token")
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("PUT facts with machine account status %d: %s", rec1.Code, rec1.Body.String())
	}
	got1, _ := r.Get("dev-ssh-protect")
	if got1.SSHUser != "Administrator" {
		t.Fatalf("machine account ROKILAI$ must be rejected, got %q, want Administrator", got1.SSHUser)
	}

	// 2. Negative test: reporting an empty ssh_user must NOT clear existing SSHUser
	emptyPayload := `{"hostname":"win-host","os":"windows","arch":"amd64","ssh_user":"","ssh_port":22,"addresses":["192.168.1.50"]}`
	req2 := httptest.NewRequest(http.MethodPut, "/api/v1/devices/dev-ssh-protect/facts", strings.NewReader(emptyPayload))
	req2.Header.Set("Authorization", "Bearer device-token")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("PUT facts with empty ssh_user status %d: %s", rec2.Code, rec2.Body.String())
	}
	got2, _ := r.Get("dev-ssh-protect")
	if got2.SSHUser != "Administrator" {
		t.Fatalf("empty ssh_user must preserve existing Administrator, got %q", got2.SSHUser)
	}

	// 3. Positive test: reporting a valid explicit ssh_user updates the record
	validPayload := `{"hostname":"win-host","os":"windows","arch":"amd64","ssh_user":"customadmin","ssh_port":2222,"addresses":["192.168.1.50"]}`
	req3 := httptest.NewRequest(http.MethodPut, "/api/v1/devices/dev-ssh-protect/facts", strings.NewReader(validPayload))
	req3.Header.Set("Authorization", "Bearer device-token")
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("PUT facts with valid ssh_user status %d: %s", rec3.Code, rec3.Body.String())
	}
	got3, _ := r.Get("dev-ssh-protect")
	if got3.SSHUser != "customadmin" || got3.SSHPort != 2222 {
		t.Fatalf("expected customadmin:2222, got %s:%d", got3.SSHUser, got3.SSHPort)
	}
}

func TestSSEStreamingAndBroadcast(t *testing.T) {
	r, _ := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	b := broker.New()
	s := &Server{
		Registry:       r,
		Broker:         b,
		Token:          "test-token",
		AdminPublicKey: "ssh-ed25519 ADMIN_KEY",
		PingInterval:   100 * time.Millisecond,
		Log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	devA := device.Device{ID: "dev-a", Hostname: "dev-a", OS: "linux", Arch: "amd64", SSHUser: "user", SSHPort: 22, PublicKey: "ssh-ed25519 KEY_A", Addresses: []string{"10.0.0.1"}}
	if _, err := r.Save(devA); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, "GET", ts.URL+"/api/v1/devices/dev-a/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer test-token")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("expected Content-Type text/event-stream, got %s", ct)
	}

	reader := bufio.NewReader(resp.Body)

	// Step 1: Read initial snapshot key_sync
	firstEvent, firstData := readSSEEvent(t, reader)
	if firstEvent != "key_sync" {
		t.Fatalf("expected first event to be key_sync, got %s", firstEvent)
	}
	var payload sshsync.KeySyncPayload
	if err := json.Unmarshal([]byte(firstData), &payload); err != nil {
		t.Fatalf("failed to decode initial payload: %v (data=%q)", err, firstData)
	}
	if len(payload.Keys) != 2 || payload.Keys[0].DeviceID != "homeagent-admin" || payload.Keys[1].DeviceID != "dev-a" {
		t.Fatalf("unexpected keys in initial snapshot: %+v", payload.Keys)
	}

	// Step 2: Register a new device dev-b, verify dev-a receives broadcast key_sync
	devB := device.Device{ID: "dev-b", Hostname: "dev-b", OS: "darwin", Arch: "arm64", SSHUser: "user", SSHPort: 22, PublicKey: "ssh-ed25519 KEY_B", Addresses: []string{"10.0.0.2"}}
	bJSON, _ := json.Marshal(devB)
	regReq, _ := http.NewRequest("POST", ts.URL+"/api/v1/devices/register", bytes.NewReader(bJSON))
	regReq.Header.Set("Authorization", "Bearer test-token")
	regReq.Header.Set("Content-Type", "application/json")
	regResp, err := http.DefaultClient.Do(regReq)
	if err != nil || regResp.StatusCode != 200 {
		t.Fatalf("failed to register dev-b: %v", err)
	}
	regResp.Body.Close()

	// Dev-a should receive the broadcast event (skip any ping events in between)
	for {
		ev, data := readSSEEvent(t, reader)
		if ev == "ping" {
			continue
		}
		if ev == "key_sync" {
			var updatedPayload sshsync.KeySyncPayload
			if err := json.Unmarshal([]byte(data), &updatedPayload); err != nil {
				t.Fatalf("failed to decode broadcast payload: %v", err)
			}
			if len(updatedPayload.Keys) != 3 || updatedPayload.Keys[0].DeviceID != "homeagent-admin" || updatedPayload.Keys[1].DeviceID != "dev-b" || updatedPayload.Keys[2].DeviceID != "dev-a" {
				t.Fatalf("expected admin, self, and dev-b keys after registration, got %+v", updatedPayload.Keys)
			}
			break
		}
		t.Fatalf("unexpected event: %s", ev)
	}
}

func TestAckEndpointAndSelfHealing(t *testing.T) {
	r, _ := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	b := broker.New()
	s := &Server{
		Registry:       r,
		Broker:         b,
		Token:          "secret",
		AdminPublicKey: "ssh-ed25519 ADMIN_KEY",
		Log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	dev := device.Device{ID: "node-1", Hostname: "node-1", OS: "linux", Arch: "amd64", SSHUser: "user", SSHPort: 22, PublicKey: "ssh-ed25519 K1", Addresses: []string{"10.0.0.1"}}
	if _, err := r.Save(dev); err != nil {
		t.Fatal(err)
	}

	// Subscribe to broker to observe any resync pushes
	ch, unsub := b.Subscribe("node-1")
	defer unsub()

	// 1. Normal ACK
	ackBody := `{"module":"ssh_keys","status":"synced","applied_version":1,"applied_hash":"correct","error_message":""}`
	req := httptest.NewRequest("POST", "/api/v1/devices/node-1/ack", strings.NewReader(ackBody))
	req.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("ack status %d: %s", w.Code, w.Body.String())
	}

	saved, _ := r.Get("node-1")
	if saved.SyncStatus != "synced" || saved.AppliedVersion != 1 {
		t.Fatalf("registry not updated: %+v", saved)
	}

	// 2. Hash mismatch ACK should trigger self-healing push
	mismatchAck := `{"module":"ssh_keys","status":"synced","applied_version":1,"applied_hash":"corrupted_hash","error_message":""}`
	req = httptest.NewRequest("POST", "/api/v1/devices/node-1/ack", strings.NewReader(mismatchAck))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("ack status %d", w.Code)
	}

	select {
	case ev := <-ch:
		if ev.Type != "key_sync" {
			t.Fatalf("expected key_sync self-healing event, got %+v", ev)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timeout waiting for self-healing key_sync event")
	}
}

func TestKeysEndpoint(t *testing.T) {
	r, _ := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	s := &Server{
		Registry:       r,
		Token:          "secret",
		AdminPublicKey: "ssh-ed25519 ADMIN_KEY",
		Log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	dev := device.Device{ID: "node-1", Hostname: "node-1", OS: "linux", Arch: "amd64", SSHUser: "user", SSHPort: 22, PublicKey: "ssh-ed25519 K1", Addresses: []string{"10.0.0.1"}}
	r.Save(dev)

	req := httptest.NewRequest("GET", "/api/v1/devices/node-1/keys", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}

	var payload sshsync.KeySyncPayload
	if err := json.NewDecoder(w.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Keys) != 2 || payload.Keys[0].DeviceID != "homeagent-admin" || payload.Keys[1].DeviceID != "node-1" {
		t.Fatalf("unexpected keys: %+v", payload.Keys)
	}
	if payload.Hash == "" {
		t.Fatal("expected non-empty hash")
	}
}

func readSSEEvent(t *testing.T, r *bufio.Reader) (eventType, data string) {
	t.Helper()
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("error reading SSE: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if eventType != "" || data != "" {
				return eventType, data
			}
			continue
		}
		if strings.HasPrefix(line, "event:") {
			eventType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		}
	}
}

func TestWebUIDashboard(t *testing.T) {
	r, _ := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	b := broker.New()
	s := &Server{
		Registry:       r,
		Broker:         b,
		Token:          "secret",
		AdminPublicKey: "ssh-ed25519 ADMIN_KEY",
		Log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	h := s.Handler()

	// Test GET /
	req := httptest.NewRequest("GET", "/", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("GET / returned %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "HomeAgent") {
		t.Fatalf("expected HomeAgent title in HTML, got: %s", w.Body.String())
	}

	// Test GET /dashboard
	req = httptest.NewRequest("GET", "/dashboard", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("GET /dashboard returned %d", w.Code)
	}

	// Test GET /static/style.css
	req = httptest.NewRequest("GET", "/static/style.css", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("GET /static/style.css returned %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "--bg-main") {
		t.Fatalf("expected CSS content, got: %s", w.Body.String())
	}

	// Test that the per-device sync control is shipped in the dashboard scripts.
	req = httptest.NewRequest("GET", "/static/js/devices/render.js", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("GET /static/js/devices/render.js returned %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "./render-card.js") {
		t.Fatalf("render script missing render-card module import")
	}

	req = httptest.NewRequest("GET", "/static/js/devices/render-card.js", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("GET /static/js/devices/render-card.js returned %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "btn-sync-device") {
		t.Fatalf("render-card script missing btn-sync-device")
	}

	req = httptest.NewRequest("GET", "/static/js/devices/actions.js", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("GET /static/js/devices/actions.js returned %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "/api/v1/devices/${encodeURIComponent(id)}/sync") {
		t.Fatalf("actions script missing sync API endpoint")
	}
}
