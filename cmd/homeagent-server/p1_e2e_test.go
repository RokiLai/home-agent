package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"homeagent/internal/alerting"
	"homeagent/internal/alerting/webhook"
	"homeagent/internal/api"
	"homeagent/internal/auth"
	"homeagent/internal/broker"
	"homeagent/internal/device"
	"homeagent/internal/health"
	"homeagent/internal/registry"
)

// 1. 上一正式版本 Agent (无 runtime 字段) -> 候选 Server：旧 Facts 通过真实 HTTP 请求发送并正常接收，运行指标安全为空，不误报 degraded。
func TestP1_CrossVersion_LegacyAgentToCandidateServer(t *testing.T) {
	tempDir := t.TempDir()
	r, err := registry.Open(filepath.Join(tempDir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}

	devToken := "legacy-device-token-12345"
	d := device.Device{
		ID:              "dev-legacy-1",
		Hostname:        "legacy-node",
		AgentVersion:    "v0.5.4",
		OS:              "linux",
		Arch:            "amd64",
		SSHUser:         "root",
		SSHPort:         22,
		PublicKey:       "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILegacyMockKey12345678901234567890",
		DeviceTokenHash: auth.HashToken(devToken),
		LastSeenAt:      time.Now().UTC(),
	}
	if _, err := r.Save(d); err != nil {
		t.Fatal(err)
	}

	healthRepo, _ := health.NewFileRepository(filepath.Join(tempDir, "health"))
	adapters := &serverHealthAdapters{
		reg: r,
	}
	healthSvc := health.NewService(health.ServiceConfig{
		Config:    health.DefaultEvaluatorConfig(),
		Repo:      healthRepo,
		FactsPort: adapters,
	})

	server := &api.Server{
		Registry: r,
		Token:    "admin-token",
		Health:   healthSvc,
	}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()

	// 通过真实 HTTP 客户端发送不含 runtime 的 PUT /api/v1/devices/dev-legacy-1/facts
	legacyPayload := map[string]any{
		"hostname":      "legacy-node",
		"agent_version": "v0.5.4",
		"os":            "linux",
		"arch":          "amd64",
		"ssh_user":      "root",
		"ssh_port":      22,
		"addresses":     []string{"192.168.1.100"},
	}
	body, _ := json.Marshal(legacyPayload)

	req, _ := http.NewRequest("PUT", httpServer.URL+"/api/v1/devices/dev-legacy-1/facts", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+devToken)
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("real http put facts failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		respBytes, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200 OK from server, got %d: %s", resp.StatusCode, string(respBytes))
	}

	// 评估健康状态：不包含 runtime 的旧 Agent 应当为 healthy，不因缺少运行指标而 degraded
	snap, err := healthSvc.EvaluateDevice(context.Background(), "dev-legacy-1")
	if err != nil {
		t.Fatalf("evaluate device failed: %v", err)
	}
	if snap.Status != health.StatusHealthy {
		t.Fatalf("legacy agent should be evaluated as healthy, got: %s", snap.Status)
	}
}

