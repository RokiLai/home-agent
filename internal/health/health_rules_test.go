package health

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestEvaluator_InvalidSemVer_UnknownNotDegraded(t *testing.T) {
	cfg := DefaultEvaluatorConfig()
	now := time.Now().UTC()
	input := EvaluationInput{
		Device: &DeviceFactSummary{
			ID:           "dev-invalid-v",
			AgentVersion: "not-a-valid-semver-string",
			LastSeenAt:   now,
		},
		VersionPolicy: &VersionPolicyInfo{
			RecommendedVersion: "v0.6.0",
		},
		Now: now,
	}
	snap, _ := Evaluate(cfg, input)
	// 非法 SemVer 产生 RuleUnknown，不应直接使设备 Degraded
	if snap.Status == StatusDegraded {
		t.Fatalf("invalid semver should not cause degraded status, got: %s", snap.Status)
	}
	hasInvalidReason := false
	for _, r := range snap.Reasons {
		if r.Code == "agent_version_invalid" && r.State == RuleUnknown {
			hasInvalidReason = true
		}
	}
	if !hasInvalidReason {
		t.Fatalf("expected agent_version_invalid reason with RuleUnknown, got %+v", snap.Reasons)
	}
}

func TestEvaluator_DDNSNoValidAddress(t *testing.T) {
	cfg := DefaultEvaluatorConfig()
	now := time.Now().UTC()
	input := EvaluationInput{
		Device: &DeviceFactSummary{
			ID:         "dev-ddns-no-ip",
			LastSeenAt: now,
		},
		DDNSState: &DDNSDeviceState{
			Enabled:       true,
			DesiredIPv6:   "",
			InGracePeriod: false,
		},
		Now: now,
	}
	snap, _ := Evaluate(cfg, input)
	if snap.Status != StatusDegraded {
		t.Fatalf("expected degraded for ddns_no_valid_address, got %s", snap.Status)
	}
	hasReason := false
	for _, r := range snap.Reasons {
		if r.Code == "ddns_no_valid_address" && r.State == RuleFiring {
			hasReason = true
		}
	}
	if !hasReason {
		t.Fatalf("expected ddns_no_valid_address reason firing, got %+v", snap.Reasons)
	}
}

func TestEvaluator_UpgradeNotConverged(t *testing.T) {
	cfg := DefaultEvaluatorConfig()
	cfg.UpgradeConvergenceTimeout = 10 * time.Minute
	now := time.Now().UTC()
	finished := now.Add(-15 * time.Minute)
	input := EvaluationInput{
		Device: &DeviceFactSummary{
			ID:           "dev-upg",
			AgentVersion: "v0.5.0", // 升级成功但版本仍未变
			LastSeenAt:   now,
		},
		UpgradeCmd: &CommandSummary{
			CommandID:  "cmd-upg-1",
			Kind:       "upgrade",
			Status:     "succeeded",
			FinishedAt: &finished, // 15m 前升级完成，超过 10m 超时
		},
		VersionPolicy: &VersionPolicyInfo{
			RecommendedVersion: "v0.6.0",
		},
		Now: now,
	}
	snap, _ := Evaluate(cfg, input)
	if snap.Status != StatusDegraded {
		t.Fatalf("expected degraded for upgrade_not_converged, got %s", snap.Status)
	}
	hasReason := false
	for _, r := range snap.Reasons {
		if r.Code == "upgrade_not_converged" && r.State == RuleFiring {
			hasReason = true
		}
	}
	if !hasReason {
		t.Fatalf("expected upgrade_not_converged reason, got %+v", snap.Reasons)
	}
}

