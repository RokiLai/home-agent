package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"homeagent/internal/device"
	"homeagent/internal/version"
)

func TestSendDeviceFactsUsesDeviceCredentialAndFailsOver(t *testing.T) {
	var received deviceFactsPayload
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "dead.invalid" {
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader("unavailable"))}, nil
		}
		if r.Method != http.MethodPut || r.URL.Path != "/api/v1/devices/dev-1/facts" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer device-secret" {
			t.Fatalf("authorization = %q", got)
		}
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})}

	facts := deviceFactsPayload{
		Hostname: "host", MAC: "02:00:00:00:00:01", AgentVersion: "v0.4.4",
		OS: "linux", Arch: "amd64", SSHUser: "user", SSHPort: 22,
		Addresses: []string{"192.168.1.42"},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	target, err := sendDeviceFacts(ctx, client, []string{"http://dead.invalid", "http://live.invalid"}, func() string { return "http://dead.invalid" }, "device-secret", "dev-1", facts)
	if err != nil {
		t.Fatal(err)
	}
	if target != "http://live.invalid" {
		t.Fatalf("target = %q, want live server", target)
	}
	if received.Hostname != facts.Hostname || received.MAC != facts.MAC || len(received.Addresses) != 1 {
		t.Fatalf("unexpected payload: %+v", received)
	}
}

func TestSendDeviceFactsFailsSafelyWhenServerRejectsUpdate(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusUnauthorized, Body: io.NopCloser(strings.NewReader("unauthorized"))}, nil
	})}
	_, err := sendDeviceFacts(context.Background(), client, []string{"http://server.invalid"}, nil, "bad-token", "dev-1", deviceFactsPayload{})
	if err == nil || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("expected safe HTTP 401 failure, got %v", err)
	}
}

func TestSendDeviceFactsFallsBackForLegacyServer(t *testing.T) {
	requests := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		body, _ := io.ReadAll(r.Body)
		if requests == 1 {
			if !bytes.Contains(body, []byte("control_protocols")) {
				t.Fatalf("v1 facts missing capability: %s", body)
			}
			return &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(`invalid JSON request: json: unknown field "control_protocols"`))}, nil
		}
		if bytes.Contains(body, []byte("control_protocols")) || bytes.Contains(body, []byte("hardware_identity")) {
			t.Fatalf("legacy retry retained unsupported fields: %s", body)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})}
	facts := deviceFactsPayload{Hostname: "host", ControlProtocols: []int{1}, HardwareIdentity: &device.HardwareIdentityReport{Version: 1, Source: "io_platform_uuid", Value: "11111111-2222-3333-4444-555555555555"}}
	target, err := sendDeviceFacts(context.Background(), client, []string{"http://legacy.invalid"}, nil, "token", "dev", facts)
	if err != nil || target != "http://legacy.invalid" || requests != 2 {
		t.Fatalf("fallback target=%q requests=%d err=%v", target, requests, err)
	}
}

