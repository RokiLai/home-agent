package sshsync

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestApplyManagedFilePreservesModeAndCreatesBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "authorized_keys")
	original := []byte("ssh-ed25519 QUFBQQ== personal\n")
	if err := os.WriteFile(path, original, 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0640); err != nil {
		t.Fatal(err)
	}
	changed, err := ApplyManagedFile(path, []Key{{DeviceID: "dev-1", PublicKey: "ssh-ed25519 QkJCQg=="}})
	if err != nil || !changed {
		t.Fatalf("apply: changed=%v err=%v", changed, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0640 {
		t.Fatalf("mode changed: %o", info.Mode().Perm())
	}
	backup, err := os.ReadFile(path + ".homeagent.bak")
	if err != nil || string(backup) != string(original) {
		t.Fatalf("backup: %q %v", backup, err)
	}
	updated, _ := os.ReadFile(path)
	if !strings.Contains(string(updated), "QkJCQg== dev-1") {
		t.Fatalf("updated key missing: %s", updated)
	}
}

func TestApplyManagedFileRejectsSymlinkWithoutSideEffect(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	link := filepath.Join(dir, "authorized_keys")
	if err := os.WriteFile(target, []byte("original\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyManagedFile(link, []Key{{DeviceID: "dev", PublicKey: "ssh-ed25519 QkJCQg=="}}); err == nil {
		t.Fatal("expected symlink rejection")
	}
	got, _ := os.ReadFile(target)
	if string(got) != "original\n" {
		t.Fatalf("symlink target changed: %q", got)
	}
}

func TestApplyManagedFileRejectsBackupSymlink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "authorized_keys")
	if err := os.WriteFile(path, []byte("ssh-ed25519 QUFBQQ== personal\n"), 0600); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("do-not-overwrite\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, path+".homeagent.bak"); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyManagedFile(path, []Key{{DeviceID: "dev", PublicKey: "ssh-ed25519 QkJCQg=="}}); err == nil {
		t.Fatal("expected backup symlink rejection")
	}
	got, _ := os.ReadFile(victim)
	if string(got) != "do-not-overwrite\n" {
		t.Fatalf("backup symlink target modified: %q", got)
	}
}

func TestApplyManagedFileRejectsLockSymlink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "authorized_keys")
	if err := os.WriteFile(path, []byte("ssh-ed25519 QUFBQQ== personal\n"), 0600); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("keep\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, path+".homeagent.lock"); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyManagedFile(path, []Key{{DeviceID: "dev", PublicKey: "ssh-ed25519 QkJCQg=="}}); err == nil {
		t.Fatal("expected lock symlink rejection")
	}
	got, _ := os.ReadFile(victim)
	if string(got) != "keep\n" {
		t.Fatalf("lock symlink target modified: %q", got)
	}
}

func TestApplyManagedFileValidationFailureHasNoSideEffect(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nonexistent", ".ssh")
	path := filepath.Join(dir, "authorized_keys")
	if _, err := ApplyManagedFile(path, []Key{{DeviceID: "bad", PublicKey: "-----BEGIN OPENSSH PRIVATE KEY-----"}}); err == nil {
		t.Fatal("expected private key rejection")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("directory should not be created on validation failure, err=%v", err)
	}
}

func TestPlanManagedFileIsReadOnlyAndRejectsSymlink(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing", ".ssh")
	path := filepath.Join(dir, "authorized_keys")
	plan, err := PlanManagedFile(path, []Key{{DeviceID: "dev-1", PublicKey: "ssh-ed25519 QkJCQg=="}})
	if err != nil {
		t.Fatalf("PlanManagedFile failed: %v", err)
	}
	if !plan.Changed || len(plan.Added) != 1 || len(plan.Removed) != 0 {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("PlanManagedFile must not create directory, err=%v", err)
	}

	linkDir := t.TempDir()
	target := filepath.Join(linkDir, "real")
	link := filepath.Join(linkDir, "link")
	_ = os.WriteFile(target, []byte("ssh-ed25519 QUFBQQ== personal\n"), 0600)
	_ = os.Symlink(target, link)
	if _, err := PlanManagedFile(link, []Key{{DeviceID: "dev-1", PublicKey: "ssh-ed25519 QkJCQg=="}}); err == nil {
		t.Fatal("expected PlanManagedFile to reject symlink")
	}
}

func TestApplyManagedFileConcurrentWritesRemainConsistent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "authorized_keys")
	if err := os.WriteFile(path, []byte("ssh-ed25519 VVNFUg== personal\n"), 0600); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			key := "ssh-ed25519 QkJCQg=="
			if idx%2 == 0 {
				key = "ssh-ed25519 Q0NDQw=="
			}
			if _, err := ApplyManagedFile(path, []Key{{DeviceID: "dev", PublicKey: key}}); err != nil {
				errCh <- err
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent ApplyManagedFile failed: %v", err)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(content)
	if !strings.Contains(text, "ssh-ed25519 VVNFUg== personal") || strings.Count(text, Begin) != 1 || strings.Count(text, End) != 1 {
		t.Fatalf("corrupted authorized_keys after concurrent writes:\n%s", text)
	}
}