func TestEvaluator_ResourceHysteresis(t *testing.T) {
	cfg := DefaultEvaluatorConfig()
	now := time.Now().UTC()

	// 1. 首次样本：磁盘跌破 4% (4 GiB / 100 GiB) -> 首次超标 (consecutive=1)，保持 pending，不立即 firing
	input1 := EvaluationInput{
		Device: &DeviceFactSummary{
			ID:         "dev-hys",
			LastSeenAt: now,
			RuntimeFacts: &RuntimeFacts{
				DiskTotalBytes:     100 * 1024 * 1024 * 1024,
				DiskAvailableBytes: 4 * 1024 * 1024 * 1024, // 4%
			},
		},
		Now: now,
	}
	snap1, ev1 := Evaluate(cfg, input1)
	if snap1.Status == StatusDegraded || len(ev1) > 0 {
		t.Fatalf("first low disk sample should not fire immediately, got status %s, events %+v", snap1.Status, ev1)
	}

	// 2. 第二次连续样本：磁盘仍为 4% -> 连续 2 次超标 (consecutive=2)，触发 firing
	input2 := EvaluationInput{
		Device: &DeviceFactSummary{
			ID:         "dev-hys",
			LastSeenAt: now,
			RuntimeFacts: &RuntimeFacts{
				DiskTotalBytes:     100 * 1024 * 1024 * 1024,
				DiskAvailableBytes: 4 * 1024 * 1024 * 1024, // 4%
			},
		},
		Previous: &snap1,
		Now:      now.Add(1 * time.Minute),
	}
	snap2, ev2 := Evaluate(cfg, input2)
	if snap2.Status != StatusDegraded || len(ev2) == 0 {
		t.Fatalf("expected degraded on 2nd consecutive sample, got status %s, events %+v", snap2.Status, ev2)
	}

	// 3. 第三次样本：磁盘回升至 12% (8 GiB / 100 GiB) -> 处于迟滞带，保持 firing
	input3 := EvaluationInput{
		Device: &DeviceFactSummary{
			ID:         "dev-hys",
			LastSeenAt: now,
			RuntimeFacts: &RuntimeFacts{
				DiskTotalBytes:     100 * 1024 * 1024 * 1024,
				DiskAvailableBytes: 8 * 1024 * 1024 * 1024, // 8 GiB
			},
		},
		Previous: &snap2,
		Now:      now.Add(2 * time.Minute),
	}
	snap3, _ := Evaluate(cfg, input3)
	if snap3.Status != StatusDegraded {
		t.Fatalf("expected still degraded in hysteresis band (12%%), got %s", snap3.Status)
	}

	// 4. 第四次样本：磁盘回升至 18% (18 GiB / 100 GiB) -> 超过恢复阈值 (>=15% 且 >=7GB)，恢复 healthy
	input4 := EvaluationInput{
		Device: &DeviceFactSummary{
			ID:         "dev-hys",
			LastSeenAt: now,
			RuntimeFacts: &RuntimeFacts{
				DiskTotalBytes:     100 * 1024 * 1024 * 1024,
				DiskAvailableBytes: 18 * 1024 * 1024 * 1024, // 18%
			},
		},
		Previous: &snap3,
		Now:      now.Add(3 * time.Minute),
	}
	snap4, _ := Evaluate(cfg, input4)
	if snap4.Status != StatusHealthy {
		t.Fatalf("expected healthy when disk recovers to 18%%, got %s", snap4.Status)
	}
}

