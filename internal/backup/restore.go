package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const maxArchiveFileBytes = 64 << 20 // 64 MiB per file safety cap

// RestoreOptions 控制备份恢复与预检行为。
type RestoreOptions struct {
	ArchivePath string
	DataDir     string
	DryRun      bool
	Force       bool
}

// RestoreAction 描述单个文件在恢复时的计划动作。
type RestoreAction struct {
	Path   string `json:"path"`
	Action string `json:"action"` // create | overwrite | unchanged
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// RestoreResult 描述一次恢复或 dry-run 预检的结果摘要。
type RestoreResult struct {
	ArchivePath   string          `json:"archive_path"`
	DataDir       string          `json:"data_dir"`
	DryRun        bool            `json:"dry_run"`
	SchemaVersion int             `json:"schema_version"`
	ServerVersion string          `json:"server_version"`
	CreatedAt     string          `json:"created_at"`
	VerifiedFiles int             `json:"verified_files"`
	Actions       []RestoreAction `json:"actions"`
}

// Restore 校验备份归档完整性，并根据 DryRun/Force 选项执行预检或原子恢复。
func Restore(opts RestoreOptions) (RestoreResult, error) {
	if strings.TrimSpace(opts.ArchivePath) == "" {
		return RestoreResult{}, fmt.Errorf("archive path is required")
	}
	if strings.TrimSpace(opts.DataDir) == "" {
		return RestoreResult{}, fmt.Errorf("data-dir is required")
	}

	manifest, files, err := readAndVerifyArchive(opts.ArchivePath)
	if err != nil {
		return RestoreResult{}, err
	}

	actions := make([]RestoreAction, 0, len(manifest.Entries))
	overwriteCount := 0
	for _, entry := range manifest.Entries {
		targetPath := filepath.Join(opts.DataDir, filepath.FromSlash(entry.Path))
		action, err := classifyRestoreTarget(targetPath, files[entry.Path])
		if err != nil {
			return RestoreResult{}, err
		}
		if action == "overwrite" {
			overwriteCount++
		}
		actions = append(actions, RestoreAction{
			Path:   entry.Path,
			Action: action,
			Size:   entry.Size,
			SHA256: entry.SHA256,
		})
	}

	result := RestoreResult{
		ArchivePath:   opts.ArchivePath,
		DataDir:       opts.DataDir,
		DryRun:        opts.DryRun,
		SchemaVersion: manifest.SchemaVersion,
		ServerVersion: manifest.ServerVersion,
		CreatedAt:     manifest.CreatedAt,
		VerifiedFiles: len(manifest.Entries),
		Actions:       actions,
	}

	if opts.DryRun {
		return result, nil
	}
	if overwriteCount > 0 && !opts.Force {
		return RestoreResult{}, fmt.Errorf("restore would overwrite %d existing file(s); re-run with --force or preview with --dry-run", overwriteCount)
	}

	for _, entry := range manifest.Entries {
		targetPath := filepath.Join(opts.DataDir, filepath.FromSlash(entry.Path))
		mode := os.FileMode(entry.Mode)
		if mode == 0 {
			mode = 0600
		}
		if err := atomicWriteFile(targetPath, files[entry.Path], mode); err != nil {
			return RestoreResult{}, fmt.Errorf("restore %s: %w", entry.Path, err)
		}
	}

	return result, nil
}

func readAndVerifyArchive(archivePath string) (Manifest, map[string][]byte, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return Manifest{}, nil, fmt.Errorf("open archive: %w", err)
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return Manifest{}, nil, fmt.Errorf("open gzip stream: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	var manifestBytes []byte
	files := make(map[string][]byte)

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return Manifest{}, nil, fmt.Errorf("read tar entry: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			return Manifest{}, nil, fmt.Errorf("unsupported tar entry type %d for %q", hdr.Typeflag, hdr.Name)
		}
		cleanName, err := sanitizeArchivePath(hdr.Name)
		if err != nil {
			return Manifest{}, nil, err
		}
		if hdr.Size < 0 || hdr.Size > maxArchiveFileBytes {
			return Manifest{}, nil, fmt.Errorf("archive entry %q exceeds size limit (%d bytes)", cleanName, hdr.Size)
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxArchiveFileBytes+1))
		if err != nil {
			return Manifest{}, nil, fmt.Errorf("read archive entry %q: %w", cleanName, err)
		}
		if int64(len(data)) > maxArchiveFileBytes {
			return Manifest{}, nil, fmt.Errorf("archive entry %q exceeds size limit", cleanName)
		}
		if cleanName == manifestFilename {
			if manifestBytes != nil {
				return Manifest{}, nil, fmt.Errorf("duplicate manifest.json in archive")
			}
			manifestBytes = data
			continue
		}
		if !isIncludedPath(cleanName) {
			return Manifest{}, nil, fmt.Errorf("unexpected file in archive: %q", cleanName)
		}
		if containsPrivateKey(data) {
			return Manifest{}, nil, fmt.Errorf("archive entry %q contains forbidden private key material", cleanName)
		}
		if _, dup := files[cleanName]; dup {
			return Manifest{}, nil, fmt.Errorf("duplicate archive entry: %q", cleanName)
		}
		files[cleanName] = data
	}

	if manifestBytes == nil {
		return Manifest{}, nil, fmt.Errorf("archive is missing manifest.json")
	}

	var manifest Manifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		return Manifest{}, nil, fmt.Errorf("parse manifest.json: %w", err)
	}
	if manifest.SchemaVersion != SchemaVersion {
		return Manifest{}, nil, fmt.Errorf("unsupported backup schema_version %d (want %d)", manifest.SchemaVersion, SchemaVersion)
	}
	if len(manifest.Entries) != len(files) {
		return Manifest{}, nil, fmt.Errorf("manifest entry count (%d) does not match archive files (%d)", len(manifest.Entries), len(files))
	}

	seen := make(map[string]bool, len(manifest.Entries))
	for _, entry := range manifest.Entries {
		cleanName, err := sanitizeArchivePath(entry.Path)
		if err != nil || cleanName != entry.Path {
			return Manifest{}, nil, fmt.Errorf("invalid manifest entry path: %q", entry.Path)
		}
		if seen[entry.Path] {
			return Manifest{}, nil, fmt.Errorf("duplicate manifest entry: %q", entry.Path)
		}
		seen[entry.Path] = true
		data, ok := files[entry.Path]
		if !ok {
			return Manifest{}, nil, fmt.Errorf("manifest entry missing from archive: %q", entry.Path)
		}
		if int64(len(data)) != entry.Size {
			return Manifest{}, nil, fmt.Errorf("size mismatch for %q: archive=%d manifest=%d", entry.Path, len(data), entry.Size)
		}
		sum := sha256.Sum256(data)
		actualSHA := hex.EncodeToString(sum[:])
		if actualSHA != entry.SHA256 {
			return Manifest{}, nil, fmt.Errorf("sha256 mismatch for %q: archive=%s manifest=%s", entry.Path, actualSHA, entry.SHA256)
		}
	}

	sort.Slice(manifest.Entries, func(i, j int) bool { return manifest.Entries[i].Path < manifest.Entries[j].Path })
	return manifest, files, nil
}

func classifyRestoreTarget(targetPath string, desired []byte) (string, error) {
	info, err := os.Lstat(targetPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "create", nil
		}
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("refuse to overwrite symlink target: %s", targetPath)
	}
	if info.IsDir() {
		return "", fmt.Errorf("target path is a directory: %s", targetPath)
	}
	existing, err := os.ReadFile(targetPath)
	if err != nil {
		return "", err
	}
	if bytes.Equal(existing, desired) {
		return "unchanged", nil
	}
	return "overwrite", nil
}

func atomicWriteFile(targetPath string, data []byte, mode os.FileMode) error {
	if info, err := os.Lstat(targetPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refuse to follow symlink: %s", targetPath)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".homeagent-restore-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, targetPath)
}
