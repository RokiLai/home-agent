package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"homeagent/internal/backup"
)

func TestCLIBackupAndRestoreDryRunFlow(t *testing.T) {
	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "devices.json"), []byte(`{"devices":[],"grants":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "acl.yaml"), []byte("default_policy: allow\n"), 0600); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(t.TempDir(), "srv-backup.tar.gz")

	var stdout, stderr bytes.Buffer
	code := runCLI([]string{"backup", "--data-dir", srcDir, "--output", archivePath}, &stdout, &stderr, defaultCLIHandlers())
	if code != 0 {
		t.Fatalf("backup exit=%d stderr=%s", code, stderr.String())
	}
	var createRes backup.CreateResult
	if err := json.Unmarshal(stdout.Bytes(), &createRes); err != nil {
		t.Fatalf("decode backup output: %v", err)
	}
	if createRes.FileCount != 2 {
		t.Fatalf("expected 2 files backed up, got %+v", createRes)
	}

	dstDir := filepath.Join(t.TempDir(), "target")
	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"restore", "--dry-run", "--data-dir", dstDir, "--input", archivePath}, &stdout, &stderr, defaultCLIHandlers())
	if code != 0 {
		t.Fatalf("restore --dry-run exit=%d stderr=%s", code, stderr.String())
	}
	var dryRes backup.RestoreResult
	if err := json.Unmarshal(stdout.Bytes(), &dryRes); err != nil {
		t.Fatalf("decode restore dry-run output: %v", err)
	}
	if !dryRes.DryRun || dryRes.VerifiedFiles != 2 {
		t.Fatalf("unexpected dry-run result: %+v", dryRes)
	}
	if _, err := os.Stat(dstDir); !os.IsNotExist(err) {
		t.Fatalf("restore --dry-run must not create dstDir")
	}

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"restore", "--data-dir", dstDir, "--input", archivePath}, &stdout, &stderr, defaultCLIHandlers())
	if code != 0 {
		t.Fatalf("restore exit=%d stderr=%s", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = runCLI([]string{"restore", "--dry-run", "--data-dir", dstDir, "--input", archivePath}, &stdout, &stderr, defaultCLIHandlers())
	if code != 0 {
		t.Fatalf("second restore --dry-run exit=%d stderr=%s", code, stderr.String())
	}
	if err := json.Unmarshal(stdout.Bytes(), &dryRes); err != nil {
		t.Fatal(err)
	}
	for _, act := range dryRes.Actions {
		if act.Action != "unchanged" {
			t.Fatalf("expected unchanged after restore, got %+v", act)
		}
	}
}
