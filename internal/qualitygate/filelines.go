package qualitygate

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// MaxCodeFileLines 是仓库代码文件与测试文件的最大允许行数。
const MaxCodeFileLines = 500

// FileLinesResult 记录代码文件行数上限检查结果。
type FileLinesResult struct {
	Violations []string `json:"violations"`
	Checked    int      `json:"checked"`
	Passed     bool     `json:"passed"`
}

// CheckFileLines 检查仓库内所有已跟踪及未忽略的新增代码文件与测试文件是否超过 maxLines 行。
func CheckFileLines(rootDir string, maxLines int) (*FileLinesResult, error) {
	if maxLines <= 0 {
		maxLines = MaxCodeFileLines
	}
	res := &FileLinesResult{Passed: true}

	cmd := exec.Command("git", "ls-files", "--cached", "--others", "--exclude-standard", "-z")
	cmd.Dir = rootDir
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files failed: %w", err)
	}

	entries := bytes.Split(out, []byte{0})
	for _, raw := range entries {
		if len(raw) == 0 {
			continue
		}
		relPath := filepath.ToSlash(string(raw))
		if !isCodeFileForLineLimit(relPath) {
			continue
		}
		absPath := filepath.Join(rootDir, filepath.FromSlash(relPath))
		info, statErr := os.Lstat(absPath)
		if statErr != nil || !info.Mode().IsRegular() {
			continue
		}
		data, readErr := os.ReadFile(absPath)
		if readErr != nil {
			return nil, fmt.Errorf("read %s failed: %w", relPath, readErr)
		}
		res.Checked++
		lineCount := countLines(data)
		if lineCount > maxLines {
			res.Violations = append(res.Violations, fmt.Sprintf("%s has %d lines (limit %d)", relPath, lineCount, maxLines))
		}
	}

	sort.Strings(res.Violations)
	if len(res.Violations) > 0 {
		res.Passed = false
	}
	return res, nil
}

func isCodeFileForLineLimit(relPath string) bool {
	if relPath == "" {
		return false
	}
	if strings.HasPrefix(relPath, "vendor/") || strings.Contains(relPath, "/vendor/") {
		return false
	}
	ext := strings.ToLower(filepath.Ext(relPath))
	switch ext {
	case ".go", ".js", ".mjs", ".cjs", ".ts", ".tsx", ".jsx",
		".css", ".scss", ".html", ".htm",
		".sh", ".bash", ".ps1", ".awk", ".py", ".sql", ".vue", ".svelte":
		return true
	default:
		return false
	}
}

func countLines(data []byte) int {
	if len(data) == 0 {
		return 0
	}
	n := bytes.Count(data, []byte{'\n'})
	if data[len(data)-1] != '\n' {
		n++
	}
	return n
}
