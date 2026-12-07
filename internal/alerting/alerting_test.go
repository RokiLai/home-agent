package alerting

import (
	"context"
	"os"
	"testing"
	"time"

	"homeagent/internal/health"
)

type mockChannel struct {
	id        string
	delivered []Notification
	returnRes DeliveryResult
}

func (m *mockChannel) ID() string {
	return m.id
}

func (m *mockChannel) Type() string {
	return "mock"
}

func (m *mockChannel) Deliver(ctx context.Context, n Notification) DeliveryResult {
	m.delivered = append(m.delivered, n)
	return m.returnRes
}

func TestAlerting_FingerprintAndSilence(t *testing.T) {
	fp1 := ComputeFingerprint("dev-1", "device_offline")
	fp2 := ComputeFingerprint("dev-1", "device_offline")
	fp3 := ComputeFingerprint("dev-1", "heartbeat_stale")

	if fp1 != fp2 {
		t.Fatalf("expected identical fingerprints, got %s and %s", fp1, fp2)
	}
	if fp1 == fp3 {
		t.Fatalf("expected different fingerprints for different reasons")
	}

	now := time.Now().UTC()
	sil := Silence{
		ID:         "sil-1",
		DeviceID:   "dev-1",
		ReasonCode: "device_offline",
		StartsAt:   now.Add(-10 * time.Minute),
		EndsAt:     now.Add(10 * time.Minute),
	}

	if !sil.Matches("dev-1", "device_offline", now) {
		t.Fatalf("expected silence to match")
	}
	if sil.Matches("dev-2", "device_offline", now) {
		t.Fatalf("silence for dev-1 should not match dev-2")
	}
	if sil.Matches("dev-1", "heartbeat_stale", now) {
		t.Fatalf("silence for device_offline should not match heartbeat_stale")
	}
	if sil.Matches("dev-1", "device_offline", now.Add(20*time.Minute)) {
		t.Fatalf("expired silence should not match")
	}
}

func TestAlerting_LifecycleAndNotifications(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "alerting_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	repo, err := NewFileRepository(tmpDir)
	if err != nil {
		t.Fatal(err)
	}

	svc := NewService(ServiceConfig{
		Repo: repo,
	})

	mockCh := &mockChannel{
		id: "ch-1",
		returnRes: DeliveryResult{
			StatusCode: 200,
			Retryable:  false,
		},
	}
	svc.RegisterChannel(mockCh)

	ctx := context.Background()
	now := time.Now().UTC()

	// 1. 发送 opened 事件 -> 触发 firing 告警并分发通知
	evOpened := health.HealthEvent{
		ID:         "hevt-1",
		DeviceID:   "dev-1",
		Type:       "opened",
		ReasonCode: "device_offline",
		Severity:   health.SeverityCritical,
		OccurredAt: now,
	}

	svc.HandleHealthEvents(ctx, []health.HealthEvent{evOpened})

	if len(mockCh.delivered) != 1 {
		t.Fatalf("expected 1 delivered notification, got %d", len(mockCh.delivered))
	}
	if mockCh.delivered[0].Event != "alert.firing" {
		t.Fatalf("expected alert.firing event, got %s", mockCh.delivered[0].Event)
	}

	// 验证 Alert 持久化状态
	fp := ComputeFingerprint("dev-1", "device_offline")
	alert, err := repo.FindActiveAlertByFingerprint(ctx, fp)
	if err != nil || alert == nil {
		t.Fatalf("expected active alert, got %+v", alert)
	}
	if !alert.FiringNotified {
		t.Fatalf("expected FiringNotified to be true")
	}

	// 2. 发送 resolved 事件 -> 触发 resolved 通知并结束告警
	now2 := now.Add(10 * time.Minute)
	evResolved := health.HealthEvent{
		ID:         "hevt-2",
		DeviceID:   "dev-1",
		Type:       "resolved",
		ReasonCode: "device_offline",
		Severity:   health.SeverityCritical,
		OccurredAt: now2,
	}
	svc.HandleHealthEvents(ctx, []health.HealthEvent{evResolved})

	if len(mockCh.delivered) != 2 {
		t.Fatalf("expected 2 delivered notifications, got %d", len(mockCh.delivered))
	}
	if mockCh.delivered[1].Event != "alert.resolved" {
		t.Fatalf("expected alert.resolved event, got %s", mockCh.delivered[1].Event)
	}

	// 验证已无 active alert
	activeAfter, _ := repo.FindActiveAlertByFingerprint(ctx, fp)
	if activeAfter != nil {
		t.Fatalf("expected no active alert after resolution, got %+v", activeAfter)
	}
}