func TestEvaluator_MemoryThreeConsecutiveSamples(t *testing.T) {
	cfg := DefaultEvaluatorConfig()
	now := time.Now().UTC()

	// 内存严重不足: 4% 可用，需连续 3 次样本才触发 firing
	memFacts := &RuntimeFacts{
		MemoryTotalBytes:     16 * 1024 * 1024 * 1024,
		MemoryAvailableBytes: 600 * 1024 * 1024, // ~3.6%
	}

	// 样本 1
	snap1, ev1 := Evaluate(cfg, EvaluationInput{
		Device: &DeviceFactSummary{ID: "dev-mem-3", LastSeenAt: now, RuntimeFacts: memFacts},
		Now:    now,
	})
	if snap1.Status == StatusDegraded || len(ev1) > 0 {
		t.Fatalf("1st sample should not fire, got %s", snap1.Status)
	}

	// 样本 2
	snap2, ev2 := Evaluate(cfg, EvaluationInput{
		Device:   &DeviceFactSummary{ID: "dev-mem-3", LastSeenAt: now, RuntimeFacts: memFacts},
		Previous: &snap1,
		Now:      now.Add(1 * time.Minute),
	})
	if snap2.Status == StatusDegraded || len(ev2) > 0 {
		t.Fatalf("2nd sample should not fire, got %s", snap2.Status)
	}

	// 样本 3 (连续第 3 次) -> 触发 firing
	snap3, ev3 := Evaluate(cfg, EvaluationInput{
		Device:   &DeviceFactSummary{ID: "dev-mem-3", LastSeenAt: now, RuntimeFacts: memFacts},
		Previous: &snap2,
		Now:      now.Add(2 * time.Minute),
	})
	if snap3.Status != StatusDegraded || len(ev3) == 0 {
		t.Fatalf("3rd consecutive sample must fire, got status %s, events %+v", snap3.Status, ev3)
	}

	// 样本 4: 内存回升至 15% (低于 20% 恢复阈值) -> 保持 firing
	memRecovering1 := &RuntimeFacts{
		MemoryTotalBytes:     16 * 1024 * 1024 * 1024,
		MemoryAvailableBytes: 16 * 1024 * 1024 * 1024 * 15 / 100,
	}
	snap4, _ := Evaluate(cfg, EvaluationInput{
		Device:   &DeviceFactSummary{ID: "dev-mem-3", LastSeenAt: now, RuntimeFacts: memRecovering1},
		Previous: &snap3,
		Now:      now.Add(3 * time.Minute),
	})
	if snap4.Status != StatusDegraded {
		t.Fatalf("memory at 15%% should remain in hysteresis band (firing), got %s", snap4.Status)
	}

	// 样本 5: 内存回升至 22% (>= 20% 恢复阈值) -> 恢复 healthy
	memRecovering2 := &RuntimeFacts{
		MemoryTotalBytes:     16 * 1024 * 1024 * 1024,
		MemoryAvailableBytes: 16 * 1024 * 1024 * 1024 * 22 / 100,
	}
	snap5, ev5 := Evaluate(cfg, EvaluationInput{
		Device:   &DeviceFactSummary{ID: "dev-mem-3", LastSeenAt: now, RuntimeFacts: memRecovering2},
		Previous: &snap4,
		Now:      now.Add(4 * time.Minute),
	})
	if snap5.Status != StatusHealthy || len(ev5) == 0 || ev5[0].Type != "resolved" {
		t.Fatalf("memory at 22%% should recover to healthy, got status %s, events %+v", snap5.Status, ev5)
	}
}

func TestRepository_CorruptedFile_SafeFailure(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "health_corrupt_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	// 写入损坏的 JSON 数据
	corruptedPath := tmpDir + "/health_snapshots.json"
	_ = os.WriteFile(corruptedPath, []byte("{invalid-json-content"), 0600)

	// 验证 NewFileRepository 遇到损坏文件显式报错，杜绝静默覆盖原文件
	_, err = NewFileRepository(tmpDir)
	if err == nil {
		t.Fatal("expected NewFileRepository to fail on corrupted snapshot file, but succeeded")
	}

	// 验证 SchemaVersion != 1 时安全失败
	_ = os.WriteFile(corruptedPath, []byte(`{"schema_version":999,"snapshots":[]}`), 0600)
	_, err = NewFileRepository(tmpDir)
	if err == nil {
		t.Fatal("expected NewFileRepository to fail on unknown schema version 999, but succeeded")
	}
}

