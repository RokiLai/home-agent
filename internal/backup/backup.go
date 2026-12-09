// Package backup 提供 HomeAgent 服务端数据目录的安全备份、完整性校验与可预检恢复能力。
// 备份严格排除管理员私钥、硬件指纹密钥及临时中转文件，确保备份材料不含私钥且支持原子落盘。
package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// SchemaVersion 是备份清单的当前格式版本。
const SchemaVersion = 1

const manifestFilename = "manifest.json"

// Manifest 描述一份备份归档的元信息与全部文件校验摘要。
type Manifest struct {
	SchemaVersion int             `json:"schema_version"`
	ServerVersion string          `json:"server_version"`
	CreatedAt     string          `json:"created_at"`
	Entries       []ManifestEntry `json:"entries"`
	Excluded      []string        `json:"excluded,omitempty"`
}

// ManifestEntry 描述备份归档中的单个常规文件。
type ManifestEntry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Mode   uint32 `json:"mode"`
}

// CreateOptions 控制备份归档的生成参数。
type CreateOptions struct {
	DataDir       string
	OutputPath    string
	ServerVersion string
	RetainCount   int
}

// CreateResult 描述一次备份执行的摘要结果。
type CreateResult struct {
	ArchivePath   string   `json:"archive_path"`
	SchemaVersion int      `json:"schema_version"`
	ServerVersion string   `json:"server_version"`
	CreatedAt     string   `json:"created_at"`
	FileCount     int      `json:"file_count"`
	TotalBytes    int64    `json:"total_bytes"`
	ExcludedFiles []string `json:"excluded_files,omitempty"`
	PrunedBackups []string `json:"pruned_backups,omitempty"`
}

var allowedRootFiles = map[string]bool{
	"devices.json":               true,
	"acl.yaml":                   true,
	"auth.json":                  true,
	"enrollment.json":            true,
	"control-plane.json":         true,
	"commands.json":              true,
	"deliveries.json":            true,
	"device-network-state.json":  true,
	"router-prefix-state.json":   true,
	"cloudflare-ddns.json":       true,
	"file-access-tokens.json":    true,
	"version-status.json":        true,
	"server-upgrades.json":       true,
	"control-plane.migrated":     true,
	"mysql-users.backfilled":     true,
}

var allowedExactPaths = map[string]bool{
	"ssh/known_hosts":       true,
	"keys/admin_ed25519.pub": true,
}

var allowedDirPrefixes = []string{
	"health/",
	"alerting/",
}

var privateKeyContentMarkers = []string{
	"-----BEGIN OPENSSH PRIVATE KEY-----",
	"-----BEGIN RSA PRIVATE KEY-----",
	"-----BEGIN EC PRIVATE KEY-----",
	"-----BEGIN DSA PRIVATE KEY-----",
	"-----BEGIN PRIVATE KEY-----",
	"-----BEGIN ENCRYPTED PRIVATE KEY-----",
	"PuTTY-User-Key-File-",
}

// DefaultOutputPath 生成默认备份文件路径（位于 <dataDir>/backups/ 下）。
func DefaultOutputPath(dataDir string, now time.Time) string {
	name := fmt.Sprintf("homeagent-backup-%s.tar.gz", now.UTC().Format("20060102-150405"))
	return filepath.Join(dataDir, "backups", name)
}