func TestAlerting_FiniteRetry(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "alerting_retry_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	repo, _ := NewFileRepository(tmpDir)
	svc := NewService(ServiceConfig{
		Repo: repo,
		BackoffSchedule: func(attemptNum int, retryAfter time.Duration) time.Duration {
			return 5 * time.Millisecond
		},
	})

	attemptsCount := 0
	doneCh := make(chan struct{})
	retryCh := &mockChannelWithCounter{
		id: "ch-retry",
		deliverFn: func(ctx context.Context, n Notification) DeliveryResult {
			attemptsCount++
			if attemptsCount < 3 {
				return DeliveryResult{
					StatusCode: 500,
					Retryable:  true,
					ErrorCode:  "server_error",
				}
			}
			defer close(doneCh)
			return DeliveryResult{
				StatusCode: 200,
				Retryable:  false,
			}
		},
	}
	svc.RegisterChannel(retryCh)

	ev := health.HealthEvent{
		ID:         "hevt-retry",
		DeviceID:   "dev-retry-1",
		Type:       "opened",
		ReasonCode: "disk_space_low",
		Severity:   health.SeverityWarning,
		OccurredAt: time.Now().UTC(),
	}

	svc.HandleHealthEvents(context.Background(), []health.HealthEvent{ev})

	// 等待后台重试完成
	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for async retries, count=%d", attemptsCount)
	}

	// 等待异步落盘完成，避免在 I/O 竞争下被固定睡眠误伤
	waitForAlertingCondition(2*time.Second, func() bool {
		deliveries, _, err := repo.ListDeliveryAttempts(context.Background(), DeliveryFilter{ChannelID: "ch-retry"})
		if err != nil || len(deliveries) != 3 {
			return false
		}
		alerts, _, err := repo.ListAlerts(context.Background(), AlertFilter{DeviceID: "dev-retry-1"})
		return err == nil && len(alerts) == 1 && alerts[0].FiringNotified
	})

	// 验证重试成功送达 (共尝试 3 次)
	if attemptsCount != 3 {
		t.Fatalf("expected exactly 3 attempts until success, got %d", attemptsCount)
	}

	deliveries, _, _ := repo.ListDeliveryAttempts(context.Background(), DeliveryFilter{ChannelID: "ch-retry"})
	if len(deliveries) != 3 {
		t.Fatalf("expected 3 recorded delivery attempts, got %d", len(deliveries))
	}
}

func TestAlerting_RetryCancellationOnResolved(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "alerting_cancel_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	repo, _ := NewFileRepository(tmpDir)
	svc := NewService(ServiceConfig{
		Repo: repo,
		BackoffSchedule: func(attemptNum int, retryAfter time.Duration) time.Duration {
			return 200 * time.Millisecond
		},
	})

	attemptsCount := 0
	retryCh := &mockChannelWithCounter{
		id: "ch-cancel",
		deliverFn: func(ctx context.Context, n Notification) DeliveryResult {
			attemptsCount++
			return DeliveryResult{
				StatusCode: 500,
				Retryable:  true,
			}
		},
	}
	svc.RegisterChannel(retryCh)

	now := time.Now().UTC()
	evOpened := health.HealthEvent{
		ID:         "hevt-cancel-1",
		DeviceID:   "dev-cancel-1",
		Type:       "opened",
		ReasonCode: "disk_space_low",
		Severity:   health.SeverityWarning,
		OccurredAt: now,
	}
	svc.HandleHealthEvents(context.Background(), []health.HealthEvent{evOpened})

	// 此时第 1 次尝试已失败，进入重试等待 (200ms)
	// 立即发送 resolved 事件，取消 firing 重试
	evResolved := health.HealthEvent{
		ID:         "hevt-cancel-2",
		DeviceID:   "dev-cancel-1",
		Type:       "resolved",
		ReasonCode: "disk_space_low",
		Severity:   health.SeverityWarning,
		OccurredAt: now.Add(10 * time.Millisecond),
	}
	svc.HandleHealthEvents(context.Background(), []health.HealthEvent{evResolved})

	// 等待超过 200ms
	time.Sleep(300 * time.Millisecond)

	// 验证重试已被及时取消，未发生后续无意义的 firing 重试
	if attemptsCount > 1 {
		t.Fatalf("expected retry to be cancelled after resolution, but got %d attempts", attemptsCount)
	}
}

func TestAlerting_CorruptedRepository_SafeFailure(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "alerting_corrupt_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	corruptedPath := tmpDir + "/alerts.json"
	_ = os.WriteFile(corruptedPath, []byte("invalid-alerts-json-data"), 0600)

	// 验证损坏文件安全失败
	_, err = NewFileRepository(tmpDir)
	if err == nil {
		t.Fatal("expected NewFileRepository to safely fail on corrupted alerts file")
	}

	// 验证未知 SchemaVersion != 1 安全失败
	_ = os.WriteFile(corruptedPath, []byte(`{"schema_version":999,"alerts":[]}`), 0600)
	_, err = NewFileRepository(tmpDir)
	if err == nil {
		t.Fatal("expected NewFileRepository to safely fail on unknown schema version 999")
	}
}

type mockChannelWithCounter struct {
	id        string
	deliverFn func(context.Context, Notification) DeliveryResult
}

func (m *mockChannelWithCounter) ID() string {
	return m.id
}

func (m *mockChannelWithCounter) Type() string {
	return "mock_counter"
}

func (m *mockChannelWithCounter) Deliver(ctx context.Context, n Notification) DeliveryResult {
	if m.deliverFn != nil {
		return m.deliverFn(ctx, n)
	}
	return DeliveryResult{StatusCode: 200}
}

func waitForAlertingCondition(timeout time.Duration, check func() bool) bool {
	deadline := time.Now().Add(timeout)
	for {
		if check() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
}