// TestP1_CrossVersion_v062FactsToCandidateServer verifies the frozen v0.6.2
// platform payloads over a real HTTP listener and candidate Registry.
func TestP1_CrossVersion_v062FactsToCandidateServer(t *testing.T) {
	tests := []struct {
		name    string
		os      string
		runtime map[string]any
	}{
		{name: "windows", os: "windows", runtime: map[string]any{"observed_at": time.Now().UTC(), "logical_cpu_count": 8, "disk_mount": "C:\\"}},
		{name: "darwin", os: "darwin", runtime: map[string]any{"observed_at": time.Now().UTC(), "logical_cpu_count": 8, "load_1": 1.25, "memory_total_bytes": uint64(16 << 30), "memory_available_bytes": uint64(8 << 30), "disk_mount": "/"}},
		{name: "linux", os: "linux", runtime: map[string]any{"observed_at": time.Now().UTC(), "uptime_seconds": 86400, "logical_cpu_count": 4, "load_1": 0.5, "memory_total_bytes": uint64(8 << 30), "memory_available_bytes": uint64(4 << 30), "disk_mount": "/"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempDir := t.TempDir()
			reg, err := registry.Open(filepath.Join(tempDir, "devices.json"))
			if err != nil {
				t.Fatal(err)
			}
			deviceID := "dev-v062-" + tt.name
			deviceToken := "token-v062-" + tt.name
			if _, err := reg.Save(device.Device{
				ID:              deviceID,
				Hostname:        "v062-" + tt.name,
				OS:              tt.os,
				Arch:            "amd64",
				SSHUser:         "user",
				SSHPort:         22,
				PublicKey:       "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILegacyMockKey12345678901234567890",
				DeviceTokenHash: auth.HashToken(deviceToken),
			}); err != nil {
				t.Fatal(err)
			}

			server := httptest.NewServer((&api.Server{Registry: reg, Token: "admin-token"}).Handler())
			defer server.Close()

			payload := map[string]any{
				"hostname": "v062-" + tt.name, "agent_version": "v0.6.2", "os": tt.os, "arch": "amd64",
				"ssh_user": "user", "ssh_port": 22, "addresses": []string{"192.0.2.10"}, "runtime": tt.runtime,
			}
			body, _ := json.Marshal(payload)
			req, _ := http.NewRequest(http.MethodPut, server.URL+"/api/v1/devices/"+deviceID+"/facts", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+deviceToken)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				responseBody, _ := io.ReadAll(resp.Body)
				t.Fatalf("v0.6.2 %s facts status=%d body=%s", tt.name, resp.StatusCode, responseBody)
			}

			saved, err := reg.Get(deviceID)
			if err != nil {
				t.Fatal(err)
			}
			wantCPU := tt.runtime["logical_cpu_count"].(int)
			if saved.AgentVersion != "v0.6.2" || saved.RuntimeFacts == nil || saved.RuntimeFacts.LogicalCPUCount != wantCPU {
				t.Fatalf("unexpected persisted v0.6.2 %s facts: %+v", tt.name, saved)
			}
			if tt.os != "linux" && saved.RuntimeFacts.UptimeSeconds != 0 {
				t.Fatalf("v0.6.2 %s uptime must remain unknown, got %d", tt.name, saved.RuntimeFacts.UptimeSeconds)
			}
		})
	}
}