func TestEvaluator_SSHKeyDriftZeroDesiredVersionUsesHashOnly(t *testing.T) {
	cfg := DefaultEvaluatorConfig()
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	lastSeen := now.Add(-1 * time.Minute)

	// Hash matches while AppliedVersion incremented across pushes -> Healthy
	snapHealthy, _ := Evaluate(cfg, EvaluationInput{
		Device: &DeviceFactSummary{
			ID:             "dev-ssh-hash-match",
			LastSeenAt:     lastSeen,
			SyncStatus:     "synced",
			AppliedVersion: 5,
			AppliedHash:    "h1",
			SyncUpdatedAt:  now.Add(-20 * time.Minute),
		},
		SSHDesired: &SSHDesiredInfo{
			Version: 0,
			Hash:    "h1",
			Enabled: true,
		},
		Now: now,
	})
	if snapHealthy.Status != StatusHealthy {
		t.Fatalf("expected healthy when hash matches with desired version 0, got %s (reasons=%+v)", snapHealthy.Status, snapHealthy.Reasons)
	}
	for _, r := range snapHealthy.Reasons {
		if r.Code == "ssh_key_drift" {
			t.Fatalf("unexpected ssh_key_drift reason: %+v", r)
		}
	}

	// Hash differs after drift window -> Degraded with ssh_key_drift
	snapDrift, _ := Evaluate(cfg, EvaluationInput{
		Device: &DeviceFactSummary{
			ID:             "dev-ssh-hash-drift",
			LastSeenAt:     lastSeen,
			SyncStatus:     "synced",
			AppliedVersion: 5,
			AppliedHash:    "old-h",
			SyncUpdatedAt:  now.Add(-20 * time.Minute),
		},
		SSHDesired: &SSHDesiredInfo{
			Version: 0,
			Hash:    "h1",
			Enabled: true,
		},
		Now: now,
	})
	if snapDrift.Status != StatusDegraded {
		t.Fatalf("expected degraded when hash mismatches, got %s", snapDrift.Status)
	}
	if len(snapDrift.Reasons) == 0 || snapDrift.Reasons[0].Code != "ssh_key_drift" {
		t.Fatalf("expected ssh_key_drift reason, got %+v", snapDrift.Reasons)
	}
}

func TestService_EvaluateDeviceUsesDeviceSSHDesiredPort(t *testing.T) {
	repo, err := NewFileRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	devID := "dev-acl-1"
	sshPort := &mockPerDeviceSSHPort{
		globalHash:    "global-hash-all-devices",
		perDeviceHash: map[string]string{devID: "acl-hash-dev-1"},
	}
	svc := NewService(ServiceConfig{
		Config: DefaultEvaluatorConfig(),
		Repo:   repo,
		FactsPort: &mockFactsPort100{
			ids: []string{devID},
			devices: map[string]*DeviceFactSummary{
				devID: {
					ID:             devID,
					Hostname:       "acl-node",
					AgentVersion:   "v0.6.0",
					LastSeenAt:     now.Add(-1 * time.Minute),
					Connected:      true,
					SyncStatus:     "synced",
					AppliedVersion: 9,
					AppliedHash:    "acl-hash-dev-1",
					SyncUpdatedAt:  now.Add(-30 * time.Minute),
				},
			},
		},
		SSHPort:     sshPort,
		DDNSPort:    &mockDDNSPort{},
		CmdPort:     &mockCmdPort{},
		VersionPort: &mockVersionPort{},
		Clock:       ClockFunc(func() time.Time { return now }),
	})

	snap, err := svc.EvaluateDevice(context.Background(), devID)
	if err != nil {
		t.Fatalf("EvaluateDevice failed: %v", err)
	}
	if len(sshPort.calledWith) != 1 || sshPort.calledWith[0] != devID {
		t.Fatalf("expected GetDeviceDesiredKeySet called with %q, got %v", devID, sshPort.calledWith)
	}
	if snap.Status != StatusHealthy {
		t.Fatalf("expected healthy via DeviceSSHDesiredPort, got %s (reasons=%+v)", snap.Status, snap.Reasons)
	}
}

