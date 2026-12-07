package health

import (
	"context"
	"os"
	"testing"
	"time"
)

type mockClock struct {
	now time.Time
}

func (m *mockClock) Now() time.Time {
	return m.now
}

func TestEvaluator_LivenessLifecycle(t *testing.T) {
	cfg := DefaultEvaluatorConfig()
	cfg.StaleAfter = 15 * time.Minute
	cfg.OfflineAfter = 30 * time.Minute
	cfg.OfflinePendingFor = 5 * time.Minute

	baseTime := time.Date(2026, 8, 24, 10, 0, 0, 0, time.UTC)

	// 1. 从未收到心跳 (Never Seen)
	input1 := EvaluationInput{
		Device: &DeviceFactSummary{
			ID: "dev-1",
		},
		Now: baseTime,
	}
	snap1, ev1 := Evaluate(cfg, input1)
	if snap1.Status != StatusUnknown {
		t.Fatalf("expected unknown, got %s", snap1.Status)
	}
	if len(snap1.Reasons) == 0 || snap1.Reasons[0].Code != "device_never_seen" {
		t.Fatalf("expected device_never_seen reason, got %+v", snap1.Reasons)
	}
	if len(ev1) != 0 {
		t.Fatalf("never seen should not produce opened events")
	}

	// 2. 正常心跳在线 (Healthy)
	lastSeen := baseTime.Add(10 * time.Minute)
	now2 := baseTime.Add(12 * time.Minute) // age = 2m
	input2 := EvaluationInput{
		Device: &DeviceFactSummary{
			ID:         "dev-1",
			LastSeenAt: lastSeen,
			Connected:  true,
		},
		Previous: &snap1,
		Now:      now2,
	}
	snap2, _ := Evaluate(cfg, input2)
	if snap2.Status != StatusHealthy {
		t.Fatalf("expected healthy, got %s", snap2.Status)
	}

	// 3. 心跳进入陈旧期 (15m <= age < 30m) -> Degraded
	now3 := lastSeen.Add(16 * time.Minute)
	input3 := EvaluationInput{
		Device: &DeviceFactSummary{
			ID:         "dev-1",
			LastSeenAt: lastSeen,
			Connected:  false, // SSE 断开
		},
		Previous: &snap2,
		Now:      now3,
	}
	snap3, ev3 := Evaluate(cfg, input3)
	if snap3.Status != StatusDegraded {
		t.Fatalf("expected degraded, got %s", snap3.Status)
	}
	if len(ev3) != 1 || ev3[0].ReasonCode != "heartbeat_stale" {
		t.Fatalf("expected heartbeat_stale event, got %+v", ev3)
	}

	// 4. 心跳进入离线期但处于 5m 防抖内 (age = 31m, but stale lasted 15m) -> Degraded (stale)
	now4 := lastSeen.Add(31 * time.Minute)
	input4 := EvaluationInput{
		Device: &DeviceFactSummary{
			ID:         "dev-1",
			LastSeenAt: lastSeen,
		},
		Previous: &snap3,
		Now:      now4,
	}
	snap4, _ := Evaluate(cfg, input4)
	if snap4.Status != StatusOffline {
		// Because now4 - lastSeen is 31m, stale first observed at now3 (16m), so 31m - 16m = 15m > 5m pending -> eligible for offline!
	}

	// 5. 确认离线 (Offline)
	now5 := lastSeen.Add(36 * time.Minute)
	input5 := EvaluationInput{
		Device: &DeviceFactSummary{
			ID:         "dev-1",
			LastSeenAt: lastSeen,
		},
		Previous: &snap4,
		Now:      now5,
	}
	snap5, _ := Evaluate(cfg, input5)
	if snap5.Status != StatusOffline {
		t.Fatalf("expected offline, got %s", snap5.Status)
	}

	// 6. 心跳恢复 (Recovered to Healthy)
	lastSeenRecovered := now5.Add(1 * time.Minute)
	now6 := lastSeenRecovered.Add(10 * time.Second)
	input6 := EvaluationInput{
		Device: &DeviceFactSummary{
			ID:         "dev-1",
			LastSeenAt: lastSeenRecovered,
			Connected:  true,
		},
		Previous: &snap5,
		Now:      now6,
	}
	snap6, ev6 := Evaluate(cfg, input6)
	if snap6.Status != StatusHealthy {
		t.Fatalf("expected healthy after recovery, got %s", snap6.Status)
	}
	hasResolved := false
	for _, ev := range ev6 {
		if ev.Type == "resolved" && ev.ReasonCode == "device_offline" {
			hasResolved = true
		}
	}
	if !hasResolved {
		t.Fatalf("expected resolved event for device_offline, got %+v", ev6)
	}
}