func TestStartDeviceFactsReporterSendsInitialSnapshot(t *testing.T) {
	received := make(chan deviceFactsPayload, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/devices/dev-start/facts" {
			http.NotFound(w, r)
			return
		}
		var facts deviceFactsPayload
		if err := json.NewDecoder(r.Body).Decode(&facts); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		received <- facts
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startDeviceFactsReporter(ctx, []string{server.URL}, nil, "device-token", "dev-start", "testuser", 22, nil)

	select {
	case facts := <-received:
		if facts.Hostname == "" || facts.AgentVersion != version.GetAgent() || facts.OS != runtime.GOOS || len(facts.ControlProtocols) == 0 || facts.ControlProtocols[0] != 1 {
			t.Fatalf("unexpected initial facts: %+v", facts)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("device facts reporter did not send its initial snapshot")
	}
}

func TestClaimAndDeviceConfigPersistence(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "device.json")

	// 1. Mock Claim Server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/devices/claim" {
			http.NotFound(w, r)
			return
		}
		authHeader := r.Header.Get("Authorization")
		if authHeader != "Bearer test-claim-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success":          true,
			"device_id":        "dev-claimed-12345",
			"device_token":     "dev_secret_token_9999",
			"admin_public_key": "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAdminMockKey...",
		})
	}))
	defer server.Close()

	// 2. Run claim command
	err := claim([]string{
		"--server", server.URL,
		"--claim-token", "test-claim-token",
		"--config", cfgFile,
		"--ssh-user", "tester",
	})
	if err != nil {
		t.Fatalf("claim failed: %v", err)
	}

	// 3. Verify device.json was written with 0600 permissions
	info, err := os.Stat(cfgFile)
	if err != nil {
		t.Fatalf("device.json not found: %v", err)
	}
	if runtime.GOOS != "windows" {
		if perm := info.Mode().Perm(); perm != 0600 {
			t.Errorf("expected file mode 0600, got %o", perm)
		}
	}

	// 4. Verify config contents
	devCfg, err := loadDeviceConfig(cfgFile)
	if err != nil {
		t.Fatalf("loadDeviceConfig failed: %v", err)
	}
	if devCfg.DeviceID != "dev-claimed-12345" || devCfg.DeviceToken != "dev_secret_token_9999" || devCfg.ServerURL != server.URL {
		t.Fatalf("unexpected devCfg: %+v", devCfg)
	}
	if devCfg.SSHUser != "tester" || devCfg.SSHPort != 22 {
		t.Fatalf("unexpected SSH config persisted: SSHUser=%q SSHPort=%d", devCfg.SSHUser, devCfg.SSHPort)
	}
}

func TestDeviceConfigBackwardsCompatibility(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "legacy-device.json")
	legacyContent := `{"server_url":"https://homeagent.rokilai.online","device_id":"dev-legacy","device_token":"tok-legacy"}`
	if err := os.WriteFile(cfgFile, []byte(legacyContent), 0600); err != nil {
		t.Fatal(err)
	}

	cfg, err := loadDeviceConfig(cfgFile)
	if err != nil {
		t.Fatalf("failed to load legacy device.json: %v", err)
	}
	if cfg.DeviceID != "dev-legacy" || cfg.DeviceToken != "tok-legacy" {
		t.Fatalf("unexpected legacy cfg: %+v", cfg)
	}
	if cfg.SSHUser != "" || cfg.SSHPort != 0 {
		t.Fatalf("expected empty default SSHUser and 0 SSHPort for legacy config, got user=%q port=%d", cfg.SSHUser, cfg.SSHPort)
	}
}

func TestCollectDeviceFactsWithConfiguredUserAndPort(t *testing.T) {
	facts, err := collectDeviceFacts("Administrator", 2222)
	if err != nil {
		t.Fatalf("collectDeviceFacts failed: %v", err)
	}
	if facts.SSHUser != "Administrator" {
		t.Fatalf("expected SSHUser Administrator, got %q", facts.SSHUser)
	}
	if facts.SSHPort != 2222 {
		t.Fatalf("expected SSHPort 2222, got %d", facts.SSHPort)
	}
}

func TestIsMachineOrServiceAccount(t *testing.T) {
	negativeCases := []string{
		"Administrator",
		"roki",
		"user1",
		"root",
		"ubuntu",
	}
	for _, u := range negativeCases {
		if isMachineOrServiceAccount(u) {
			t.Errorf("expected %q to NOT be machine/service account", u)
		}
	}

	positiveCases := []string{
		"ROKILAI$",
		"DESKTOP-1234$",
		"SYSTEM",
		"system",
		"LocalSystem",
		"LOCAL SYSTEM",
		"NetworkService",
		"LOCAL SERVICE",
	}
	for _, u := range positiveCases {
		if !isMachineOrServiceAccount(u) {
			t.Errorf("expected %q to BE machine/service account", u)
		}
	}
}

