package main

import (
	"bytes"
	"context"
	"encoding/json"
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
	"homeagent/internal/device"
	"homeagent/internal/devicestate"
	"homeagent/internal/health"
	"homeagent/internal/prefixstate"
	"homeagent/internal/registry"
)

// 3. 服务端重启恢复测试：验证重启后持久化状态正确保留且不产生告警风暴
func TestP1_ServerRestart_PreservesFiringStateAndNoDuplicateFiring(t *testing.T) {
	tempDir := t.TempDir()
	alertDir := filepath.Join(tempDir, "alerting")
	repo1, _ := alerting.NewFileRepository(alertDir)

	now := time.Now().UTC()
	alert := alerting.Alert{
		ID:                   "alt_disk_123",
		Fingerprint:          alerting.ComputeFingerprint("dev-restart-1", "disk_space_low"),
		DeviceID:             "dev-restart-1",
		ReasonCode:           "disk_space_low",
		Severity:             health.SeverityWarning,
		State:                alerting.AlertFiring,
		OpenedAt:             now.Add(-1 * time.Hour),
		LastObservedAt:       now.Add(-10 * time.Minute),
		Summary:              "磁盘空间不足",
		FiringNotified:       true,
		NotificationRevision: 1,
	}
	_ = repo1.SaveAlert(context.Background(), alert)

	// 重启 Server：重新初始化 Repo 和 Service
	repo2, err := alerting.NewFileRepository(alertDir)
	if err != nil {
		t.Fatalf("failed to reload repo on restart: %v", err)
	}

	var mu sync.Mutex
	var delivered []string
	realReceiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		delivered = append(delivered, r.Header.Get("X-HomeAgent-Event"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer realReceiver.Close()

	wh, err := webhook.NewChannel(webhook.Config{
		ID:        "wh-test",
		URL:       realReceiver.URL,
		Secret:    "secret-32-bytes-long-key-for-test-restart",
		Timeout:   time.Second,
		AllowHTTP: true,
	})
	if err != nil {
		t.Fatalf("failed to create webhook channel: %v", err)
	}

	svc2 := alerting.NewService(alerting.ServiceConfig{
		Repo: repo2,
	})
	svc2.RegisterChannel(wh)
	_ = svc2.RecoverPendingRetries(context.Background())

	// 重启后收到相同的持续 health event (changed / opened)
	ev := health.HealthEvent{
		ID:         "hevt-1",
		DeviceID:   "dev-restart-1",
		Type:       "changed",
		ReasonCode: "disk_space_low",
		Severity:   health.SeverityWarning,
		OccurredAt: now,
	}

	svc2.HandleHealthEvents(context.Background(), []health.HealthEvent{ev})

	// 确认：重启后持续故障不会引发告警风暴或重复发送 firing
	mu.Lock()
	if len(delivered) != 0 {
		t.Fatalf("restarting server should not duplicate firing alert for already notified issue, got %v", delivered)
	}
	mu.Unlock()

	// 验证恢复事件仍能正确关联原 Alert ID
	evResolved := health.HealthEvent{
		ID:         "hevt-2",
		DeviceID:   "dev-restart-1",
		Type:       "resolved",
		ReasonCode: "disk_space_low",
		Severity:   health.SeverityWarning,
		OccurredAt: now.Add(5 * time.Minute),
	}
	svc2.HandleHealthEvents(context.Background(), []health.HealthEvent{evResolved})

	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	if len(delivered) != 1 || delivered[0] != "alert.resolved" {
		t.Fatalf("expected resolved notification to be dispatched, got %v", delivered)
	}
	mu.Unlock()

	storedAlert, _ := repo2.GetAlert(context.Background(), "alt_disk_123")
	if storedAlert == nil || storedAlert.State != alerting.AlertResolved || storedAlert.ResolvedAt == nil {
		t.Fatalf("expected original alert to be marked resolved, got %+v", storedAlert)
	}
}

// 4. 关键反例测试：未授权 3xx 重定向安全拒绝、401 签名防伪、429 有限重试与错误分类
func TestP1_Webhook_SecurityAndRetryAntiPatterns(t *testing.T) {
	secret := "my-secret-key-at-least-32-bytes-length"

	// 反例 1: 3xx 重定向安全拒绝 (真实 HTTP 服务器返回 301 Location)
	redirectServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://unauthorized-domain.com/leaked", http.StatusMovedPermanently)
	}))
	defer redirectServer.Close()

	chRedir, _ := webhook.NewChannel(webhook.Config{
		ID:        "ch-redir",
		URL:       redirectServer.URL,
		Secret:    secret,
		Timeout:   time.Second,
		AllowHTTP: true,
	})
	resRedir := chRedir.Deliver(context.Background(), alerting.Notification{Event: "alert.firing"})
	if resRedir.StatusCode != http.StatusMovedPermanently || resRedir.Retryable || resRedir.ErrorCode != "redirect_rejected" {
		t.Fatalf("expected redirect to be safely rejected without following, got %+v", resRedir)
	}

	// 反例 2: 签名错误安全失败 (真实 HTTP 接收方校验签名失败返回 401)
	authFailServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized signature mismatch", http.StatusUnauthorized)
	}))
	defer authFailServer.Close()

	chAuth, _ := webhook.NewChannel(webhook.Config{
		ID:        "ch-auth",
		URL:       authFailServer.URL,
		Secret:    secret,
		Timeout:   time.Second,
		AllowHTTP: true,
	})
	resAuth := chAuth.Deliver(context.Background(), alerting.Notification{Event: "alert.firing"})
	if resAuth.StatusCode != http.StatusUnauthorized || resAuth.Retryable {
		t.Fatalf("expected 401 to be classified as non-retryable config error, got %+v", resAuth)
	}

	// 反例 3: 429 限流带 Retry-After 响应头正确分类为 Retryable (真实 HTTP 响应)
	rateLimitServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte("too many requests"))
	}))
	defer rateLimitServer.Close()

	chRate, _ := webhook.NewChannel(webhook.Config{
		ID:        "ch-rate",
		URL:       rateLimitServer.URL,
		Secret:    secret,
		Timeout:   time.Second,
		AllowHTTP: true,
	})
	resRate := chRate.Deliver(context.Background(), alerting.Notification{Event: "alert.firing"})
	if resRate.StatusCode != http.StatusTooManyRequests || !resRate.Retryable || resRate.RetryAfter != 30*time.Second {
		t.Fatalf("expected 429 with 30s Retry-After to be classified as Retryable, got %+v", resRate)
	}
}

