package backup

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func seedDataDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mustWrite := func(rel, content string, mode os.FileMode) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite("devices.json", `{"devices":[{"id":"dev-1"}],"grants":[]}`, 0600)
	mustWrite("acl.yaml", "default_policy: deny\n", 0600)
	mustWrite("device-network-state.json", `{"dev-1":{"ipv6":"2001:db8::1"}}`, 0600)
	mustWrite("ssh/known_hosts", "10.0.0.1 ssh-ed25519 QUFBQQ==\n", 0600)
	mustWrite("keys/admin_ed25519.pub", "ssh-ed25519 QURNSU4= homeagent-admin\n", 0644)
	mustWrite("health/events.json", `[]`, 0600)

	// Sensitive / excluded files that MUST NOT enter the archive
	mustWrite("keys/admin_ed25519", "-----BEGIN OPENSSH PRIVATE KEY-----\nsecret\n-----END OPENSSH PRIVATE KEY-----\n", 0600)
	mustWrite("hardware-fingerprint.key", "super-secret-hmac-key", 0600)
	mustWrite("files/relay-temp.bin", "temporary-file-relay-payload", 0600)
	mustWrite("devices.json.tmp", "partial", 0600)

	return dir
}

func TestCreateBackupExcludesSecretsAndRestoresCleanly(t *testing.T) {
	srcDir := seedDataDir(t)
	archive := filepath.Join(t.TempDir(), "backup.tar.gz")

	res, err := Create(CreateOptions{
		DataDir:       srcDir,
		OutputPath:    archive,
		ServerVersion: "v0.6.87",
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if res.SchemaVersion != SchemaVersion || res.FileCount != 6 {
		t.Fatalf("unexpected CreateResult: %+v", res)
	}

	// Verify dry-run on empty target dir does not create target dir or files
	dstDir := filepath.Join(t.TempDir(), "restored")
	dryRes, err := Restore(RestoreOptions{
		ArchivePath: archive,
		DataDir:     dstDir,
		DryRun:      true,
	})
	if err != nil {
		t.Fatalf("Restore --dry-run failed: %v", err)
	}
	if !dryRes.DryRun || dryRes.VerifiedFiles != 6 {
		t.Fatalf("unexpected dry-run result: %+v", dryRes)
	}
	for _, act := range dryRes.Actions {
		if act.Action != "create" {
			t.Fatalf("expected create action for empty dir, got %+v", act)
		}
		if strings.Contains(act.Path, "admin_ed25519") && !strings.HasSuffix(act.Path, ".pub") {
			t.Fatalf("private key leaked into archive: %s", act.Path)
		}
	}
	if _, err := os.Stat(dstDir); !os.IsNotExist(err) {
		t.Fatalf("dry-run must not create target directory, stat err=%v", err)
	}

	// Real restore into empty target dir
	realRes, err := Restore(RestoreOptions{
		ArchivePath: archive,
		DataDir:     dstDir,
	})
	if err != nil {
		t.Fatalf("Restore failed: %v", err)
	}
	if realRes.DryRun || realRes.VerifiedFiles != 6 {
		t.Fatalf("unexpected restore result: %+v", realRes)
	}
	gotDevices, err := os.ReadFile(filepath.Join(dstDir, "devices.json"))
	if err != nil || !strings.Contains(string(gotDevices), `"dev-1"`) {
		t.Fatalf("restored devices.json mismatch: %q %v", gotDevices, err)
	}
	if _, err := os.Stat(filepath.Join(dstDir, "keys", "admin_ed25519")); !os.IsNotExist(err) {
		t.Fatalf("private key must not exist in restored dir")
	}

	// Modify one file; restore without --force must fail and keep modified file intact
	modified := `{"devices":[{"id":"changed"}],"grants":[]}`
	if err := os.WriteFile(filepath.Join(dstDir, "devices.json"), []byte(modified), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(RestoreOptions{ArchivePath: archive, DataDir: dstDir}); err == nil {
		t.Fatal("expected overwrite protection without --force")
	}
	afterBlocked, _ := os.ReadFile(filepath.Join(dstDir, "devices.json"))
	if string(afterBlocked) != modified {
		t.Fatalf("blocked restore modified file: %q", afterBlocked)
	}

	// Restore with --force succeeds
	if _, err := Restore(RestoreOptions{ArchivePath: archive, DataDir: dstDir, Force: true}); err != nil {
		t.Fatalf("Restore --force failed: %v", err)
	}
	afterForce, _ := os.ReadFile(filepath.Join(dstDir, "devices.json"))
	if !strings.Contains(string(afterForce), `"dev-1"`) {
		t.Fatalf("expected restored original content, got %q", afterForce)
	}
}

func TestRestoreRejectsTamperedChecksumAndTraversal(t *testing.T) {
	writeCustomArchive := func(t *testing.T, entries map[string][]byte) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "custom.tar.gz")
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		gz := gzip.NewWriter(f)
		tw := tar.NewWriter(gz)
		for name, data := range entries {
			if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(data))}); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write(data); err != nil {
				t.Fatal(err)
			}
		}
		_ = tw.Close()
		_ = gz.Close()
		_ = f.Close()
		return p
	}

	// 1. Bad SHA256
	badManifest, _ := json.Marshal(Manifest{
		SchemaVersion: SchemaVersion,
		Entries:       []ManifestEntry{{Path: "devices.json", Size: 2, SHA256: strings.Repeat("0", 64), Mode: 0600}},
	})
	badArchive := writeCustomArchive(t, map[string][]byte{
		"manifest.json": badManifest,
		"devices.json":  []byte("{}"),
	})
	if _, err := Restore(RestoreOptions{ArchivePath: badArchive, DataDir: t.TempDir(), DryRun: true}); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected sha256 mismatch error, got %v", err)
	}

	// 2. Unsupported schema_version
	futureManifest, _ := json.Marshal(Manifest{SchemaVersion: 99, Entries: []ManifestEntry{}})
	futureArchive := writeCustomArchive(t, map[string][]byte{"manifest.json": futureManifest})
	if _, err := Restore(RestoreOptions{ArchivePath: futureArchive, DataDir: t.TempDir(), DryRun: true}); err == nil || !strings.Contains(err.Error(), "schema_version") {
		t.Fatalf("expected schema_version error, got %v", err)
	}

	// 3. Path traversal
	traversalArchive := writeCustomArchive(t, map[string][]byte{
		"../escape.json": []byte("{}"),
		"manifest.json":  badManifest,
	})
	if _, err := Restore(RestoreOptions{ArchivePath: traversalArchive, DataDir: t.TempDir(), DryRun: true}); err == nil || !strings.Contains(err.Error(), "path traversal") {
		t.Fatalf("expected path traversal error, got %v", err)
	}
}

