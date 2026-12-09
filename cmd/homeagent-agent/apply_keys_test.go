package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunApplyKeysDryRunDoesNotModifyFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "authorized_keys")
	original := "ssh-ed25519 VVNFUg== personal\n# BEGIN HOMEAGENT MANAGED\nssh-ed25519 QUFBQQ== dev-keep\nssh-ed25519 T0xE dev-old\n# END HOMEAGENT MANAGED\n"
	if err := os.WriteFile(target, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}

	input := `{"keys":[{"device_id":"dev-keep","public_key":"ssh-ed25519 QUFBQQ=="},{"device_id":"dev-new","public_key":"ssh-ed25519 TkVX"}]}`
	var out bytes.Buffer
	if err := runApplyKeys([]string{"--dry-run", "--file", target}, strings.NewReader(input), &out); err != nil {
		t.Fatalf("runApplyKeys --dry-run failed: %v", err)
	}

	var resp applyKeysDryRunOutput
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("decode dry-run output: %v\nraw: %s", err, out.String())
	}
	if !resp.DryRun || len(resp.Targets) != 1 {
		t.Fatalf("unexpected dry-run response: %+v", resp)
	}
	plan := resp.Targets[0].Plan
	if !plan.Changed || len(plan.Added) != 1 || len(plan.Removed) != 1 || len(plan.Unchanged) != 1 {
		t.Fatalf("unexpected sync plan: %+v", plan)
	}

	after, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != original {
		t.Fatalf("dry-run modified target file:\n%s", after)
	}
	if _, err := os.Stat(target + ".homeagent.bak"); !os.IsNotExist(err) {
		t.Fatalf("dry-run must not create backup file, stat err=%v", err)
	}

	if err := runApplyKeys([]string{"--file", target}, strings.NewReader(input), &bytes.Buffer{}); err != nil {
		t.Fatalf("real apply failed: %v", err)
	}

	out.Reset()
	if err := runApplyKeys([]string{"--dry-run", "--file", target}, strings.NewReader(input), &out); err != nil {
		t.Fatalf("second dry-run failed: %v", err)
	}
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Targets[0].Plan.Changed {
		t.Fatalf("expected changed=false after apply, got %+v", resp.Targets[0].Plan)
	}
}

func TestRunApplyKeysRejectsPrivateKeyWithoutSideEffect(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "authorized_keys")
	original := "ssh-ed25519 VVNFUg== personal\n"
	if err := os.WriteFile(target, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}

	input := `{"keys":[{"device_id":"bad","public_key":"PuTTY-User-Key-File-2: ssh-rsa"}]}`
	if err := runApplyKeys([]string{"--file", target}, strings.NewReader(input), &bytes.Buffer{}); err == nil {
		t.Fatal("expected error for PuTTY private key")
	}

	after, _ := os.ReadFile(target)
	if string(after) != original {
		t.Fatalf("file changed after rejected input: %q", after)
	}
}
