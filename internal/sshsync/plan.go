package sshsync

import (
	"fmt"
	"os"
	"strings"
)

// KeyEntry 表示规范化后的单条托管 SSH 公钥条目。
type KeyEntry struct {
	DeviceID  string `json:"device_id,omitempty"`
	Algorithm string `json:"algorithm"`
	KeyBody   string `json:"key_body"`
	Line      string `json:"line"`
}

func (e KeyEntry) identity() string {
	return e.Algorithm + " " + e.KeyBody
}

// SyncPlan 描述将目标 KeySet 应用到现有 authorized_keys 托管区时的变更计划。
type SyncPlan struct {
	Changed   bool       `json:"changed"`
	Added     []KeyEntry `json:"added"`
	Removed   []KeyEntry `json:"removed"`
	Unchanged []KeyEntry `json:"unchanged"`
}

// PlanManagedBlock 计算将目标 keys 写入 existing 托管区时的变更计划与更新后内容。
// 若公钥非法或现有托管区结构损坏，返回错误且不修改输入切片。
func PlanManagedBlock(existing []byte, keys []Key) (SyncPlan, []byte, error) {
	desired, err := validateKeySet(keys)
	if err != nil {
		return SyncPlan{}, nil, err
	}

	lines := scanLines(existing)
	start, end := -1, -1
	for i, line := range lines {
		if line == Begin {
			if start >= 0 {
				return SyncPlan{}, nil, fmt.Errorf("multiple managed blocks")
			}
			start = i
		}
		if line == End {
			if start < 0 || end >= 0 {
				return SyncPlan{}, nil, fmt.Errorf("malformed managed block")
			}
			end = i
		}
	}
	if (start >= 0) != (end >= 0) || (end >= 0 && end < start) {
		return SyncPlan{}, nil, fmt.Errorf("malformed managed block")
	}

	var currentEntries []KeyEntry
	if start >= 0 && end > start {
		currentEntries = parseExistingManagedEntries(lines[start+1 : end])
	}

	plan := diffManagedEntries(currentEntries, desired)

	block := make([]string, 0, len(desired))
	for _, entry := range desired {
		block = append(block, entry.Line)
	}
	replacement := make([]string, 0, len(block)+2)
	replacement = append(replacement, Begin)
	replacement = append(replacement, block...)
	replacement = append(replacement, End)

	var outLines []string
	if start >= 0 {
		outLines = make([]string, 0, len(lines)-(end-start+1)+len(replacement))
		outLines = append(outLines, lines[:start]...)
		outLines = append(outLines, replacement...)
		outLines = append(outLines, lines[end+1:]...)
	} else {
		outLines = make([]string, 0, len(lines)+len(replacement)+1)
		outLines = append(outLines, lines...)
		if len(outLines) > 0 && outLines[len(outLines)-1] != "" {
			outLines = append(outLines, "")
		}
		outLines = append(outLines, replacement...)
	}

	updated := []byte(strings.Join(outLines, "\n") + "\n")
	plan.Changed = string(updated) != string(existing)
	return plan, updated, nil
}

// PlanManagedFile 以只读方式计算目标 authorized_keys 文件的同步计划，不创建目录或写入任何文件。
func PlanManagedFile(path string, keys []Key) (SyncPlan, error) {
	if err := validateTargetPath(path); err != nil {
		return SyncPlan{}, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return SyncPlan{}, err
		}
		info = nil
	}
	if info != nil && info.Mode()&os.ModeSymlink != 0 {
		return SyncPlan{}, fmt.Errorf("refuse to follow symlink: %s", path)
	}
	var original []byte
	if info != nil {
		original, err = os.ReadFile(path)
		if err != nil {
			return SyncPlan{}, err
		}
	}
	plan, _, err := PlanManagedBlock(original, keys)
	return plan, err
}

func parseExistingManagedEntries(lines []string) []KeyEntry {
	seen := map[string]bool{}
	entries := make([]KeyEntry, 0, len(lines))
	for _, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		alg, body, err := validatePublicKey(trimmed)
		if err != nil {
			continue
		}
		identity := alg + " " + body
		if seen[identity] {
			continue
		}
		seen[identity] = true
		fields := strings.Fields(trimmed)
		comment := ""
		if len(fields) > 2 {
			comment = strings.Join(fields[2:], " ")
		}
		entries = append(entries, KeyEntry{
			DeviceID:  comment,
			Algorithm: alg,
			KeyBody:   body,
			Line:      trimmed,
		})
	}
	return entries
}

func diffManagedEntries(current, desired []KeyEntry) SyncPlan {
	currentMap := make(map[string]KeyEntry, len(current))
	for _, entry := range current {
		currentMap[entry.identity()] = entry
	}
	desiredMap := make(map[string]KeyEntry, len(desired))
	for _, entry := range desired {
		desiredMap[entry.identity()] = entry
	}

	plan := SyncPlan{
		Added:     make([]KeyEntry, 0),
		Removed:   make([]KeyEntry, 0),
		Unchanged: make([]KeyEntry, 0),
	}
	for _, entry := range desired {
		if _, exists := currentMap[entry.identity()]; exists {
			plan.Unchanged = append(plan.Unchanged, entry)
		} else {
			plan.Added = append(plan.Added, entry)
		}
	}
	for _, entry := range current {
		if _, exists := desiredMap[entry.identity()]; !exists {
			plan.Removed = append(plan.Removed, entry)
		}
	}
	return plan
}
