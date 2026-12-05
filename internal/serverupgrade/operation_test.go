package serverupgrade

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestOperationManagerPersistsAndConvergesAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server-upgrade.json")
	manager, err := NewOperationManager(path, "v0.6.14")
	if err != nil {
		t.Fatal(err)
	}
	op, reused, err := manager.Start("owner-1", "v0.6.15")
	if err != nil || reused || op.Status != OperationPrepared {
		t.Fatalf("unexpected start: %+v reused=%v err=%v", op, reused, err)
	}
	if err := manager.Run(context.Background(), op.ID, func(context.Context, string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	runs := 0
	if err := manager.Run(context.Background(), op.ID, func(context.Context, string) error { runs++; return nil }); err == nil {
		t.Fatal("replayed operation must not run replacement again")
	}
	if runs != 0 {
		t.Fatalf("replayed runner executed %d times", runs)
	}
	if got, _ := manager.Get(op.ID); got.Status != OperationRestarting {
		t.Fatalf("status = %s, want restarting", got.Status)
	}
	restarted, err := NewOperationManager(path, "v0.6.15")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := restarted.Get(op.ID); got.Status != OperationSucceeded {
		t.Fatalf("restarted status = %s, want succeeded", got.Status)
	}
}

func TestOperationManagerRejectsConflictingTargetAndRecordsFailure(t *testing.T) {
	manager, err := NewOperationManager(filepath.Join(t.TempDir(), "server-upgrade.json"), "v0.6.14")
	if err != nil {
		t.Fatal(err)
	}
	op, _, _ := manager.Start("owner-1", "v0.6.15")
	if same, reused, err := manager.Start("owner-1", "v0.6.15"); err != nil || !reused || same.ID != op.ID {
		t.Fatalf("same target must reuse operation: %+v %v %v", same, reused, err)
	}
	if _, _, err := manager.Start("owner-1", "v0.6.16"); !errors.Is(err, ErrOperationInProgress) {
		t.Fatalf("different target error = %v", err)
	}
	if err := manager.Run(context.Background(), op.ID, func(context.Context, string) error { return errors.New("checksum mismatch") }); err == nil {
		t.Fatal("runner failure must be returned")
	}
	if got, _ := manager.Get(op.ID); got.Status != OperationFailed || got.ErrorCode != "upgrade_failed" {
		t.Fatalf("failure not persisted: %+v", got)
	}
}

func TestOperationManagerConvergesToRolledBackOnPreviousVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server-upgrade.json")
	manager, err := NewOperationManager(path, "v0.6.14")
	if err != nil {
		t.Fatal(err)
	}
	op, _, err := manager.Start("owner-1", "v0.6.15")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Run(context.Background(), op.ID, func(context.Context, string) error { return nil }); err != nil {
		t.Fatal(err)
	}

	// 模拟升级失败被 supervisor 还原回旧版本拉起
	restarted, err := NewOperationManager(path, "v0.6.14")
	if err != nil {
		t.Fatal(err)
	}
	got, err := restarted.Get(op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != OperationRolledBack || got.ErrorCode != "rollback_detected" {
		t.Fatalf("restarted status = %s, code = %s, want rolled_back", got.Status, got.ErrorCode)
	}

	// 模拟重启为未预期的第三方版本
	pathUnexpected := filepath.Join(t.TempDir(), "server-upgrade-unexpected.json")
	manager2, _ := NewOperationManager(pathUnexpected, "v0.6.14")
	op2, _, _ := manager2.Start("owner-1", "v0.6.15")
	_ = manager2.Run(context.Background(), op2.ID, func(context.Context, string) error { return nil })
	restarted2, _ := NewOperationManager(pathUnexpected, "v0.6.99")
	got2, _ := restarted2.Get(op2.ID)
	if got2.Status != OperationFailed || got2.ErrorCode != "version_mismatch" {
		t.Fatalf("unexpected version status = %s, code = %s, want failed", got2.Status, got2.ErrorCode)
	}
}


func TestOperationManagerRunSigningFailurePersistsFailedStatus(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server-upgrade.json")
	manager, err := NewOperationManager(path, "v0.6.14")
	if err != nil {
		t.Fatal(err)
	}
	op, _, err := manager.Start("owner-signing", "v0.6.15")
	if err != nil {
		t.Fatal(err)
	}
	// 模拟升级 runner 发生签名错误
	signingErr := errors.New("candidate fails continuity requirement of current binary")
	if err := manager.Run(context.Background(), op.ID, func(context.Context, string) error {
		return signingErr
	}); err == nil {
		t.Fatal("expected runner error to be returned")
	}

	got, err := manager.Get(op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != OperationFailed {
		t.Fatalf("expected status failed, got: %s", got.Status)
	}
	if got.ErrorCode != "upgrade_failed" {
		t.Fatalf("expected error code upgrade_failed, got: %s", got.ErrorCode)
	}
	if got.ErrorMessage != signingErr.Error() {
		t.Fatalf("expected error message %q, got: %q", signingErr.Error(), got.ErrorMessage)
	}

	// 重新从磁盘加载，确保持久化有效
	reloaded, err := NewOperationManager(path, "v0.6.14")
	if err != nil {
		t.Fatal(err)
	}
	gotReloaded, err := reloaded.Get(op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotReloaded.Status != OperationFailed || gotReloaded.ErrorCode != "upgrade_failed" {
		t.Fatalf("reloaded operation state mismatch: %+v", gotReloaded)
	}
}

func TestLoadOperationManagerDefersConvergenceUntilFinalizeStartup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server-upgrade.json")
	manager, err := LoadOperationManager(path, "v0.6.14")
	if err != nil {
		t.Fatal(err)
	}
	op, _, err := manager.Start("owner-1", "v0.6.15")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Run(context.Background(), op.ID, func(context.Context, string) error { return nil }); err != nil {
		t.Fatal(err)
	}

	// Simulate restarted target binary before port bind succeeds.
	loaded, err := LoadOperationManager(path, "v0.6.15")
	if err != nil {
		t.Fatal(err)
	}
	beforeBind, err := loaded.Get(op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if beforeBind.Status != OperationVerifying {
		t.Fatalf("before FinalizeStartup status = %s, want verifying", beforeBind.Status)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"status": "verifying"`) {
		t.Fatalf("expected verifying persisted on disk before FinalizeStartup, got: %s", string(raw))
	}

	if err := loaded.FinalizeStartup(); err != nil {
		t.Fatal(err)
	}
	afterBind, err := loaded.Get(op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterBind.Status != OperationSucceeded || afterBind.ErrorCode != "" {
		t.Fatalf("after FinalizeStartup = %+v, want succeeded", afterBind)
	}
}

func TestOperationManagerConvergesInterruptedPreparedAndReplacing(t *testing.T) {
	// 1. Interrupted in OperationPrepared -> failed, new Start unblocked.
	pathPrepared := filepath.Join(t.TempDir(), "prepared.json")
	m1, err := LoadOperationManager(pathPrepared, "v0.6.14")
	if err != nil {
		t.Fatal(err)
	}
	op1, _, err := m1.Start("owner-1", "v0.6.15")
	if err != nil {
		t.Fatal(err)
	}
	m1Restarted, err := NewOperationManager(pathPrepared, "v0.6.14")
	if err != nil {
		t.Fatal(err)
	}
	got1, _ := m1Restarted.Get(op1.ID)
	if got1.Status != OperationFailed || got1.ErrorCode != "interrupted_before_restart" {
		t.Fatalf("interrupted prepared = %+v, want failed/interrupted_before_restart", got1)
	}
	if _, _, err := m1Restarted.Start("owner-1", "v0.6.16"); err != nil {
		t.Fatalf("new Start after interrupted prepared failed: %v", err)
	}

	// 2. Interrupted in OperationReplacing on previous version -> failed.
	pathReplacing := filepath.Join(t.TempDir(), "replacing.json")
	m2, err := LoadOperationManager(pathReplacing, "v0.6.14")
	if err != nil {
		t.Fatal(err)
	}
	op2, _, err := m2.Start("owner-1", "v0.6.15")
	if err != nil {
		t.Fatal(err)
	}
	if err := m2.transitionFrom(op2.ID, OperationPrepared, OperationReplacing, "", ""); err != nil {
		t.Fatal(err)
	}
	m2Prev, err := NewOperationManager(pathReplacing, "v0.6.14")
	if err != nil {
		t.Fatal(err)
	}
	got2, _ := m2Prev.Get(op2.ID)
	if got2.Status != OperationFailed || got2.ErrorCode != "interrupted_during_replace" {
		t.Fatalf("interrupted replacing on previous version = %+v, want failed/interrupted_during_replace", got2)
	}

	// 3. Interrupted in OperationReplacing when target version actually came up -> succeeded.
	pathReplacingTarget := filepath.Join(t.TempDir(), "replacing-target.json")
	m3, err := LoadOperationManager(pathReplacingTarget, "v0.6.14")
	if err != nil {
		t.Fatal(err)
	}
	op3, _, err := m3.Start("owner-1", "v0.6.15")
	if err != nil {
		t.Fatal(err)
	}
	if err := m3.transitionFrom(op3.ID, OperationPrepared, OperationReplacing, "", ""); err != nil {
		t.Fatal(err)
	}
	m2Target, err := NewOperationManager(pathReplacingTarget, "v0.6.15")
	if err != nil {
		t.Fatal(err)
	}
	got3, _ := m2Target.Get(op3.ID)
	if got3.Status != OperationSucceeded {
		t.Fatalf("interrupted replacing on target version = %+v, want succeeded", got3)
	}
}

func TestOperationManagerRunHandlesAlreadyAtTargetVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "already-at-target.json")
	manager, err := NewOperationManager(path, "v0.6.15")
	if err != nil {
		t.Fatal(err)
	}
	op, _, err := manager.Start("owner-1", "v0.6.15")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Run(context.Background(), op.ID, func(context.Context, string) error {
		return ErrAlreadyAtTargetVersion
	}); err != nil {
		t.Fatalf("Run with ErrAlreadyAtTargetVersion = %v, want nil", err)
	}
	got, _ := manager.Get(op.ID)
	if got.Status != OperationSucceeded || got.ErrorCode != "" {
		t.Fatalf("operation status = %+v, want succeeded", got)
	}
	if _, _, err := manager.Start("owner-1", "v0.6.16"); err != nil {
		t.Fatalf("subsequent Start must not be locked: %v", err)
	}
}

func TestServerRunnerAtomicRollbackAndFlagDataDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell runner test")
	}
	runnerScript, err := filepath.Abs(filepath.Join("..", "..", "scripts", "homeagent-server-runner.sh"))
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	dataDir := filepath.Join(dir, "Application Support", "HomeAgent")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	binPath := filepath.Join(dir, "homeagent-server")
	bakPath := binPath + ".bak"

	brokenScript := "#!/bin/sh\nexit 1\n"
	backupScript := "#!/bin/sh\necho backup-restored\nexit 0\n"
	if err := os.WriteFile(binPath, []byte(brokenScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bakPath, []byte(backupScript), 0o755); err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(binPath)
	if err != nil {
		t.Fatal(err)
	}

	journalPath := filepath.Join(dataDir, "server-upgrades.json")
	if err := os.WriteFile(journalPath, []byte(`{"op1":{"operation_id":"op1","status":"verifying"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("/bin/sh", runnerScript, "--data-dir", dataDir)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOMEAGENT_SERVER_BIN=" + binPath,
	}
	if err := cmd.Run(); err == nil {
		t.Fatal("expected non-zero exit when wrapped binary fails")
	}

	afterInfo, err := os.Stat(binPath)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(beforeInfo, afterInfo) {
		t.Fatal("rollback replaced binary in place instead of atomic rename to new inode")
	}
	restoredBytes, err := os.ReadFile(binPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(restoredBytes) != backupScript {
		t.Fatalf("restored binary = %q, want %q", string(restoredBytes), backupScript)
	}

	// Journal in succeeded state must NOT trigger rollback.
	if err := os.WriteFile(binPath, []byte(brokenScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journalPath, []byte(`{"op1":{"operation_id":"op1","status":"succeeded"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd2 := exec.Command("/bin/sh", runnerScript, "--data-dir="+dataDir)
	cmd2.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOMEAGENT_SERVER_BIN=" + binPath,
	}
	_ = cmd2.Run()
	untouchedBytes, err := os.ReadFile(binPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(untouchedBytes) != brokenScript {
		t.Fatalf("succeeded journal must not roll back binary, got %q", string(untouchedBytes))
	}
}
