package alerting

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"homeagent/internal/health"
)

func TestAlerting_MultiChannelIndependentRetry(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "alerting_multi_ch_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	repo, _ := NewFileRepository(tmpDir)
	svc := NewService(ServiceConfig{
		Repo: repo,
		BackoffSchedule: func(attemptNum int, retryAfter time.Duration) time.Duration {
			return 10 * time.Millisecond
		},
	})

	var countA, countB int
	var mu sync.Mutex
	doneA := make(chan struct{})
	doneB := make(chan struct{})

	chA := &mockChannelWithCounter{
		id: "ch-a",
		deliverFn: func(ctx context.Context, n Notification) DeliveryResult {
			mu.Lock()
			countA++
			cur := countA
			mu.Unlock()
			if cur < 2 {
				return DeliveryResult{StatusCode: 500, Retryable: true}
			}
			close(doneA)
			return DeliveryResult{StatusCode: 200}
		},
	}

	chB := &mockChannelWithCounter{
		id: "ch-b",
		deliverFn: func(ctx context.Context, n Notification) DeliveryResult {
			mu.Lock()
			countB++
			cur := countB
			mu.Unlock()
			if cur < 3 {
				return DeliveryResult{StatusCode: 500, Retryable: true}
			}
			close(doneB)
			return DeliveryResult{StatusCode: 200}
		},
	}

	svc.RegisterChannel(chA)
	svc.RegisterChannel(chB)

	ev := health.HealthEvent{
		ID:         "hevt-multi",
		DeviceID:   "dev-multi-1",
		Type:       "opened",
		ReasonCode: "disk_space_low",
		Severity:   health.SeverityWarning,
		OccurredAt: time.Now().UTC(),
	}
	svc.HandleHealthEvents(context.Background(), []health.HealthEvent{ev})

	select {
	case <-doneA:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for chA retry")
	}

	select {
	case <-doneB:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for chB retry")
	}

	mu.Lock()
	if countA != 2 || countB != 3 {
		t.Fatalf("expected chA=2, chB=3 attempts, got chA=%d, chB=%d", countA, countB)
	}
	mu.Unlock()
}

func TestAlerting_ResolvedDeliveryRetry(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "alerting_res_retry_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	repo, _ := NewFileRepository(tmpDir)
	svc := NewService(ServiceConfig{
		Repo: repo,
		BackoffSchedule: func(attemptNum int, retryAfter time.Duration) time.Duration {
			return 10 * time.Millisecond
		},
	})

	firingDone := make(chan struct{})
	resolvedDone := make(chan struct{})
	resolvedAttempts := 0

	ch := &mockChannelWithCounter{
		id: "ch-res",
		deliverFn: func(ctx context.Context, n Notification) DeliveryResult {
			if n.Event == "alert.firing" {
				close(firingDone)
				return DeliveryResult{StatusCode: 200}
			}
			if n.Event == "alert.resolved" {
				resolvedAttempts++
				if resolvedAttempts < 2 {
					return DeliveryResult{StatusCode: 500, Retryable: true}
				}
				defer close(resolvedDone)
				return DeliveryResult{StatusCode: 200}
			}
			return DeliveryResult{StatusCode: 200}
		},
	}
	svc.RegisterChannel(ch)

	now := time.Now().UTC()
	evFiring := health.HealthEvent{
		ID:         "hevt-f-1",
		DeviceID:   "dev-res-1",
		Type:       "opened",
		ReasonCode: "disk_space_low",
		Severity:   health.SeverityWarning,
		OccurredAt: now,
	}
	svc.HandleHealthEvents(context.Background(), []health.HealthEvent{evFiring})

	<-firingDone

	evResolved := health.HealthEvent{
		ID:         "hevt-r-1",
		DeviceID:   "dev-res-1",
		Type:       "resolved",
		ReasonCode: "disk_space_low",
		Severity:   health.SeverityWarning,
		OccurredAt: now.Add(time.Minute),
	}
	svc.HandleHealthEvents(context.Background(), []health.HealthEvent{evResolved})

	select {
	case <-resolvedDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for resolved notification retry, attempts=%d", resolvedAttempts)
	}

	if resolvedAttempts != 2 {
		t.Fatalf("expected resolved notification to succeed on 2nd attempt, got %d", resolvedAttempts)
	}
}