// Create 将 dataDir 中的可恢复控制平面状态打包为带 SHA256 清单的 .tar.gz 归档。
func Create(opts CreateOptions) (CreateResult, error) {
	if strings.TrimSpace(opts.DataDir) == "" {
		return CreateResult{}, fmt.Errorf("data-dir is required")
	}
	info, err := os.Stat(opts.DataDir)
	if err != nil {
		return CreateResult{}, fmt.Errorf("stat data-dir: %w", err)
	}
	if !info.IsDir() {
		return CreateResult{}, fmt.Errorf("data-dir is not a directory: %s", opts.DataDir)
	}

	now := time.Now().UTC()
	outPath := strings.TrimSpace(opts.OutputPath)
	if outPath == "" {
		outPath = DefaultOutputPath(opts.DataDir, now)
	}

	type collectedFile struct {
		entry ManifestEntry
		data  []byte
	}
	var collected []collectedFile
	var excluded []string
	var totalBytes int64

	err = filepath.WalkDir(opts.DataDir, func(fullPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if fullPath == opts.DataDir {
			return nil
		}
		relFS, err := filepath.Rel(opts.DataDir, fullPath)
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(relFS)
		if d.Type()&os.ModeSymlink != 0 {
			excluded = append(excluded, rel)
			return nil
		}
		if d.IsDir() {
			if rel == "backups" || rel == "files" {
				excluded = append(excluded, rel+"/")
				return filepath.SkipDir
			}
			return nil
		}
		if !isIncludedPath(rel) {
			excluded = append(excluded, rel)
			return nil
		}
		raw, err := os.ReadFile(fullPath)
		if err != nil {
			return fmt.Errorf("read %s: %w", rel, err)
		}
		if containsPrivateKey(raw) {
			excluded = append(excluded, rel)
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		mode := uint32(fi.Mode().Perm())
		if mode == 0 {
			mode = 0600
		}
		collected = append(collected, collectedFile{
			entry: ManifestEntry{
				Path:   rel,
				Size:   int64(len(raw)),
				SHA256: hex.EncodeToString(sum[:]),
				Mode:   mode,
			},
			data: raw,
		})
		totalBytes += int64(len(raw))
		return nil
	})
	if err != nil {
		return CreateResult{}, err
	}

	sort.Slice(collected, func(i, j int) bool { return collected[i].entry.Path < collected[j].entry.Path })
	sort.Strings(excluded)

	manifest := Manifest{
		SchemaVersion: SchemaVersion,
		ServerVersion: opts.ServerVersion,
		CreatedAt:     now.Format(time.RFC3339),
		Entries:       make([]ManifestEntry, 0, len(collected)),
		Excluded:      excluded,
	}
	for _, item := range collected {
		manifest.Entries = append(manifest.Entries, item.entry)
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return CreateResult{}, err
	}
	manifestBytes = append(manifestBytes, '\n')

	if err := os.MkdirAll(filepath.Dir(outPath), 0700); err != nil {
		return CreateResult{}, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(outPath), ".homeagent-backup-*.tmp")
	if err != nil {
		return CreateResult{}, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return CreateResult{}, err
	}

	gz := gzip.NewWriter(tmp)
	tw := tar.NewWriter(gz)

	writeTarEntry := func(name string, data []byte, mode int64) error {
		hdr := &tar.Header{
			Name:    name,
			Mode:    mode,
			Size:    int64(len(data)),
			ModTime: now,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}

	if err := writeTarEntry(manifestFilename, manifestBytes, 0600); err != nil {
		_ = tw.Close()
		_ = gz.Close()
		_ = tmp.Close()
		return CreateResult{}, err
	}
	for _, item := range collected {
		if err := writeTarEntry(item.entry.Path, item.data, int64(item.entry.Mode)); err != nil {
			_ = tw.Close()
			_ = gz.Close()
			_ = tmp.Close()
			return CreateResult{}, err
		}
	}

	if err := tw.Close(); err != nil {
		_ = gz.Close()
		_ = tmp.Close()
		return CreateResult{}, err
	}
	if err := gz.Close(); err != nil {
		_ = tmp.Close()
		return CreateResult{}, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return CreateResult{}, err
	}
	if err := tmp.Close(); err != nil {
		return CreateResult{}, err
	}
	if err := os.Rename(tmpName, outPath); err != nil {
		return CreateResult{}, err
	}

	var pruned []string
	if opts.RetainCount > 0 {
		pruned, err = pruneOldBackups(filepath.Dir(outPath), outPath, opts.RetainCount)
		if err != nil {
			return CreateResult{}, err
		}
	}

	return CreateResult{
		ArchivePath:   outPath,
		SchemaVersion: manifest.SchemaVersion,
		ServerVersion: manifest.ServerVersion,
		CreatedAt:     manifest.CreatedAt,
		FileCount:     len(collected),
		TotalBytes:    totalBytes,
		ExcludedFiles: excluded,
		PrunedBackups: pruned,
	}, nil
}

func isIncludedPath(rel string) bool {
	if rel == "" || strings.HasSuffix(rel, ".tmp") || strings.HasSuffix(rel, ".lock") || strings.HasSuffix(rel, ".bak") {
		return false
	}
	if allowedRootFiles[rel] || allowedExactPaths[rel] {
		return true
	}
	for _, prefix := range allowedDirPrefixes {
		if strings.HasPrefix(rel, prefix) {
			return true
		}
	}
	return false
}

func containsPrivateKey(data []byte) bool {
	for _, marker := range privateKeyContentMarkers {
		if bytes.Contains(data, []byte(marker)) {
			return true
		}
	}
	return false
}

func pruneOldBackups(dir, keepPath string, retain int) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	type backupFile struct {
		path    string
		modTime time.Time
		name    string
	}
	var candidates []backupFile
	cleanKeep := filepath.Clean(keepPath)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "homeagent-backup-") || !strings.HasSuffix(name, ".tar.gz") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		candidates = append(candidates, backupFile{
			path:    filepath.Join(dir, name),
			modTime: info.ModTime(),
			name:    name,
		})
	}
	if len(candidates) <= retain {
		return nil, nil
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].modTime.Equal(candidates[j].modTime) {
			return candidates[i].name > candidates[j].name
		}
		return candidates[i].modTime.After(candidates[j].modTime)
	})
	var pruned []string
	kept := 0
	for _, cand := range candidates {
		if filepath.Clean(cand.path) == cleanKeep || kept < retain {
			kept++
			continue
		}
		if err := os.Remove(cand.path); err != nil {
			return pruned, err
		}
		pruned = append(pruned, cand.path)
	}
	return pruned, nil
}

func sanitizeArchivePath(name string) (string, error) {
	if strings.TrimSpace(name) == "" || strings.ContainsRune(name, '\x00') || strings.ContainsRune(name, '\\') {
		return "", fmt.Errorf("invalid archive path: %q", name)
	}
	if strings.HasPrefix(name, "/") {
		return "", fmt.Errorf("absolute archive path is not allowed: %q", name)
	}
	cleaned := path.Clean(name)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("path traversal detected in archive: %q", name)
	}
	return cleaned, nil
}
