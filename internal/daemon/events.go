package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"homeagent/internal/githubsync"
	"homeagent/internal/sshsync"
)

func (d *Daemon) handleEvent(ctx context.Context, eventType, data string) {
	d.log.Debug("sse_event_received", "type", eventType, "data_length", len(data))
	if commandID, ok := ctx.Value(commandIDContextKey{}).(string); ok && commandID != "" && eventType != "ping" {
		record, execute, err := d.ledger.begin(commandID, eventType, data)
		if err != nil {
			d.log.Error("command_ledger_persist_failed", "command_id", commandID, "error", err)
			return
		}
		if !execute && record.Stage == "side_effect_started" {
			if eventType == "shutdown" {
				_ = d.sendAck(ctx, "shutdown", "failed", 0, "", "outcome_uncertain")
				return
			}
			if err = d.ledger.resetPrepared(commandID); err != nil {
				return
			}
			execute = true
		}
		if !execute && record.Stage != "prepared" {
			if record.Stage == "result_committed" && len(record.Ack) > 0 {
				_ = d.postAck(ctx, record.Ack)
			}
			d.log.Info("duplicate_command_suppressed", "command_id", commandID, "stage", record.Stage)
			return
		}
	}

	switch eventType {
	case "key_sync":
		var payload sshsync.KeySyncPayload
		if err := json.Unmarshal([]byte(data), &payload); err != nil {
			d.log.Error("failed_to_unmarshal_key_sync_payload", "error", err, "data", data)
			_ = d.sendAck(ctx, "ssh_keys", "error", 0, "", fmt.Sprintf("invalid payload: %v", err))
			return
		}
		if !d.startCommand(ctx) {
			return
		}
		d.sendAccepted(ctx, "ssh_keys")

		// Apply keys with local retry
		err := d.applyKeysWithRetry(ctx, payload.Keys)
		if err != nil {
			d.log.Error("failed_to_apply_keys", "error", err, "version", payload.Version)
			_ = d.sendAck(ctx, "ssh_keys", "error", 0, "", err.Error())
			return
		}

		d.log.Info("keys_synced_successfully", "version", payload.Version, "key_count", len(payload.Keys), "hash", payload.Hash)
		_ = d.sendAckResult(ctx, "ssh_keys", "synced", payload.Version, payload.Hash, "", map[string]any{"applied_version": payload.Version, "applied_hash": payload.Hash, "key_count": len(payload.Keys)})

	case "upgrade":
		var payload UpgradePayload
		if err := json.Unmarshal([]byte(data), &payload); err != nil {
			d.log.Error("failed_to_unmarshal_upgrade_payload", "error", err, "data", data)
			_ = d.sendAck(ctx, "upgrade", "error", 0, "", fmt.Sprintf("invalid payload: %v", err))
			return
		}
		if !d.startCommand(ctx) {
			return
		}
		d.sendAccepted(ctx, "upgrade")
		targetVer := payload.TargetVersion
		if targetVer == "" {
			targetVer = payload.Version
		}
		downloadURL := d.resolveDownloadURL(payload.URL)
		d.log.Info("upgrade_instruction_received", "target_version", targetVer, "url", downloadURL, "original_url", payload.URL, "force", payload.Force)

		cmdID, _ := ctx.Value(commandIDContextKey{}).(string)
		opts := UpgradeOptions{
			OpenWrtPackageArch: payload.OpenWrtPackageArch,

			CommandID:       cmdID,
			TargetVersion:   targetVer,
			URL:             downloadURL,
			SHA256:          payload.SHA256,
			Force:           payload.Force,
			HTTPClient:      d.cfg.HTTPClient,
			RestartCallback: nil,
			Logger:          d.log,
		}
		if payload.OpenWrtPackageArch != "" && len(os.Args) > 2 {
			opts.OpenWrtProbeArgs = os.Args[2:]
		}
		result, err := PerformSelfUpgrade(ctx, opts)
		if err != nil {
			d.log.Error("self_upgrade_failed", "command_id", cmdID, "error", err, "target_version", targetVer)
			_ = d.sendAck(ctx, "upgrade", "error", 0, "", fmt.Sprintf("upgrade failed: %v", err))
			return
		}
		if !result.Updated {
			d.log.Info("self_upgrade_skipped", "command_id", cmdID, "message", result.Message, "total_ms", result.Timing.TotalDurationMs)
			_ = d.sendAckResult(ctx, "upgrade", "synced", 0, "", result.Message, map[string]any{
				"previous_version":  result.PreviousVersion,
				"target_version":    result.TargetVersion,
				"binary_replaced":   false,
				"restart_scheduled": false,
				"timing":            result.Timing,
			})
			return
		}
		d.log.Info("self_upgrade_successful", "command_id", cmdID, "previous", result.PreviousVersion, "target", result.TargetVersion, "total_ms", result.Timing.TotalDurationMs)
		_ = d.sendAckResult(ctx, "upgrade", "upgraded", 0, "", fmt.Sprintf("upgraded from %s to %s", result.PreviousVersion, result.TargetVersion), map[string]any{
			"previous_version":  result.PreviousVersion,
			"target_version":    result.TargetVersion,
			"binary_replaced":   true,
			"restart_scheduled": true,
			"timing":            result.Timing,
		})
		if d.cfg.RestartCallback != nil {
			go func() {
				time.Sleep(500 * time.Millisecond)
				_ = d.cfg.RestartCallback()
			}()
		} else {
			go func() {
				time.Sleep(500 * time.Millisecond)
				d.log.Info("agent_process_exiting_for_restart")
				os.Exit(0)
			}()
		}

	case "github_credentials_sync":
		var payload githubsync.SyncPayload
		if err := json.Unmarshal([]byte(data), &payload); err != nil {
			d.log.Error("failed_to_unmarshal_github_sync_payload", "error", err, "data", data)
			_ = d.sendAck(ctx, "github_credentials", "error", 0, "", fmt.Sprintf("invalid payload: %v", err))
			return
		}
		if !d.startCommand(ctx) {
			return
		}
		d.sendAccepted(ctx, "github_credentials")
		d.handleGitHubSync(ctx, payload)

	case "github_credentials_revoke":
		var payload githubsync.RevokePayload
		if err := json.Unmarshal([]byte(data), &payload); err != nil {
			d.log.Error("failed_to_unmarshal_github_revoke_payload", "error", err, "data", data)
			_ = d.sendAck(ctx, "github_credentials", "error", 0, "", fmt.Sprintf("invalid payload: %v", err))
			return
		}
		if !d.startCommand(ctx) {
			return
		}
		d.sendAccepted(ctx, "github_credentials")
		d.handleGitHubRevoke(ctx, payload)

	case "shutdown":
		var payload ShutdownPayload
		if data != "" {
			if err := json.Unmarshal([]byte(data), &payload); err != nil {
				d.log.Warn("invalid_shutdown_payload_using_default", "error", err, "data", data)
			}
		}
		if !d.startCommand(ctx) {
			return
		}
		d.sendAccepted(ctx, "shutdown")
		d.log.Info("shutdown_instruction_received", "reason", payload.Reason, "delay_seconds", payload.DelaySeconds, "force", payload.Force)
		ScheduleShutdownWithResult(ctx, payload, d.log, d.cfg.ShutdownRunner, func(err error) {
			if err != nil {
				_ = d.sendAck(ctx, "shutdown", "failed", 0, "", err.Error())
				return
			}
			_ = d.sendAckResult(ctx, "shutdown", "succeeded", 0, "", "", map[string]any{"os_command_started": true, "scheduled_delay_seconds": payload.DelaySeconds})
		})

	case "ping":
		d.log.Debug("ping_received", "timestamp", data)
	default:
		d.log.Warn("unhandled_event_type", "type", eventType)
	}
}