func TestAlerting_ServerRestartPendingRetryRecovery(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "alerting_restart_recovery_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	repo1, _ := NewFileRepository(tmpDir)

	now := time.Now().UTC()
	alert := Alert{
		ID:                   "alt-rec-1",
		Fingerprint:          ComputeFingerprint("dev-rec-1", "disk_space_low"),
		DeviceID:             "dev-rec-1",
		ReasonCode:           "disk_space_low",
		Severity:             health.SeverityWarning,
		State:                AlertFiring,
		OpenedAt:             now.Add(-10 * time.Minute),
		LastObservedAt:       now,
		Summary:              "磁盘空间不足",
		FiringNotified:       false,
		NotificationRevision: 1,
	}
	_ = repo1.SaveAlert(context.Background(), alert)

	nextRetry := now.Add(5 * time.Millisecond)
	attempt1 := DeliveryAttempt{
		ID:            "dlv_rec_1",
		AlertID:       "alt-rec-1",
		ChannelID:     "ch-rec",
		Event:         "alert.firing",
		DeliveryID:    "dlv_original_firing_123",
		AttemptNumber: 1,
		StartedAt:     now,
		FinishedAt:    now,
		StatusCode:    500,
		ErrorCode:     "server_error",
		Delivered:     false,
		NextRetryAt:   &nextRetry,
	}
	_ = repo1.RecordDeliveryAttempt(context.Background(), attempt1)

	// 重启 Server：初始化新 Repo 和 Service
	repo2, err := NewFileRepository(tmpDir)
	if err != nil {
		t.Fatal(err)
	}

	svc2 := NewService(ServiceConfig{
		Repo: repo2,
		BackoffSchedule: func(attemptNum int, retryAfter time.Duration) time.Duration {
			return 10 * time.Millisecond
		},
	})

	recoveredDone := make(chan struct{})
	var receivedDeliveryID string
	ch := &mockChannelWithCounter{
		id: "ch-rec",
		deliverFn: func(ctx context.Context, n Notification) DeliveryResult {
			if n.Alert.ID == "alt-rec-1" && n.Event == "alert.firing" {
				receivedDeliveryID = n.DeliveryID
				defer close(recoveredDone)
				return DeliveryResult{StatusCode: 200}
			}
			return DeliveryResult{StatusCode: 200}
		},
	}
	svc2.RegisterChannel(ch)

	// 执行启动恢复
	if err := svc2.RecoverPendingRetries(context.Background()); err != nil {
		t.Fatalf("RecoverPendingRetries failed: %v", err)
	}

	select {
	case <-recoveredDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for pending retry recovery after restart")
	}

	// 确认重启后依然保留原有的 delivery_id，保证接收方幂等
	if receivedDeliveryID != "dlv_original_firing_123" {
		t.Fatalf("expected delivery_id to be preserved as 'dlv_original_firing_123', got %q", receivedDeliveryID)
	}

	// 等待异步落盘将 FiringNotified 持久化为 true
	waitForAlertingCondition(2*time.Second, func() bool {
		alertState, getErr := repo2.GetAlert(context.Background(), "alt-rec-1")
		return getErr == nil && alertState != nil && alertState.FiringNotified
	})

	updatedAlert, _ := repo2.GetAlert(context.Background(), "alt-rec-1")
	if updatedAlert == nil || !updatedAlert.FiringNotified {
		t.Fatalf("expected alert FiringNotified to become true after recovery, got %+v", updatedAlert)
	}
}

