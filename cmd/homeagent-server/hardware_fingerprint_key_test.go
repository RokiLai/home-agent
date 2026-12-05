package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadOrCreateHardwareFingerprintKeyIsStableAndPrivate(t *testing.T) {
	dir := t.TempDir()
	first, err := loadOrCreateHardwareFingerprintKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := loadOrCreateHardwareFingerprintKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 32 || !bytes.Equal(first, second) {
		t.Fatal("key was not stable")
	}
	info, err := os.Stat(filepath.Join(dir, "hardware-fingerprint.key"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("mode = %v, err=%v", info.Mode().Perm(), err)
	}
}

func TestValidateHardwareFingerprintKeyModeByOS(t *testing.T) {
	if err := validateHardwareFingerprintKeyMode("windows", 0666); err != nil {
		t.Fatalf("windows 0666 mode failed: %v", err)
	}
	if err := validateHardwareFingerprintKeyMode("linux", 0600); err != nil {
		t.Fatalf("linux 0600 mode failed: %v", err)
	}
	if err := validateHardwareFingerprintKeyMode("linux", 0666); err == nil {
		t.Fatal("linux 0666 mode should be rejected")
	}
}