func TestClaimServerResolution(t *testing.T) {
	dir := t.TempDir()

	// 1. Mock Server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success":          true,
			"device_id":        "dev-resolution-1",
			"device_token":     "dev_tok_resolution",
			"admin_public_key": "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIResolutionKey...",
		})
	}))
	defer server.Close()

	// A. 测试 --server 显式命令行覆盖
	cfg1 := filepath.Join(dir, "device1.json")
	err := claim([]string{
		"--server", server.URL,
		"--claim-token", "tok-1",
		"--config", cfg1,
		"--ssh-user", "tester",
	})
	if err != nil {
		t.Fatalf("claim with --server failed: %v", err)
	}
	cfgData1, err := loadDeviceConfig(cfg1)
	if err != nil {
		t.Fatal(err)
	}
	if cfgData1.ServerURL != server.URL {
		t.Fatalf("expected ServerURL %s, got %s", server.URL, cfgData1.ServerURL)
	}

	// B. 测试 HOMEAGENT_SERVER 环境变量覆盖
	cfg2 := filepath.Join(dir, "device2.json")
	t.Setenv("HOMEAGENT_SERVER", server.URL)
	t.Setenv("HOMEAGENT_CLAIM_TOKEN", "tok-2")
	err = claim([]string{
		"--config", cfg2,
		"--ssh-user", "tester",
	})
	if err != nil {
		t.Fatalf("claim with HOMEAGENT_SERVER env failed: %v", err)
	}
	cfgData2, err := loadDeviceConfig(cfg2)
	if err != nil {
		t.Fatal(err)
	}
	if cfgData2.ServerURL != server.URL {
		t.Fatalf("expected ServerURL %s, got %s", server.URL, cfgData2.ServerURL)
	}
}

func TestSplitAndNormalizeURLs(t *testing.T) {
	tests := []struct {
		input []string
		want  []string
	}{
		{
			input: []string{"http://192.168.50.10:8888, http://192.168.50.20:8888/"},
			want:  []string{"http://192.168.50.10:8888", "http://192.168.50.20:8888"},
		},
		{
			input: []string{"192.168.50.10:8888; 192.168.50.20:8888", "http://192.168.50.10:8888"},
			want:  []string{"http://192.168.50.10:8888", "http://192.168.50.20:8888"},
		},
		{
			input: []string{"", "   ", "https://server.home:8888//"},
			want:  []string{"https://server.home:8888"},
		},
	}

	for _, tt := range tests {
		got := splitAndNormalizeURLs(tt.input...)
		if len(got) != len(tt.want) {
			t.Fatalf("splitAndNormalizeURLs(%v) = %v, want %v", tt.input, got, tt.want)
		}
		for i := range got {
			if got[i] != tt.want[i] {
				t.Errorf("splitAndNormalizeURLs(%v)[%d] = %s, want %s", tt.input, i, got[i], tt.want[i])
			}
		}
	}
}

func TestClaimMultiServerFailover(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "device.json")

	// 1. Dead Server (503)
	deadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer deadServer.Close()

	// 2. Live Claim Server
	liveServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/devices/claim" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success":          true,
			"device_id":        "dev-failover-123",
			"device_token":     "dev_secret_token_live",
			"admin_public_key": "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAdminLiveMock...",
		})
	}))
	defer liveServer.Close()

	// Run claim with comma-separated dead and live servers
	err := claim([]string{
		"--server", deadServer.URL + "," + liveServer.URL,
		"--claim-token", "test-token",
		"--config", cfgFile,
		"--ssh-user", "tester",
	})
	if err != nil {
		t.Fatalf("claim with failover failed: %v", err)
	}

	devCfg, err := loadDeviceConfig(cfgFile)
	if err != nil {
		t.Fatalf("loadDeviceConfig failed: %v", err)
	}
	if devCfg.DeviceID != "dev-failover-123" {
		t.Fatalf("unexpected device id: %s", devCfg.DeviceID)
	}
	if devCfg.ServerURL != liveServer.URL {
		t.Fatalf("expected successful ServerURL to be %s, got %s", liveServer.URL, devCfg.ServerURL)
	}
	if len(devCfg.ServerURLs) != 2 {
		t.Fatalf("expected 2 ServerURLs persisted, got %v", devCfg.ServerURLs)
	}
}