// 2. 真实网络协议 Webhook 接收端端到端闭环验证：真实 TCP 监听、HMAC-SHA256 校验、firing 去重与 resolved 恢复
func TestP1_EndToEnd_HealthAlertingWebhookLifecycle(t *testing.T) {
	tempDir := t.TempDir()
	r, _ := registry.Open(filepath.Join(tempDir, "devices.json"))
	b := broker.New()

	baseTime := time.Now().UTC()
	mockNow := baseTime

	d := device.Device{
		ID:           "dev-e2e-1",
		Hostname:     "e2e-node",
		AgentVersion: "v0.6.0",
		OS:           "linux",
		Arch:         "amd64",
		SSHUser:      "root",
		SSHPort:      22,
		PublicKey:    "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIE2EMockKey12345678901234567890",
		LastSeenAt:   baseTime,
		RuntimeFacts: &device.RuntimeFacts{
			ObservedAt:           baseTime,
			DiskTotalBytes:       100 * 1024 * 1024 * 1024,
			DiskAvailableBytes:   50 * 1024 * 1024 * 1024,
			MemoryTotalBytes:     16 * 1024 * 1024 * 1024,
			MemoryAvailableBytes: 8 * 1024 * 1024 * 1024,
		},
	}
	_, _ = r.Save(d)

	secret := "test-secret-key-32-bytes-long-for-hmac-sha256"

	var mu sync.Mutex
	var deliveredEvents []string
	var deliveredNotifications []alerting.Notification

	// 真实 Webhook HTTP 接收服务器 (监听真实 TCP loopback)
	webhookServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ev := req.Header.Get("X-HomeAgent-Event")
		sig := req.Header.Get("X-HomeAgent-Signature")
		ts := req.Header.Get("X-HomeAgent-Timestamp")
		bodyBytes, _ := io.ReadAll(req.Body)

		expectedSig := webhook.ComputeSignature(secret, ts, bodyBytes)
		if sig != expectedSig {
			http.Error(w, "unauthorized signature", http.StatusUnauthorized)
			return
		}

		var n alerting.Notification
		if err := json.Unmarshal(bodyBytes, &n); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}

		mu.Lock()
		deliveredEvents = append(deliveredEvents, ev)
		deliveredNotifications = append(deliveredNotifications, n)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"received"}`))
	}))
	defer webhookServer.Close()

	whChannel, err := webhook.NewChannel(webhook.Config{
		ID:        "wh-e2e-real",
		URL:       webhookServer.URL,
		Secret:    secret,
		Timeout:   2 * time.Second,
		AllowHTTP: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	alertRepo, _ := alerting.NewFileRepository(filepath.Join(tempDir, "alerting"))
	alertingSvc := alerting.NewService(alerting.ServiceConfig{
		Repo:         alertRepo,
		NameResolver: &serverNameResolver{reg: r},
		BackoffSchedule: func(attemptNum int, retryAfter time.Duration) time.Duration {
			return 10 * time.Millisecond
		},
	})
	alertingSvc.RegisterChannel(whChannel)

	healthRepo, _ := health.NewFileRepository(filepath.Join(tempDir, "health"))
	adapters := &serverHealthAdapters{
		reg:    r,
		broker: b,
	}

	cfg := health.DefaultEvaluatorConfig()
	cfg.StaleAfter = 15 * time.Minute
	cfg.OfflineAfter = 30 * time.Minute
	cfg.OfflinePendingFor = 5 * time.Minute

	healthSvc := health.NewService(health.ServiceConfig{
		Config:    cfg,
		Repo:      healthRepo,
		FactsPort: adapters,
		Clock:     health.ClockFunc(func() time.Time { return mockNow }),
	})
	healthSvc.RegisterListener(func(ctx context.Context, events []health.HealthEvent) {
		alertingSvc.HandleHealthEvents(ctx, events)
	})

	ctx := context.Background()

	// Step 1: 初始评估 (Healthy)
	snap1, _ := healthSvc.EvaluateDevice(ctx, "dev-e2e-1")
	if snap1.Status != health.StatusHealthy {
		t.Fatalf("expected healthy, got %s", snap1.Status)
	}
	mu.Lock()
	if len(deliveredEvents) != 0 {
		t.Fatalf("healthy status should not trigger webhook alerts")
	}
	mu.Unlock()

	// Step 2: 模拟时间前进 40 分钟 -> 设备在 40m 前离线，触发 Offline
	mockNow = baseTime.Add(40 * time.Minute)

	snap2, _ := healthSvc.EvaluateDevice(ctx, "dev-e2e-1")
	if snap2.Status != health.StatusOffline {
		t.Fatalf("expected offline, got %s", snap2.Status)
	}

	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	if len(deliveredEvents) != 1 || deliveredEvents[0] != "alert.firing" {
		t.Fatalf("expected 1 alert.firing notification, got %v", deliveredEvents)
	}
	if deliveredNotifications[0].Alert.ReasonCode != "device_offline" {
		t.Fatalf("expected device_offline alert reason, got %s", deliveredNotifications[0].Alert.ReasonCode)
	}
	if deliveredNotifications[0].Device.HealthStatus != health.StatusOffline {
		t.Fatalf("expected device health status to be offline, got: %s", deliveredNotifications[0].Device.HealthStatus)
	}
	mu.Unlock()

	// Step 3: 重复求值 -> 验证去重，不重复产生 firing
	snap3, _ := healthSvc.EvaluateDevice(ctx, "dev-e2e-1")
	if snap3.Status != health.StatusOffline {
		t.Fatalf("expected still offline, got %s", snap3.Status)
	}
	mu.Lock()
	if len(deliveredEvents) != 1 {
		t.Fatalf("duplicate evaluation must not re-dispatch firing alert, count: %d", len(deliveredEvents))
	}
	mu.Unlock()

	// Step 4: 设备重新上线上报 -> 恢复 Healthy 并触发 alert.resolved
	_ = r.TouchLastSeen("dev-e2e-1")
	mockNow = time.Now().UTC()

	snap4, _ := healthSvc.EvaluateDevice(ctx, "dev-e2e-1")
	if snap4.Status != health.StatusHealthy {
		t.Fatalf("expected recovered healthy, got %s", snap4.Status)
	}

	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	if len(deliveredEvents) != 2 || deliveredEvents[1] != "alert.resolved" {
		t.Fatalf("expected 2nd event to be alert.resolved, got %v", deliveredEvents)
	}
	if deliveredNotifications[1].Device.HealthStatus != health.StatusHealthy {
		t.Fatalf("expected resolved notification to show healthy status, got: %s", deliveredNotifications[1].Device.HealthStatus)
	}
	mu.Unlock()
}