func TestCreateBackupPrunesOldArchives(t *testing.T) {
	srcDir := seedDataDir(t)
	backupDir := filepath.Join(srcDir, "backups")
	if err := os.MkdirAll(backupDir, 0700); err != nil {
		t.Fatal(err)
	}
	old1 := filepath.Join(backupDir, "homeagent-backup-20260101-000001.tar.gz")
	old2 := filepath.Join(backupDir, "homeagent-backup-20260101-000002.tar.gz")
	unrelated := filepath.Join(backupDir, "keep-me.tar.gz")
	for i, p := range []string{old1, old2, unrelated} {
		if err := os.WriteFile(p, []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
		ts := time.Now().Add(-time.Duration(10-i) * time.Hour)
		_ = os.Chtimes(p, ts, ts)
	}

	latest := filepath.Join(backupDir, "homeagent-backup-20261209-120000.tar.gz")
	res, err := Create(CreateOptions{
		DataDir:     srcDir,
		OutputPath:  latest,
		RetainCount: 2,
	})
	if err != nil {
		t.Fatalf("Create with retain failed: %v", err)
	}
	if len(res.PrunedBackups) != 1 || res.PrunedBackups[0] != old1 {
		t.Fatalf("expected old1 to be pruned, got %+v", res.PrunedBackups)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("unrelated archive should not be touched: %v", err)
	}
}