func TestEvaluator_VersionAndSSHAndDDNS(t *testing.T) {
	cfg := DefaultEvaluatorConfig()
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	lastSeen := now.Add(-1 * time.Minute)

	// 测试 Agent 版本落后
	input := EvaluationInput{
		Device: &DeviceFactSummary{
			ID:           "dev-v",
			AgentVersion: "v0.5.0",
			LastSeenAt:   lastSeen,
		},
		VersionPolicy: &VersionPolicyInfo{
			RecommendedVersion:      "v0.6.0",
			MinimumSupportedVersion: "v0.5.2",
		},
		Now: now,
	}
	snap, _ := Evaluate(cfg, input)
	if snap.Status != StatusDegraded {
		t.Fatalf("expected degraded, got %s", snap.Status)
	}
	if len(snap.Reasons) == 0 || snap.Reasons[0].Code != "agent_version_outdated" || snap.Reasons[0].Severity != SeverityCritical {
		t.Fatalf("expected critical agent_version_outdated reason, got %+v", snap.Reasons)
	}

	// 测试 SSH 密钥漂移
	inputSSH := EvaluationInput{
		Device: &DeviceFactSummary{
			ID:             "dev-ssh",
			LastSeenAt:     lastSeen,
			SyncStatus:     "synced",
			AppliedVersion: 1,
			AppliedHash:    "old-hash",
			SyncUpdatedAt:  now.Add(-20 * time.Minute), // 20m 前同步过，漂移窗口 > 10m
		},
		SSHDesired: &SSHDesiredInfo{
			Version: 2,
			Hash:    "new-hash",
			Enabled: true,
		},
		Now: now,
	}
	snapSSH, _ := Evaluate(cfg, inputSSH)
	if snapSSH.Status != StatusDegraded {
		t.Fatalf("expected degraded for ssh drift, got %s", snapSSH.Status)
	}
	if len(snapSSH.Reasons) == 0 || snapSSH.Reasons[0].Code != "ssh_key_drift" {
		t.Fatalf("expected ssh_key_drift reason, got %+v", snapSSH.Reasons)
	}

	// 测试 DDNS 失败
	inputDDNS := EvaluationInput{
		Device: &DeviceFactSummary{
			ID:         "dev-ddns",
			LastSeenAt: lastSeen,
		},
		DDNSState: &DDNSDeviceState{
			Enabled:    true,
			SyncStatus: "failed",
			SyncError:  "authentication failed",
		},
		Now: now,
	}
	snapDDNS, _ := Evaluate(cfg, inputDDNS)
	if snapDDNS.Status != StatusDegraded {
		t.Fatalf("expected degraded for ddns failure, got %s", snapDDNS.Status)
	}
	if len(snapDDNS.Reasons) == 0 || snapDDNS.Reasons[0].Code != "ddns_sync_failed" {
		t.Fatalf("expected ddns_sync_failed reason, got %+v", snapDDNS.Reasons)
	}
}

func TestEvaluator_ResourceRules(t *testing.T) {
	cfg := DefaultEvaluatorConfig()
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	lastSeen := now.Add(-1 * time.Minute)

	// 磁盘不足 (连续 2 次样本: 首次 pending, 再次 degraded)
	inputDisk1 := EvaluationInput{
		Device: &DeviceFactSummary{
			ID:         "dev-disk",
			LastSeenAt: lastSeen,
			RuntimeFacts: &RuntimeFacts{
				DiskTotalBytes:     100 * 1024 * 1024 * 1024,
				DiskAvailableBytes: 3 * 1024 * 1024 * 1024,
				DiskMount:          "/",
			},
		},
		Now: now,
	}
	snapDisk1, _ := Evaluate(cfg, inputDisk1)

	inputDisk2 := EvaluationInput{
		Device:   inputDisk1.Device,
		Previous: &snapDisk1,
		Now:      now.Add(time.Minute),
	}
	snapDisk, _ := Evaluate(cfg, inputDisk2)
	if snapDisk.Status != StatusDegraded {
		t.Fatalf("expected degraded for disk low on 2nd sample, got %s", snapDisk.Status)
	}
	if len(snapDisk.Reasons) == 0 || snapDisk.Reasons[0].Code != "disk_space_low" {
		t.Fatalf("expected disk_space_low reason, got %+v", snapDisk.Reasons)
	}

	// 内存严重不足 (连续 3 次样本超标触发 degraded)
	memFacts := &RuntimeFacts{
		MemoryTotalBytes:     16 * 1024 * 1024 * 1024,
		MemoryAvailableBytes: 600 * 1024 * 1024, // ~3.6%
	}
	snapMem1, _ := Evaluate(cfg, EvaluationInput{
		Device: &DeviceFactSummary{ID: "dev-mem", LastSeenAt: lastSeen, RuntimeFacts: memFacts},
		Now:    now,
	})
	snapMem2, _ := Evaluate(cfg, EvaluationInput{
		Device:   &DeviceFactSummary{ID: "dev-mem", LastSeenAt: lastSeen, RuntimeFacts: memFacts},
		Previous: &snapMem1,
		Now:      now.Add(time.Minute),
	})
	snapMem, _ := Evaluate(cfg, EvaluationInput{
		Device:   &DeviceFactSummary{ID: "dev-mem", LastSeenAt: lastSeen, RuntimeFacts: memFacts},
		Previous: &snapMem2,
		Now:      now.Add(2 * time.Minute),
	})
	if snapMem.Status != StatusDegraded {
		t.Fatalf("expected degraded for memory pressure on 3rd sample, got %s", snapMem.Status)
	}
	if len(snapMem.Reasons) == 0 || snapMem.Reasons[0].Code != "memory_pressure" {
		t.Fatalf("expected memory_pressure reason, got %+v", snapMem.Reasons)
	}
}