func (d *Daemon) recoverInterruptedCommands(ctx context.Context) {
	for _, record := range d.ledger.interrupted() {
		eventCtx := context.WithValue(ctx, commandIDContextKey{}, record.CommandID)
		if record.Kind == "shutdown" {
			_ = d.sendAck(eventCtx, "shutdown", "failed", 0, "", "outcome_uncertain")
			continue
		}
		d.handleEvent(eventCtx, record.Kind, string(record.Payload))
	}
}

func (d *Daemon) handleGitHubSync(ctx context.Context, payload githubsync.SyncPayload) {
	d.log.Info("github_credentials_sync_received", "version", payload.Version, "user", payload.GHConfig.User)

	// 1. Ensure local Ed25519 SSH key
	pubStr, fp, _, err := githubsync.EnsureEd25519KeyPair(d.cfg.GitHubKeyPath, fmt.Sprintf("homeagent-%s", d.cfg.DeviceID))
	if err != nil {
		d.log.Error("failed_to_ensure_github_ssh_key", "error", err)
		_ = d.sendAck(ctx, "github_credentials", "error", payload.Version, payload.Hash, fmt.Sprintf("generate ssh key failed: %v", err))
		return
	}

	// 2. Report public key to server
	if err := d.reportGitHubSSHKey(ctx, pubStr, fp); err != nil {
		d.log.Error("failed_to_report_github_ssh_key", "error", err)
		_ = d.sendAckWithFingerprint(ctx, "github_credentials", "error", payload.Version, payload.Hash, fp, fmt.Sprintf("report ssh key failed: %v", err))
		return
	}

	// 3. Atomically configure ~/.config/gh/hosts.yml
	if err := githubsync.ApplyGHHostsFile(d.cfg.GHHostsPath, payload.GHConfig.Host, payload.GHConfig.User, payload.GHConfig.OAuthToken, payload.GHConfig.GitProtocol); err != nil {
		d.log.Error("failed_to_apply_gh_hosts", "error", err)
		_ = d.sendAckWithFingerprint(ctx, "github_credentials", "error", payload.Version, payload.Hash, fp, fmt.Sprintf("apply gh hosts failed: %v", err))
		return
	}

	// 4. Atomically configure ~/.ssh/config managed block
	if err := githubsync.ApplySSHConfigFile(d.cfg.SSHConfigPath, d.cfg.GitHubKeyPath); err != nil {
		d.log.Error("failed_to_apply_ssh_config", "error", err)
		_ = d.sendAckWithFingerprint(ctx, "github_credentials", "error", payload.Version, payload.Hash, fp, fmt.Sprintf("apply ssh config failed: %v", err))
		return
	}

	d.log.Info("github_credentials_applied_successfully", "version", payload.Version, "user", payload.GHConfig.User, "fingerprint", fp)
	_ = d.sendAckWithFingerprintResult(ctx, "github_credentials", "synced", payload.Version, payload.Hash, fp, "", map[string]any{"version": payload.Version, "hash": payload.Hash, "ssh_fingerprint": fp})
}