//  4. 根因回归链：旧行为 (无持久化重启 -> 409 -> LastSeenAt 不刷新 -> 16m 后 ddns_prefix_stale)
//     新行为 (持久化递增 -> 200 -> LastSeenAt 刷新 -> 保持 Healthy)
//     恢复行为 (本地回退 -> 409 结构化恢复 -> 有界追赶成功 -> 保持 Healthy)
func TestP1_RootCauseRegression_PersistentRevisionsAndDDNSHealth(t *testing.T) {
	tempDir := t.TempDir()
	reg, err := registry.Open(filepath.Join(tempDir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}

	routerID := "router-root-cause"
	routerToken := "router-tok-123"
	nodeID := "node-root-cause"
	nodeToken := "node-tok-123"

	t0 := time.Now().UTC()
	mockNow := t0

	if _, err := reg.Save(device.Device{
		ID:              routerID,
		Hostname:        "openwrt-router",
		OS:              "linux",
		Arch:            "mipsle",
		AgentVersion:    "v0.6.3",
		SSHUser:         "root",
		SSHPort:         22,
		PublicKey:       "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIRouterKey1234567890",
		DeviceTokenHash: auth.HashToken(routerToken),
		LastSeenAt:      t0,
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := reg.Save(device.Device{
		ID:              nodeID,
		Hostname:        "windows-pc",
		OS:              "windows",
		Arch:            "amd64",
		AgentVersion:    "v0.6.3",
		SSHUser:         "root",
		SSHPort:         22,
		PublicKey:       "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAINodeKey1234567890",
		DeviceTokenHash: auth.HashToken(nodeToken),
		LastSeenAt:      t0,
	}); err != nil {
		t.Fatal(err)
	}

	prefixStore := prefixstate.NewMemoryStore()
	prefixSvc := prefixstate.NewService(prefixStore)
	devStateSvc := devicestate.NewService(nil)
	healthRepo, _ := health.NewFileRepository(filepath.Join(tempDir, "health"))
	adapters := &serverHealthAdapters{
		reg:         reg,
		devState:    devStateSvc,
		prefixState: prefixSvc,
	}

	healthSvc := health.NewService(health.ServiceConfig{
		Config:    health.DefaultEvaluatorConfig(),
		Repo:      healthRepo,
		FactsPort: adapters,
		DDNSPort:  adapters,
		Clock:     health.ClockFunc(func() time.Time { return mockNow }),
	})

	sm, _ := auth.NewSessionManager("")
	apiServer := &api.Server{
		Registry:           reg,
		SessionManager:     sm,
		Token:              "admin-token",
		DeviceStateService: devStateSvc,
		PrefixStateService: prefixSvc,
		Health:             healthSvc,
	}
	server := httptest.NewServer(apiServer.Handler())
	defer server.Close()

	// 初始状态：普通节点上报 IPv6 地址 2001:db8:1::10
	nodePayload := map[string]any{
		"network_id":  "home",
		"revision":    1,
		"observed_at": t0,
		"ipv6_addresses": []map[string]any{
			{"address": "2001:db8:1::10", "interface": "Ethernet", "temporary": false, "deprecated": false},
		},
	}
	nodeBody, _ := json.Marshal(nodePayload)
	reqNode, _ := http.NewRequest(http.MethodPut, server.URL+"/api/v1/devices/"+nodeID+"/network-state", bytes.NewReader(nodeBody))
	reqNode.Header.Set("Authorization", "Bearer "+nodeToken)
	reqNode.Header.Set("Content-Type", "application/json")
	respNode, err := http.DefaultClient.Do(reqNode)
	if err != nil || respNode.StatusCode != http.StatusOK {
		t.Fatalf("node put network-state failed: resp=%v err=%v", respNode, err)
	}
	_ = respNode.Body.Close()

	// Step 1 (旧行为因果链验证):
	// 1.1 路由器以 revision 9 首次上报前缀 2001:db8:1::/64
	p1Payload := map[string]any{
		"network_id":  "home",
		"revision":    9,
		"observed_at": t0,
		"prefixes": []map[string]any{
			{"prefix": "2001:db8:1::/64"},
		},
	}
	p1Body, _ := json.Marshal(p1Payload)
	reqP1, _ := http.NewRequest(http.MethodPut, server.URL+"/api/v1/devices/"+routerID+"/network-prefixes", bytes.NewReader(p1Body))
	reqP1.Header.Set("Authorization", "Bearer "+routerToken)
	reqP1.Header.Set("Content-Type", "application/json")
	respP1, err := http.DefaultClient.Do(reqP1)
	if err != nil || respP1.StatusCode != http.StatusOK {
		t.Fatalf("router put network-prefixes rev 9 failed: resp=%v err=%v", respP1, err)
	}
	_ = respP1.Body.Close()

	// 1.2 模拟时间推进：前缀状态在 16 分钟前记录
	ps, _ := prefixSvc.GetByNetwork("home")
	ps.LastSeenAt = time.Now().UTC().Add(-16 * time.Minute)
	_ = prefixStore.Save(*ps)
	mockNow = time.Now().UTC()
	_ = reg.TouchLastSeen(nodeID)
	_ = reg.TouchLastSeen(routerID)

	// 1.3 模拟 Agent 进程重启（旧版未持久化 revision 从 1 重新开始）发送心跳
	pOldPayload := map[string]any{
		"network_id":  "home",
		"revision":    1,
		"observed_at": time.Now().UTC(),
		"prefixes": []map[string]any{
			{"prefix": "2001:db8:1::/64"},
		},
	}
	pOldBody, _ := json.Marshal(pOldPayload)
	reqOld, _ := http.NewRequest(http.MethodPut, server.URL+"/api/v1/devices/"+routerID+"/network-prefixes", bytes.NewReader(pOldBody))
	reqOld.Header.Set("Authorization", "Bearer "+routerToken)
	reqOld.Header.Set("Content-Type", "application/json")
	respOld, err := http.DefaultClient.Do(reqOld)
	if err != nil {
		t.Fatal(err)
	}
	_ = respOld.Body.Close()
	if respOld.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 conflict for low revision 1, got %d", respOld.StatusCode)
	}

	// 1.4 验证因心跳被 409 拒绝且 LastSeenAt 未刷新，DDNS 设备触发 ddns_prefix_stale 导致 degraded
	mockNow = time.Now().UTC()
	snap1, err := healthSvc.EvaluateDevice(context.Background(), nodeID)
	if err != nil {
		t.Fatal(err)
	}
	if snap1.Status != health.StatusDegraded {
		t.Fatalf("expected degraded status after 16m without accepted prefix refresh, got %s (reasons: %+v)", snap1.Status, snap1.Reasons)
	}
	hasStaleReason := false
	for _, r := range snap1.Reasons {
		if r.Code == "ddns_prefix_stale" && r.State == health.RuleFiring {
			hasStaleReason = true
			break
		}
	}
	if !hasStaleReason {
		t.Fatalf("expected firing ddns_prefix_stale reason, got reasons: %+v", snap1.Reasons)
	}

	// Step 2 (新行为验证：持久化递增成功刷新 LastSeenAt 并恢复 Healthy):
	// 持久化递增上报 revision 10
	pNewPayload := map[string]any{
		"network_id":  "home",
		"revision":    10,
		"observed_at": time.Now().UTC(),
		"prefixes": []map[string]any{
			{"prefix": "2001:db8:1::/64"},
		},
	}
	pNewBody, _ := json.Marshal(pNewPayload)
	reqNew, _ := http.NewRequest(http.MethodPut, server.URL+"/api/v1/devices/"+routerID+"/network-prefixes", bytes.NewReader(pNewBody))
	reqNew.Header.Set("Authorization", "Bearer "+routerToken)
	reqNew.Header.Set("Content-Type", "application/json")
	respNew, err := http.DefaultClient.Do(reqNew)
	if err != nil || respNew.StatusCode != http.StatusOK {
		t.Fatalf("router put network-prefixes rev 10 failed: resp=%v err=%v", respNew, err)
	}
	_ = respNew.Body.Close()

	// 评估健康状态 -> 恢复 Healthy
	snap2, err := healthSvc.EvaluateDevice(context.Background(), nodeID)
	if err != nil {
		t.Fatal(err)
	}
	if snap2.Status != health.StatusHealthy {
		t.Fatalf("expected healthy status after accepted revision 10 refresh, got %s (reasons: %+v)", snap2.Status, snap2.Reasons)
	}

	// Step 3 (恢复行为验证：本地回退收到 409 后自动追赶成功):
	// 再次模拟状态过期
	ps2, _ := prefixSvc.GetByNetwork("home")
	ps2.LastSeenAt = time.Now().UTC().Add(-16 * time.Minute)
	_ = prefixStore.Save(*ps2)

	// 发送旧 revision 1 -> 得到 409 current_revision: 10
	reqConflict, _ := http.NewRequest(http.MethodPut, server.URL+"/api/v1/devices/"+routerID+"/network-prefixes", bytes.NewReader(pOldBody))
	reqConflict.Header.Set("Authorization", "Bearer "+routerToken)
	reqConflict.Header.Set("Content-Type", "application/json")
	respConflict, err := http.DefaultClient.Do(reqConflict)
	if err != nil || respConflict.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 conflict, got status=%d err=%v", respConflict.StatusCode, err)
	}
	var conflictData map[string]any
	_ = json.NewDecoder(respConflict.Body).Decode(&conflictData)
	_ = respConflict.Body.Close()

	if conflictData["error"] != "revision_conflict" || conflictData["current_revision"] != float64(10) {
		t.Fatalf("unexpected 409 conflict body: %+v", conflictData)
	}

	// 模拟追赶计算 next_revision = max(1, 10) + 1 = 11 并上报
	catchupPayload := map[string]any{
		"network_id":  "home",
		"revision":    11,
		"observed_at": time.Now().UTC(),
		"prefixes": []map[string]any{
			{"prefix": "2001:db8:1::/64"},
		},
	}
	catchupBody, _ := json.Marshal(catchupPayload)
	reqCatchup, _ := http.NewRequest(http.MethodPut, server.URL+"/api/v1/devices/"+routerID+"/network-prefixes", bytes.NewReader(catchupBody))
	reqCatchup.Header.Set("Authorization", "Bearer "+routerToken)
	reqCatchup.Header.Set("Content-Type", "application/json")
	respCatchup, err := http.DefaultClient.Do(reqCatchup)
	if err != nil || respCatchup.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK after catchup revision 11, got status=%d err=%v", respCatchup.StatusCode, err)
	}
	_ = respCatchup.Body.Close()

	snap3, err := healthSvc.EvaluateDevice(context.Background(), nodeID)
	if err != nil {
		t.Fatal(err)
	}
	if snap3.Status != health.StatusHealthy {
		t.Fatalf("expected healthy status after catchup, got %s", snap3.Status)
	}
}
