// Package sshsync 提供 authorized_keys 托管块管理、公钥集合哈希计算及 SSH 公钥同步控制器。
package sshsync

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
)

// Begin 是标记 HomeAgent 托管 authorized_keys 块起始位置的哨兵注释行。
const Begin = "# BEGIN HOMEAGENT MANAGED"

// End 是标记 HomeAgent 托管 authorized_keys 块结束位置的哨兵注释行。
const End = "# END HOMEAGENT MANAGED"

// Key 表示单台设备的 SSH 公钥条目。
type Key struct {
	DeviceID  string `json:"device_id"`
	PublicKey string `json:"public_key"`
}

// KeySet 表示待部署的设备公钥集合。
type KeySet struct {
	Keys []Key `json:"keys"`
}

// KeySyncPayload 表示通过 SSE 推送给客户端 Agent 的 key_sync 事件载荷。
type KeySyncPayload struct {
	Version int64  `json:"version"`
	Hash    string `json:"hash"`
	Keys    []Key  `json:"keys"`
}

var allowedAlgorithms = map[string]bool{
	"ssh-ed25519":        true,
	"ssh-rsa":            true,
	"ecdsa-sha2-nistp256": true,
	"ecdsa-sha2-nistp384": true,
	"ecdsa-sha2-nistp521": true,
}

var forbiddenPrivateKeyMarkers = []string{
	"-----begin",
	"private key-----",
	"openssh private key",
	"rsa private key",
	"ec private key",
	"dsa private key",
	"encrypted private key",
	"putty-user-key-file-",
	"private-lines:",
	"private-mac:",
	"private-hash:",
}

// ValidatePublicKey 严格校验单条待下发 SSH 公钥，显式拒绝私钥标记、控制字符、非法算法和非法 Base64。
func ValidatePublicKey(raw string) error {
	_, _, err := validatePublicKey(raw)
	return err
}

// ComputeKeySetHash 对 SSH 公钥切片计算确定性的 SHA256 十六进制摘要，用于版本与内容一致性校验。
func ComputeKeySetHash(keys []Key) string {
	var lines []string
	seen := map[string]bool{}
	for _, k := range keys {
		if strings.ContainsAny(k.PublicKey, "\r\n\x00") || containsForbiddenPrivateKeyMarker(k.PublicKey) {
			continue
		}
		fields := strings.Fields(k.PublicKey)
		if len(fields) < 2 || !allowedAlgorithms[fields[0]] {
			continue
		}
		identity := fields[0] + " " + fields[1]
		if seen[identity] {
			continue
		}
		seen[identity] = true
		lines = append(lines, identity+" "+sanitizeComment(k.DeviceID))
	}
	sort.Strings(lines)
	h := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(h[:])
}

func containsForbiddenPrivateKeyMarker(raw string) bool {
	lower := strings.ToLower(raw)
	for _, marker := range forbiddenPrivateKeyMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// UpdateManagedBlock 在已有 authorized_keys 内容中原子替换或追加 HomeAgent 托管公钥块，同时完整保留用户自身原有密钥。
func UpdateManagedBlock(existing []byte, keys []Key) ([]byte, error) {
	_, updated, err := PlanManagedBlock(existing, keys)
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func validateKeySet(keys []Key) ([]KeyEntry, error) {
	seen := make(map[string]bool, len(keys))
	entries := make([]KeyEntry, 0, len(keys))
	for _, k := range keys {
		alg, body, err := validatePublicKey(k.PublicKey)
		if err != nil {
			return nil, fmt.Errorf("invalid public key for %s: %w", k.DeviceID, err)
		}
		identity := alg + " " + body
		if seen[identity] {
			continue
		}
		seen[identity] = true
		comment := sanitizeComment(k.DeviceID)
		line := identity
		if comment != "" {
			line = identity + " " + comment
		}
		entries = append(entries, KeyEntry{
			DeviceID:  k.DeviceID,
			Algorithm: alg,
			KeyBody:   body,
			Line:      line,
		})
	}
	return entries, nil
}

func validatePublicKey(raw string) (string, string, error) {
	if strings.ContainsAny(raw, "\r\n\x00") {
		return "", "", fmt.Errorf("private key or embedded newline is not allowed")
	}
	lower := strings.ToLower(raw)
	for _, marker := range forbiddenPrivateKeyMarkers {
		if strings.Contains(lower, marker) {
			return "", "", fmt.Errorf("private key material is not allowed")
		}
	}
	fields := strings.Fields(raw)
	if len(fields) < 2 {
		return "", "", fmt.Errorf("missing algorithm or key body")
	}
	if !allowedAlgorithms[fields[0]] {
		return "", "", fmt.Errorf("unsupported public key algorithm or unexpected options")
	}
	decoded, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil || len(decoded) == 0 {
		return "", "", fmt.Errorf("invalid key body: %v", err)
	}
	return fields[0], fields[1], nil
}

func scanLines(b []byte) []string {
	b = bytes.TrimSuffix(b, []byte("\n"))
	if len(b) == 0 {
		return nil
	}
	var lines []string
	s := bufio.NewScanner(bytes.NewReader(b))
	for s.Scan() {
		lines = append(lines, strings.TrimSuffix(s.Text(), "\r"))
	}
	return lines
}

func sanitizeComment(s string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			return '-'
		}
		return r
	}, s)
}
