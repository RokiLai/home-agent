package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"homeagent/internal/sshsync"
	"homeagent/internal/version"
)

func (d *Daemon) applyKeysWithRetry(ctx context.Context, keys []sshsync.Key) error {
	retryDelays := d.applyKeyRetryDelays
	if len(retryDelays) == 0 {
		retryDelays = []time.Duration{0, 2 * time.Second, 5 * time.Second, 15 * time.Second}
	}
	var lastErr error

	for _, delay := range retryDelays {
		if delay > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
		}

		err := d.applyKeysToDestinations(keys)
		if err == nil {
			return nil
		}
		lastErr = err
		d.log.Warn("apply_keys_failed_will_retry", "error", err, "next_delay", delay)
	}
	return fmt.Errorf("apply keys failed after retries: %w", lastErr)
}

func (d *Daemon) applyKeysToDestinations(keys []sshsync.Key) error {
	// 1. Primary authorized_keys
	if err := updateAuthorizedKeysFile(d.cfg.AuthorizedKeysPath, keys); err != nil {
		return fmt.Errorf("primary authorized_keys (%s): %w", d.cfg.AuthorizedKeysPath, err)
	}

	// 2. Dropbear authorized_keys if present (OpenWrt / Linux)
	if d.cfg.DropbearKeysPath != "" {
		if err := updateAuthorizedKeysFile(d.cfg.DropbearKeysPath, keys); err != nil {
			d.log.Warn("dropbear_keys_update_failed", "path", d.cfg.DropbearKeysPath, "error", err)
		}
	}

	return nil
}

func (d *Daemon) sendAck(ctx context.Context, module, status string, versionVal int64, hash, errMsg string) error {
	return d.sendAckResult(ctx, module, status, versionVal, hash, errMsg, nil)
}

func (d *Daemon) sendAckResult(ctx context.Context, module, status string, versionVal int64, hash, errMsg string, result any) error {
	return d.sendAckWithFingerprintResult(ctx, module, status, versionVal, hash, "", errMsg, result)
}

func (d *Daemon) sendAckWithFingerprint(ctx context.Context, module, status string, versionVal int64, hash, fingerprint, errMsg string) error {
	return d.sendAckWithFingerprintResult(ctx, module, status, versionVal, hash, fingerprint, errMsg, nil)
}

func (d *Daemon) sendAckWithFingerprintResult(ctx context.Context, module, status string, versionVal int64, hash, fingerprint, errMsg string, result any) error {
	wireStatus := status
	if commandID, ok := ctx.Value(commandIDContextKey{}).(string); ok && commandID != "" {
		switch status {
		case "error":
			wireStatus = "failed"
		case "synced", "upgraded", "revoked", "shutting_down":
			wireStatus = "succeeded"
		}
	}
	bodyMap := map[string]any{
		"module":          module,
		"status":          wireStatus,
		"applied_version": versionVal,
		"applied_hash":    hash,
		"ssh_fingerprint": fingerprint,
		"error_message":   errMsg,
		"agent_version":   version.GetAgent(),
	}
	if result != nil {
		bodyMap["result"] = result
	}
	if module == "github_credentials" {
		bodyMap["github_version"] = versionVal
	}
	if commandID, ok := ctx.Value(commandIDContextKey{}).(string); ok && commandID != "" {
		bodyMap["command_id"] = commandID
		bodyMap["protocol"] = 1
		bodyMap["ack_mode"] = "two_phase"
	}
	bodyBytes, _ := json.Marshal(bodyMap)
	if commandID, ok := ctx.Value(commandIDContextKey{}).(string); ok && commandID != "" && status != "accepted" {
		if err := d.ledger.commit(commandID, bodyBytes); err != nil {
			return err
		}
	}
	return d.postAck(ctx, bodyBytes)
}