func (d *Daemon) handleGitHubRevoke(ctx context.Context, payload githubsync.RevokePayload) {
	d.log.Info("github_credentials_revoke_received", "reason", payload.Reason)

	err := errors.Join(githubsync.RemoveEd25519KeyPair(d.cfg.GitHubKeyPath), githubsync.CleanGHHostsFile(d.cfg.GHHostsPath, "github.com"), githubsync.CleanSSHConfigFile(d.cfg.SSHConfigPath))
	if err != nil {
		d.log.Error("github_credentials_cleanup_failed", "error", err)
		_ = d.sendAck(ctx, "github_credentials", "failed", 0, "", err.Error())
		return
	}

	d.log.Info("github_credentials_cleaned_successfully", "reason", payload.Reason)
	_ = d.sendAckResult(ctx, "github_credentials", "revoked", 0, "", "", map[string]any{"credentials_removed": true, "config_removed": true})
}

func (d *Daemon) reportGitHubSSHKey(ctx context.Context, pubKey, fingerprint string) error {
	endpoint := fmt.Sprintf("%s/api/v1/devices/%s/github/ssh-key", d.GetActiveServerURL(), d.cfg.DeviceID)
	reqBody := githubsync.RegisterSSHKeyRequest{
		PublicKey:   pubKey,
		Fingerprint: fingerprint,
	}
	bodyBytes, err := json.Marshal(reqBody)
	if err != nil {
		return err
	}

	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, "POST", endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+d.cfg.Token)
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("server returned %d: %s", resp.StatusCode, bytes.TrimSpace(body))
	}
	return nil
}

func (d *Daemon) resolveDownloadURL(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	active := d.GetActiveServerURL()
	if active == "" {
		return rawURL
	}
	activeParsed, err := url.Parse(active)
	if err != nil {
		return rawURL
	}
	if strings.HasPrefix(rawURL, "/") {
		return activeParsed.Scheme + "://" + activeParsed.Host + rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	// 如果下发的 URL 主机名为 127.0.0.1 或 localhost，而客户端连接的实际服务端非 loopback，则自动替换为当前活跃服务端的 Host
	if (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost") && activeParsed.Hostname() != "127.0.0.1" && activeParsed.Hostname() != "localhost" {
		u.Host = activeParsed.Host
		u.Scheme = activeParsed.Scheme
		return u.String()
	}
	return rawURL
}
