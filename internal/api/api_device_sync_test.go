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
	"homeagent/internal/devicestate"
	"homeagent/internal/prefixstate"
	"homeagent/internal/registry"
	"homeagent/internal/sshsync"
)

func TestSyncAllTriggersBroadcast(t *testing.T) {
	r, _ := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	b := broker.New()
	s := &Server{
		Registry:       r,
		Broker:         b,
		Sync:           &sshsync.Controller{}, // Must remain unused: synchronization is SSE-only.
		Token:          "secret",
		AdminPublicKey: "ssh-ed25519 ADMIN_KEY",
		Log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	devA := device.Device{ID: "dev-a", Hostname: "dev-a", OS: "linux", Arch: "amd64", SSHUser: "user", SSHPort: 22, PublicKey: "ssh-ed25519 KEY_A", Addresses: []string{"10.0.0.1"}}
	_, _ = r.Save(devA)

	ch, unsub := b.Subscribe("dev-a")
	defer unsub()

	h := s.Handler()
	req := httptest.NewRequest("POST", "/api/v1/sync", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("POST /api/v1/sync returned %d: %s", w.Code, w.Body.String())
	}

	select {
	case ev := <-ch:
		if ev.Type != "key_sync" {
			t.Fatalf("expected key_sync event, got %s", ev.Type)
		}
		var payload sshsync.KeySyncPayload
		if err := json.Unmarshal([]byte(ev.Data), &payload); err != nil {
			t.Fatalf("failed to unmarshal payload: %v", err)
		}
		if payload.Version < 1 {
			t.Fatalf("expected version >= 1, got %d", payload.Version)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timeout waiting for key_sync broadcast on syncAll")
	}
}

func TestSyncDeviceOnlyPushesTargetDevice(t *testing.T) {
	r, _ := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	b := broker.New()
	s := &Server{
		Registry:       r,
		Broker:         b,
		Sync:           &sshsync.Controller{}, // Must remain unused: synchronization is SSE-only.
		Token:          "secret",
		AdminPublicKey: "ssh-ed25519 ADMIN_KEY",
		Log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	for _, id := range []string{"dev-a", "dev-b"} {
		_, _ = r.Save(device.Device{ID: id, Hostname: id, OS: "linux", Arch: "amd64", SSHUser: "user", SSHPort: 22, PublicKey: "ssh-ed25519 KEY_" + id, Addresses: []string{"10.0.0.1"}})
	}

	targetEvents, unsubscribeTarget := b.Subscribe("dev-a")
	defer unsubscribeTarget()
	otherEvents, unsubscribeOther := b.Subscribe("dev-b")
	defer unsubscribeOther()

	req := httptest.NewRequest("POST", "/api/v1/devices/dev-a/sync", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("sync target returned %d: %s", w.Code, w.Body.String())
	}

	select {
	case ev := <-targetEvents:
		if ev.Type != "key_sync" {
			t.Fatalf("expected key_sync event, got %q", ev.Type)
		}
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for target device key_sync")
	}
	select {
	case ev := <-otherEvents:
		t.Fatalf("non-target device received unexpected event: %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestSyncDeviceRejectsUnknownDevice(t *testing.T) {
	r, _ := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	s := &Server{Registry: r, Broker: broker.New(), Token: "secret"}
	req := httptest.NewRequest("POST", "/api/v1/devices/missing/sync", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown device sync returned %d, want 404", w.Code)
	}
}

func TestDeviceNetworkStateAndPrefixAPI(t *testing.T) {
	r, _ := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	b := broker.New()
	devSvc := devicestate.NewService(nil)
	prefSvc := prefixstate.NewService(nil)

	s := &Server{
		Registry:           r,
		Broker:             b,
		Token:              "secret",
		DeviceStateService: devSvc,
		PrefixStateService: prefSvc,
	}
	handler := s.Handler()

	_, _ = r.Save(device.Device{
		ID:        "dev-1",
		Hostname:  "dev-1",
		OS:        "linux",
		Arch:      "amd64",
		SSHUser:   "root",
		SSHPort:   22,
		PublicKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleValidKey1",
	})
	_, _ = r.Save(device.Device{
		ID:        "router-1",
		Hostname:  "router-1",
		OS:        "linux",
		Arch:      "arm64",
		SSHUser:   "root",
		SSHPort:   22,
		PublicKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleValidKey2",
	})

	// 1. PUT network-state for dev-1 (with MAC)
	body := `{
		"network_id": "home",
		"revision": 1,
		"observed_at": "2026-08-17T12:00:00Z",
		"ipv6_addresses": [
			{"address": "2001:db8:10::1", "interface": "en0"}
		],
		"mac": "02:00:00:00:00:01"
	}`
	req := httptest.NewRequest("PUT", "/api/v1/devices/dev-1/network-state", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT network-state returned %d: %s", w.Code, w.Body.String())
	}

	d1, err := r.Get("dev-1")
	if err != nil || d1.MAC != "02:00:00:00:00:01" {
		t.Fatalf("expected MAC 02:00:00:00:00:01, got %q (err: %v)", d1.MAC, err)
	}

	// 2. GET network-state for dev-1
	req = httptest.NewRequest("GET", "/api/v1/devices/dev-1/network-state", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET network-state returned %d: %s", w.Code, w.Body.String())
	}

	// 3. PUT older revision -> 409 Conflict
	olderBody := `{
		"network_id": "home",
		"revision": 0,
		"ipv6_addresses": []
	}`
	req = httptest.NewRequest("PUT", "/api/v1/devices/dev-1/network-state", strings.NewReader(olderBody))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for older revision, got %d", w.Code)
	}

	// 4. PUT router network-prefixes (with MAC)
	prefBody := `{
		"network_id": "home",
		"revision": 1,
		"observed_at": "2026-08-17T12:00:00Z",
		"prefixes": [
			{"prefix": "2001:db8:10::/64"}
		],
		"mac": "02:00:00:00:00:02"
	}`
	req = httptest.NewRequest("PUT", "/api/v1/devices/router-1/network-prefixes", strings.NewReader(prefBody))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT network-prefixes returned %d: %s", w.Code, w.Body.String())
	}

	r1, err := r.Get("router-1")
	if err != nil || r1.MAC != "02:00:00:00:00:02" {
		t.Fatalf("expected MAC 02:00:00:00:00:02, got %q (err: %v)", r1.MAC, err)
	}

	// 5. GET network prefixes
	req = httptest.NewRequest("GET", "/api/v1/networks/home/prefixes", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET prefixes returned %d: %s", w.Code, w.Body.String())
	}

	// 6. GET /api/v1/devices/dev-1/ipv6 (plain text endpoint for ddns-go)
	req = httptest.NewRequest("GET", "/api/v1/devices/dev-1/ipv6", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /ipv6 returned %d: %s", w.Code, w.Body.String())
	}
	gotIP := strings.TrimSpace(w.Body.String())
	if gotIP != "2001:db8:10::1" {
		t.Fatalf("expected 2001:db8:10::1, got %q", gotIP)
	}
}

func TestPatchDeviceAlias(t *testing.T) {
	r, _ := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	b := broker.New()
	s := &Server{Registry: r, Broker: b, Token: "secret", AdminPublicKey: "ssh-ed25519 ADMIN", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	h := s.Handler()

	// 1. Unauthorized PATCH
	req := httptest.NewRequest("PATCH", "/api/v1/devices/dev-1", strings.NewReader(`{"alias":"客厅软路由"}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// 2. PATCH non-existent device -> 404
	req = httptest.NewRequest("PATCH", "/api/v1/devices/dev-1", strings.NewReader(`{"alias":"客厅软路由"}`))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", w.Code)
	}

	// Register device
	d := device.Device{ID: "dev-1", Hostname: "openwrt-box", OS: "linux", Arch: "arm64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 KEY1", Addresses: []string{"192.168.1.1"}}
	_, err := r.Save(d)
	if err != nil {
		t.Fatal(err)
	}

	// 3. Valid PATCH alias
	req = httptest.NewRequest("PATCH", "/api/v1/devices/dev-1", strings.NewReader(`{"alias":"主路由器"}`))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resDev device.Device
	if err := json.Unmarshal(w.Body.Bytes(), &resDev); err != nil {
		t.Fatal(err)
	}
	if resDev.Alias != "主路由器" {
		t.Fatalf("expected alias '主路由器', got %q", resDev.Alias)
	}

	// 4. GET device returns updated alias
	req = httptest.NewRequest("GET", "/api/v1/devices/dev-1", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var getDev device.Device
	_ = json.Unmarshal(w.Body.Bytes(), &getDev)
	if getDev.Alias != "主路由器" {
		t.Fatalf("expected getDev alias '主路由器', got %q", getDev.Alias)
	}

	// 5. Invalid JSON -> 400
	req = httptest.NewRequest("PATCH", "/api/v1/devices/dev-1", strings.NewReader(`{invalid}`))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestPatchDeviceMAC(t *testing.T) {
	r, _ := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	b := broker.New()
	s := &Server{Registry: r, Broker: b, Token: "secret", AdminPublicKey: "ssh-ed25519 ADMIN", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	h := s.Handler()

	d := device.Device{ID: "dev-mac", Hostname: "win-pc", OS: "windows", Arch: "amd64", SSHUser: "user", SSHPort: 22, PublicKey: "ssh-ed25519 KEY1", Addresses: []string{"192.168.1.50"}}
	_, _ = r.Save(d)

	// 1. Valid PATCH with MAC
	req := httptest.NewRequest("PATCH", "/api/v1/devices/dev-mac", strings.NewReader(`{"alias":"主力主机","mac":"02-00-00-11-22-33"}`))
	req.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resDev device.Device
	_ = json.Unmarshal(w.Body.Bytes(), &resDev)
	if resDev.Alias != "主力主机" || resDev.MAC != "02:00:00:11:22:33" {
		t.Fatalf("unexpected updated dev: %+v", resDev)
	}

	// 2. Invalid MAC -> 400
	req = httptest.NewRequest("PATCH", "/api/v1/devices/dev-mac", strings.NewReader(`{"mac":"invalid-mac"}`))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}
