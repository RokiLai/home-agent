package api

import (
	"bytes"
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

	"homeagent/internal/alerting"
	"homeagent/internal/auth"
	"homeagent/internal/broker"
	"homeagent/internal/device"
	"homeagent/internal/health"
	"homeagent/internal/registry"
)

func TestUpgradeAllReportsPerDeviceDispatchResults(t *testing.T) {
	tempDir := t.TempDir()
	downloadsDir := filepath.Join(tempDir, "downloads")
	if err := os.MkdirAll(downloadsDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(downloadsDir, "homeagent-agent-linux-amd64"), []byte("candidate"), 0755); err != nil {
		t.Fatal(err)
	}

	r, err := registry.Open(filepath.Join(tempDir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []device.Device{
		{ID: "online-ready", Hostname: "online-ready", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA"},
		{ID: "offline-ready", Hostname: "offline-ready", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA"},
		{ID: "online-missing", Hostname: "online-missing", OS: "darwin", Arch: "arm64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA"},
	} {
		if _, err := r.Save(d); err != nil {
			t.Fatal(err)
		}
	}

	b := broker.New()
	_, unsubscribeReady := b.Subscribe("online-ready")
	defer unsubscribeReady()
	_, unsubscribeMissing := b.Subscribe("online-missing")
	defer unsubscribeMissing()

	s := &Server{
		Registry: r, Broker: b, Token: "secret", DownloadsDir: downloadsDir, UpgradeSource: "local",
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/devices/upgrade-all", nil)
	req.Header.Set("Authorization", "Bearer secret")
	req.Host = "192.168.50.20:8888"
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("upgrade-all status %d: %s", rec.Code, rec.Body.String())
	}

	var response struct {
		DispatchedCount int `json:"dispatched_count"`
		SkippedCount    int `json:"skipped_count"`
		FailedCount     int `json:"failed_count"`
		DeviceResults   []struct {
			DeviceID string `json:"device_id"`
			Status   string `json:"status"`
			Reason   string `json:"reason"`
		} `json:"device_results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.DispatchedCount != 1 || response.SkippedCount != 1 || response.FailedCount != 1 {
		t.Fatalf("unexpected counts: %+v", response)
	}
	results := map[string]struct{ status, reason string }{}
	for _, result := range response.DeviceResults {
		results[result.DeviceID] = struct{ status, reason string }{result.Status, result.Reason}
	}
	if got := results["online-ready"]; got.status != "dispatched" {
		t.Fatalf("online-ready result = %+v", got)
	}
	if got := results["offline-ready"]; got.status != "skipped" || got.reason != "device_offline" {
		t.Fatalf("offline-ready result = %+v", got)
	}
	if got := results["online-missing"]; got.status != "failed" || got.reason != "artifact_unavailable" {
		t.Fatalf("online-missing result = %+v", got)
	}
}

func TestHealthAndAlertingAPI(t *testing.T) {
	tempDir := t.TempDir()
	r, err := registry.Open(filepath.Join(tempDir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}

	d := device.Device{
		ID:           "dev-test-1",
		Hostname:     "test-host",
		AgentVersion: "v0.6.0",
		OS:           "linux",
		Arch:         "amd64",
		SSHUser:      "root",
		SSHPort:      22,
		PublicKey:    "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMockKeyForDeviceHealthTests1234567890123",
		LastSeenAt:   time.Now().UTC(),
	}
	if _, err := r.Save(d); err != nil {
		t.Fatal(err)
	}

	healthRepo, err := health.NewFileRepository(filepath.Join(tempDir, "health"))
	if err != nil {
		t.Fatal(err)
	}
	healthSvc := health.NewService(health.ServiceConfig{
		Config: health.DefaultEvaluatorConfig(),
		Repo:   healthRepo,
	})

	alertRepo, err := alerting.NewFileRepository(filepath.Join(tempDir, "alerting"))
	if err != nil {
		t.Fatal(err)
	}
	alertSvc := alerting.NewService(alerting.ServiceConfig{
		Repo: alertRepo,
	})

	server := &Server{
		Registry: r,
		Token:    "admin-token",
		Health:   healthSvc,
		Alerting: alertSvc,
	}
	handler := server.Handler()

	// 1. GET /api/v1/health/summary
	req := httptest.NewRequest("GET", "/api/v1/health/summary", nil)
	req.Header.Set("Authorization", "Bearer admin-token")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/health/summary status %d: %s", w.Code, w.Body.String())
	}

	// 2. GET /api/v1/devices/dev-test-1/health
	req = httptest.NewRequest("GET", "/api/v1/devices/dev-test-1/health", nil)
	req.Header.Set("Authorization", "Bearer admin-token")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/devices/dev-test-1/health status %d: %s", w.Code, w.Body.String())
	}

	// 3. GET /api/v1/devices/dev-test-1/health/events
	req = httptest.NewRequest("GET", "/api/v1/devices/dev-test-1/health/events", nil)
	req.Header.Set("Authorization", "Bearer admin-token")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/devices/dev-test-1/health/events status %d: %s", w.Code, w.Body.String())
	}

	// 4. POST /api/v1/alerts/silences
	silBody := `{"device_id":"dev-test-1","reason_code":"device_offline","starts_at":"2026-08-24T00:00:00Z","ends_at":"2026-08-25T00:00:00Z","comment":"maintenance"}`
	req = httptest.NewRequest("POST", "/api/v1/alerts/silences", strings.NewReader(silBody))
	req.Header.Set("Authorization", "Bearer admin-token")
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/alerts/silences status %d: %s", w.Code, w.Body.String())
	}
	var createdSil struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &createdSil)

	// 5. GET /api/v1/alerts/silences
	req = httptest.NewRequest("GET", "/api/v1/alerts/silences", nil)
	req.Header.Set("Authorization", "Bearer admin-token")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/alerts/silences status %d: %s", w.Code, w.Body.String())
	}

	// 6. DELETE /api/v1/alerts/silences/{id}
	req = httptest.NewRequest("DELETE", "/api/v1/alerts/silences/"+createdSil.ID, nil)
	req.Header.Set("Authorization", "Bearer admin-token")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("DELETE /api/v1/alerts/silences status %d: %s", w.Code, w.Body.String())
	}

	// 7. GET /api/v1/alerts
	req = httptest.NewRequest("GET", "/api/v1/alerts", nil)
	req.Header.Set("Authorization", "Bearer admin-token")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/alerts status %d: %s", w.Code, w.Body.String())
	}

	// 8. GET /api/v1/alert-deliveries
	req = httptest.NewRequest("GET", "/api/v1/alert-deliveries", nil)
	req.Header.Set("Authorization", "Bearer admin-token")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/alert-deliveries status %d: %s", w.Code, w.Body.String())
	}
}

func TestPutDeviceFacts_RuntimeValidationAndClearance(t *testing.T) {
	tempDir := t.TempDir()
	r, _ := registry.Open(filepath.Join(tempDir, "devices.json"))
	devToken := "dev-token-val"
	d := device.Device{
		ID:              "dev-val-1",
		Hostname:        "val-node",
		SSHUser:         "root",
		SSHPort:         22,
		PublicKey:       "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIValKey12345678901234567890",
		DeviceTokenHash: auth.HashToken(devToken),
		RuntimeFacts: &device.RuntimeFacts{
			DiskTotalBytes:     100,
			DiskAvailableBytes: 50,
		},
	}
	if _, err := r.Save(d); err != nil {
		t.Fatal(err)
	}

	s := &Server{
		Registry: r,
		Token:    "admin-token",
	}
	handler := s.Handler()

	// 1. 反例: available > total (内存超标) -> 400
	badPayload1, _ := json.Marshal(map[string]any{
		"hostname": "val-node",
		"runtime": map[string]any{
			"memory_total_bytes":     100,
			"memory_available_bytes": 200,
		},
	})
	req := httptest.NewRequest("PUT", "/api/v1/devices/dev-val-1/facts", bytes.NewReader(badPayload1))
	req.Header.Set("Authorization", "Bearer "+devToken)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request for memory available > total, got %d", w.Code)
	}

	// 2. 反例: 负数 uptime -> 400
	badPayload2, _ := json.Marshal(map[string]any{
		"hostname": "val-node",
		"runtime": map[string]any{
			"uptime_seconds": -10,
		},
	})
	req = httptest.NewRequest("PUT", "/api/v1/devices/dev-val-1/facts", bytes.NewReader(badPayload2))
	req.Header.Set("Authorization", "Bearer "+devToken)
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request for negative uptime, got %d", w.Code)
	}

	// 3. 当新上报缺少 runtime 时，旧 runtime 必须被清空而不是继续沿用
	noRuntimePayload, _ := json.Marshal(map[string]any{
		"hostname":  "val-node",
		"ssh_user":  "root",
		"ssh_port":  22,
		"addresses": []string{"192.168.1.50"},
	})
	req = httptest.NewRequest("PUT", "/api/v1/devices/dev-val-1/facts", bytes.NewReader(noRuntimePayload))
	req.Header.Set("Authorization", "Bearer "+devToken)
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", w.Code)
	}

	saved, _ := r.Get("dev-val-1")
	if saved.RuntimeFacts != nil {
		t.Fatalf("expected runtime facts to be cleared when payload omits runtime, got %+v", saved.RuntimeFacts)
	}
}

func TestServerConfigPublicURL(t *testing.T) {
	// 1. 默认情况 (PublicURL 未显式配置 -> 默认返回 https://homeagent.rokilai.online)
	sDefault := &Server{}
	handlerDefault := sDefault.Handler()

	req := httptest.NewRequest("GET", "/api/v1/config", nil)
	w := httptest.NewRecorder()
	handlerDefault.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", w.Code)
	}
	var respDefault map[string]any
	if err := json.NewDecoder(w.Body).Decode(&respDefault); err != nil {
		t.Fatal(err)
	}
	if respDefault["public_url"] != "https://homeagent.rokilai.online" {
		t.Fatalf("expected default public_url https://homeagent.rokilai.online, got %v", respDefault["public_url"])
	}

	// 2. 自定义配置 PublicURL
	sCustom := &Server{PublicURL: "https://custom.myagent.org"}
	handlerCustom := sCustom.Handler()

	req = httptest.NewRequest("GET", "/api/v1/config", nil)
	w = httptest.NewRecorder()
	handlerCustom.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", w.Code)
	}
	var respCustom map[string]any
	if err := json.NewDecoder(w.Body).Decode(&respCustom); err != nil {
		t.Fatal(err)
	}
	if respCustom["public_url"] != "https://custom.myagent.org" {
		t.Fatalf("expected custom public_url https://custom.myagent.org, got %v", respCustom["public_url"])
	}
}

func TestAuthStatusPublicURL(t *testing.T) {
	dir := t.TempDir()
	sm, err := auth.NewSessionManager(filepath.Join(dir, "auth_status.json"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = sm.InitAdminBootstrap("admin", "AdminPass123!")
	if err != nil {
		t.Fatal(err)
	}
	rawToken, _, err := sm.CreateSession("admin", "admin", false)
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: auth.SessionCookieName, Value: rawToken}

	// 1. 默认 PublicURL -> https://homeagent.rokilai.online
	sDefault := &Server{SessionManager: sm}
	handlerDefault := sDefault.Handler()

	req := httptest.NewRequest("GET", "/api/v1/auth/me", nil)
	req.AddCookie(cookie)
	w := httptest.NewRecorder()
	handlerDefault.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", w.Code, w.Body.String())
	}
	var respDefault map[string]any
	if err := json.NewDecoder(w.Body).Decode(&respDefault); err != nil {
		t.Fatal(err)
	}
	if respDefault["public_url"] != "https://homeagent.rokilai.online" {
		t.Fatalf("expected default public_url https://homeagent.rokilai.online, got %v", respDefault["public_url"])
	}

	// 2. 自定义 PublicURL -> https://custom.selfhost.net
	sCustom := &Server{SessionManager: sm, PublicURL: "https://custom.selfhost.net"}
	handlerCustom := sCustom.Handler()

	req = httptest.NewRequest("GET", "/api/v1/auth/me", nil)
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	handlerCustom.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", w.Code, w.Body.String())
	}
	var respCustom map[string]any
	if err := json.NewDecoder(w.Body).Decode(&respCustom); err != nil {
		t.Fatal(err)
	}
	if respCustom["public_url"] != "https://custom.selfhost.net" {
		t.Fatalf("expected custom public_url https://custom.selfhost.net, got %v", respCustom["public_url"])
	}
}