func TestAlerting_ResolvedPendingRecovery_NotOverwrittenBySuccessfulFiring(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "alerting_res_not_overwritten_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	repo1, _ := NewFileRepository(tmpDir)
	now := time.Now().UTC()

	resolvedAt := now.Add(-1 * time.Minute)
	alert := Alert{
		ID:                   "alt-res-rec-1",
		Fingerprint:          ComputeFingerprint("dev-res-rec-1", "disk_space_low"),
		DeviceID:             "dev-res-rec-1",
		ReasonCode:           "disk_space_low",
		Severity:             health.SeverityWarning,
		State:                AlertResolved,
		OpenedAt:             now.Add(-10 * time.Minute),
		LastObservedAt:       now,
		ResolvedAt:           &resolvedAt,
		Summary:              "磁盘空间不足",
		FiringNotified:       true,
		NotificationRevision: 2,
	}
	_ = repo1.SaveAlert(context.Background(), alert)

	// 1. Firing 第 1 次失败，第 2 次成功
	firingAttempt1 := DeliveryAttempt{
		ID:            "dlv_f_1",
		AlertID:       "alt-res-rec-1",
		ChannelID:     "ch-res-rec",
		Event:         "alert.firing",
		DeliveryID:    "dlv_firing_999",
		AttemptNumber: 1,
		Delivered:     false,
	}
	_ = repo1.RecordDeliveryAttempt(context.Background(), firingAttempt1)

	firingAttempt2 := DeliveryAttempt{
		ID:            "dlv_f_2",
		AlertID:       "alt-res-rec-1",
		ChannelID:     "ch-res-rec",
		Event:         "alert.firing",
		DeliveryID:    "dlv_firing_999",
		AttemptNumber: 2,
		Delivered:     true, // Firing 成功
	}
	_ = repo1.RecordDeliveryAttempt(context.Background(), firingAttempt2)

	// 2. 随后 Resolved 第 1 次失败，处于待重试状态
	nextRetry := now.Add(5 * time.Millisecond)
	resolvedAttempt1 := DeliveryAttempt{
		ID:            "dlv_r_1",
		AlertID:       "alt-res-rec-1",
		ChannelID:     "ch-res-rec",
		Event:         "alert.resolved",
		DeliveryID:    "dlv_resolved_888",
		AttemptNumber: 1,
		Delivered:     false,
		NextRetryAt:   &nextRetry,
	}
	_ = repo1.RecordDeliveryAttempt(context.Background(), resolvedAttempt1)

	// 3. 重启 Server
	repo2, err := NewFileRepository(tmpDir)
	if err != nil {
		t.Fatal(err)
	}

	svc2 := NewService(ServiceConfig{
		Repo: repo2,
		BackoffSchedule: func(attemptNum int, retryAfter time.Duration) time.Duration {
			return 10 * time.Millisecond
		},
	})

	recoveredResolvedDone := make(chan struct{})
	var receivedResolvedDeliveryID string
	ch := &mockChannelWithCounter{
		id: "ch-res-rec",
		deliverFn: func(ctx context.Context, n Notification) DeliveryResult {
			if n.Alert.ID == "alt-res-rec-1" && n.Event == "alert.resolved" {
				receivedResolvedDeliveryID = n.DeliveryID
				defer close(recoveredResolvedDone)
				return DeliveryResult{StatusCode: 200}
			}
			return DeliveryResult{StatusCode: 200}
		},
	}
	svc2.RegisterChannel(ch)

	// 启动恢复
	if err := svc2.RecoverPendingRetries(context.Background()); err != nil {
		t.Fatalf("RecoverPendingRetries failed: %v", err)
	}

	select {
	case <-recoveredResolvedDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for resolved retry recovery (was it mistakenly overwritten by firing attempt 2?)")
	}

	if receivedResolvedDeliveryID != "dlv_resolved_888" {
		t.Fatalf("expected resolved delivery ID to be preserved as 'dlv_resolved_888', got %q", receivedResolvedDeliveryID)
	}

	// 等待恢复出的 resolved 投递记录落盘，避免在 defer 清理目录前竞态写盘
	if !waitForAlertingCondition(2*time.Second, func() bool {
		deliveries, _, listErr := repo2.ListDeliveryAttempts(context.Background(), DeliveryFilter{
			AlertID:   "alt-res-rec-1",
			ChannelID: "ch-res-rec",
		})
		if listErr != nil {
			return false
		}
		for _, dlv := range deliveries {
			if dlv.Event == "alert.resolved" && dlv.DeliveryID == "dlv_resolved_888" && dlv.Delivered {
				return true
			}
		}
		return false
	}) {
		t.Fatal("timed out waiting for recovered resolved delivery attempt to persist")
	}
}