func (d *Daemon) postAck(ctx context.Context, bodyBytes []byte) error {
	endpoint := fmt.Sprintf("%s/api/v1/devices/%s/ack", d.GetActiveServerURL(), d.cfg.DeviceID)
	var decoded map[string]any
	_ = json.Unmarshal(bodyBytes, &decoded)

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, "POST", endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+d.cfg.Token)
	req.Header.Set("Content-Type", "application/json")

	client := d.cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		d.log.Warn("failed_to_send_ack", "error", err)
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		d.log.Warn("ack_endpoint_returned_non_200", "status", resp.StatusCode)
		return fmt.Errorf("ack status: %d", resp.StatusCode)
	}
	status, _ := decoded["status"].(string)
	if id, ok := decoded["command_id"].(string); ok && id != "" && status != "accepted" {
		_ = d.ledger.confirm(id)
	}
	return nil
}

func (d *Daemon) sendAccepted(ctx context.Context, module string) {
	if commandID, ok := ctx.Value(commandIDContextKey{}).(string); ok && commandID != "" {
		_ = d.sendAck(ctx, module, "accepted", 0, "", "")
	}
}

func (d *Daemon) startCommand(ctx context.Context) bool {
	id, ok := ctx.Value(commandIDContextKey{}).(string)
	if !ok || id == "" {
		return true
	}
	started, err := d.ledger.start(id)
	if err != nil {
		d.log.Error("command_ledger_persist_failed", "command_id", id, "error", err)
		return false
	}
	if !started {
		d.log.Info("duplicate_command_suppressed", "command_id", id)
		return false
	}
	return true
}

func (d *Daemon) calculateJitter(base time.Duration) time.Duration {
	maxJitterMs := int64(base / time.Millisecond / 4)
	if maxJitterMs <= 0 {
		return 0
	}
	n, err := rand.Int(rand.Reader, big.NewInt(maxJitterMs))
	if err != nil {
		return 0
	}
	return time.Duration(n.Int64()) * time.Millisecond
}

func updateAuthorizedKeysFile(path string, keys []sshsync.Key) error {
	_, err := sshsync.ApplyManagedFile(path, keys)
	return err
}

// DefaultDropbearKeysPath returns the OpenWrt Dropbear authorized_keys path when present on Linux.
func DefaultDropbearKeysPath() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	if _, err := os.Stat("/etc/dropbear"); err == nil {
		return "/etc/dropbear/authorized_keys"
	}
	return ""
}

// DefaultAuthorizedKeysPath 返回平台特定的默认 authorized_keys 文件路径。
// 在 Windows 上以 SYSTEM 或 Administrator 身份运行时，自动指向 administrators_authorized_keys。
func DefaultAuthorizedKeysPath() (string, error) {
	if runtime.GOOS == "windows" {
		user := os.Getenv("USERNAME")
		if strings.HasSuffix(user, "$") || strings.EqualFold(user, "Administrator") || strings.EqualFold(user, "SYSTEM") || user == "" {
			base := os.Getenv("ProgramData")
			if base == "" {
				base = `C:\ProgramData`
			}
			return filepath.Join(base, "ssh", "administrators_authorized_keys"), nil
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".ssh", "authorized_keys"), nil
}

// AtomicWrite 将数据写入同目录下的临时文件并原子替换至目标路径。
func AtomicWrite(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".authorized_keys-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	ok := false
	defer func() {
		tmp.Close()
		if !ok {
			os.Remove(name)
		}
	}()
	if err := tmp.Chmod(0600); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		if err := applyWindowsACL(name); err != nil {
			return err
		}
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	ok = true
	return nil
}

// ApplyWindowsPrivateACL 在 Windows 上收敛敏感文件访问控制列表（非 Windows 平台为空操作）。
func ApplyWindowsPrivateACL(path string) error {
	return applyWindowsACL(path)
}

func applyWindowsACL(path string) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	user := os.Getenv("USERNAME")
	var cmd *exec.Cmd
	if user == "" || strings.HasSuffix(user, "$") || strings.EqualFold(user, "SYSTEM") || strings.EqualFold(user, "Administrator") {
		cmd = exec.Command("icacls.exe", path, "/inheritance:r", "/grant:r", "SYSTEM:F", "Administrators:F")
	} else {
		cmd = exec.Command("icacls.exe", path, "/inheritance:r", "/grant:r", user+":F", "SYSTEM:F", "Administrators:F")
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("set Windows ACL: %w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}