func TestEvaluator_SSHSyncErrorStatusFiresEvenIfHashMatches(t *testing.T) {
	cfg := DefaultEvaluatorConfig()
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	snap, _ := Evaluate(cfg, EvaluationInput{
		Device: &DeviceFactSummary{
			ID:          "dev-sync-error",
			LastSeenAt:  now.Add(-time.Minute),
			SyncStatus:  "error",
			AppliedHash: "h1",
			SyncError:   "permission denied",
		},
		SSHDesired: &SSHDesiredInfo{
			Version: 1,
			Hash:    "h1",
			Enabled: true,
		},
		Now: now,
	})
	if snap.Status != StatusDegraded {
		t.Fatalf("expected degraded on SyncStatus=error, got %s (reasons=%+v)", snap.Status, snap.Reasons)
	}
	hasReason := false
	for _, r := range snap.Reasons {
		if r.Code == "ssh_sync_failed" && r.State == RuleFiring {
			hasReason = true
		}
	}
	if !hasReason {
		t.Fatalf("expected ssh_sync_failed reason firing, got %+v", snap.Reasons)
	}
}

func TestEvaluator_UpgradeConvergenceTargetAndSemVer(t *testing.T) {
	cfg := DefaultEvaluatorConfig()
	cfg.UpgradeConvergenceTimeout = 10 * time.Minute
	now := time.Now().UTC()
	finished := now.Add(-15 * time.Minute)

	// 1. OpenWrt C Agent (v0.6.36) > Go fallback policy (v0.6.35) -> must NOT fire upgrade_not_converged
	snapAhead, _ := Evaluate(cfg, EvaluationInput{
		Device: &DeviceFactSummary{
			ID:           "dev-openwrt-ahead",
			AgentVersion: "v0.6.36",
			LastSeenAt:   now,
		},
		UpgradeCmd: &CommandSummary{
			CommandID:  "cmd-upg-ahead",
			Kind:       "upgrade",
			Status:     "succeeded",
			FinishedAt: &finished,
		},
		VersionPolicy: &VersionPolicyInfo{RecommendedVersion: "v0.6.35"},
		Now:           now,
	})
	if snapAhead.Status != StatusHealthy {
		t.Fatalf("expected healthy when device version exceeds fallback policy, got %s (reasons=%+v)", snapAhead.Status, snapAhead.Reasons)
	}

	// 2. Command TargetVersion takes precedence over policy: converged to TargetVersion (v0.6.36) is healthy
	snapTargetMet, _ := Evaluate(cfg, EvaluationInput{
		Device: &DeviceFactSummary{
			ID:           "dev-openwrt-met",
			AgentVersion: "v0.6.36",
			LastSeenAt:   now,
		},
		UpgradeCmd: &CommandSummary{
			CommandID:     "cmd-upg-met",
			Kind:          "upgrade",
			Status:        "succeeded",
			TargetVersion: "v0.6.36",
			FinishedAt:    &finished,
		},
		VersionPolicy: &VersionPolicyInfo{RecommendedVersion: "v0.6.35"},
		Now:           now,
	})
	if snapTargetMet.Status != StatusHealthy {
		t.Fatalf("expected healthy when reported version matches command target_version, got %s (reasons=%+v)", snapTargetMet.Status, snapTargetMet.Reasons)
	}

	// 3. Reported version still below command TargetVersion (v0.6.35 < v0.6.36) after timeout -> fires with target_version
	snapBehind, _ := Evaluate(cfg, EvaluationInput{
		Device: &DeviceFactSummary{
			ID:           "dev-openwrt-behind",
			AgentVersion: "v0.6.35",
			LastSeenAt:   now,
		},
		UpgradeCmd: &CommandSummary{
			CommandID:     "cmd-upg-behind",
			Kind:          "upgrade",
			Status:        "succeeded",
			TargetVersion: "v0.6.36",
			FinishedAt:    &finished,
		},
		VersionPolicy: &VersionPolicyInfo{RecommendedVersion: "v0.6.35"},
		Now:           now,
	})
	if snapBehind.Status != StatusDegraded || len(snapBehind.Reasons) == 0 || snapBehind.Reasons[0].Code != "upgrade_not_converged" {
		t.Fatalf("expected upgrade_not_converged when below TargetVersion, got %s (reasons=%+v)", snapBehind.Status, snapBehind.Reasons)
	}
	if got := snapBehind.Reasons[0].Evidence["target_version"]; got != "v0.6.36" {
		t.Fatalf("expected evidence target_version=v0.6.36, got %v", got)
	}
}