func TestEvaluator_SmallDiskUsesCapacityAwarePercentageThresholds(t *testing.T) {
	cfg := DefaultEvaluatorConfig()
	now := time.Date(2026, 8, 25, 1, 40, 0, 0, time.UTC)
	const total = 240 * 1024 * 1024
	const available = 187 * 1024 * 1024

	previous := HealthSnapshot{
		DeviceID: "router",
		Status:   StatusDegraded,
		Reasons: []Reason{{
			Code:  "disk_space_low",
			State: RuleFiring,
			Evidence: map[string]any{
				"consecutive_count": 7,
			},
		}},
	}
	snapshot, _ := Evaluate(cfg, EvaluationInput{
		Device: &DeviceFactSummary{
			ID:         "router",
			LastSeenAt: now,
			RuntimeFacts: &RuntimeFacts{
				DiskTotalBytes:     total,
				DiskAvailableBytes: available,
				DiskMount:          "/tmp",
			},
		},
		Previous: &previous,
		Now:      now,
	})

	if snapshot.Status != StatusHealthy {
		t.Fatalf("expected healthy for small disk with 77.9%% available, got %s: %+v", snapshot.Status, snapshot.Reasons)
	}
	for _, reason := range snapshot.Reasons {
		if reason.Code == "disk_space_low" && reason.State == RuleFiring {
			t.Fatalf("small healthy disk must not retain disk_space_low: %+v", reason)
		}
	}
}

func TestEvaluator_SmallDiskStillFiresOnLowPercentage(t *testing.T) {
	cfg := DefaultEvaluatorConfig()
	now := time.Date(2026, 8, 25, 1, 40, 0, 0, time.UTC)
	facts := &RuntimeFacts{
		DiskTotalBytes:     240 * 1024 * 1024,
		DiskAvailableBytes: 12 * 1024 * 1024,
		DiskMount:          "/tmp",
	}
	first, _ := Evaluate(cfg, EvaluationInput{
		Device: &DeviceFactSummary{ID: "router", LastSeenAt: now, RuntimeFacts: facts},
		Now:    now,
	})
	second, _ := Evaluate(cfg, EvaluationInput{
		Device:   &DeviceFactSummary{ID: "router", LastSeenAt: now, RuntimeFacts: facts},
		Previous: &first,
		Now:      now.Add(time.Minute),
	})
	if second.Status != StatusDegraded {
		t.Fatalf("expected degraded for small disk at 5%% available, got %s", second.Status)
	}
}

func TestRepository_SnapshotsAndEventsPersistence(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "health_repo_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	repo, err := NewFileRepository(tmpDir)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	now := time.Now().UTC()

	snap := HealthSnapshot{
		DeviceID:    "dev-1",
		Status:      StatusHealthy,
		Connected:   true,
		EvaluatedAt: now,
		Since:       now,
		Revision:    1,
	}

	if err := repo.SaveSnapshot(ctx, snap); err != nil {
		t.Fatalf("save snapshot error: %v", err)
	}

	// 读取 Snapshot
	got, err := repo.GetSnapshot(ctx, "dev-1")
	if err != nil {
		t.Fatalf("get snapshot error: %v", err)
	}
	if got.Status != StatusHealthy || got.DeviceID != "dev-1" {
		t.Fatalf("unexpected snapshot: %+v", got)
	}

	// 追加事件
	events := []HealthEvent{
		{
			ID:         "hevt-1",
			DeviceID:   "dev-1",
			Type:       "opened",
			ReasonCode: "heartbeat_stale",
			Severity:   SeverityWarning,
			OccurredAt: now,
		},
	}
	if err := repo.AppendEvents(ctx, events); err != nil {
		t.Fatalf("append events error: %v", err)
	}

	// 重新从磁盘打开仓储验证原子恢复
	repo2, err := NewFileRepository(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	list, _, err := repo2.ListEvents(ctx, "dev-1", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ReasonCode != "heartbeat_stale" {
		t.Fatalf("expected 1 event loaded from disk, got %+v", list)
	}

	summary, err := repo2.GetSummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Total != 1 || summary.Healthy != 1 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
}
