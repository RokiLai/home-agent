package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"homeagent/internal/broker"
	"homeagent/internal/command"
	"homeagent/internal/daemon/upgrade"
	"homeagent/internal/upgradeplan"
)

type AckRequest struct {
	CommandID            command.ID      `json:"command_id,omitempty"`
	Protocol             int             `json:"protocol,omitempty"`
	AckMode              string          `json:"ack_mode,omitempty"`
	Module               string          `json:"module"`
	Status               string          `json:"status"`
	AppliedVersion       int64           `json:"applied_version"`
	AppliedHash          string          `json:"applied_hash"`
	ErrorMessage         string          `json:"error_message"`
	AgentVersion         string          `json:"agent_version,omitempty"`
	SSHFingerprint       string          `json:"ssh_fingerprint,omitempty"`
	GitHubVersion        int64           `json:"github_version,omitempty"`
	Result               json.RawMessage `json:"result,omitempty"`
	ErrorCode            string          `json:"error_code,omitempty"`
	Sequence             *uint64         `json:"sequence,omitempty"`
	Phase                string          `json:"phase,omitempty"`
	OccurredAt           *int64          `json:"occurred_at,omitempty"`
	PhaseResult          json.RawMessage `json:"phase_result,omitempty"`
	UpgradeTransactionID string          `json:"upgrade_transaction_id,omitempty"`
}

// 客户端状态 ACK 上报端点：POST /api/v1/devices/{id}/ack
func (s *Server) deviceAck(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	deviceID := r.PathValue("id")
	var req AckRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid JSON request", 400)
		return
	}
	var commandForProjection *command.Command
	if req.CommandID != "" && isBrokerSequenceEventID(deviceID, string(req.CommandID)) {
		if req.Status == "accepted" {
			writeJSON(w, http.StatusOK, map[string]any{"success": true})
			return
		}
		// Non-command broker stream event ACK from an existing agent: skip s.Commands
		// lookup and project module state normally so the agent can confirm & clear its ledger.
	} else if req.CommandID != "" && s.Commands != nil {
		if req.Status != "accepted" && req.Status != "succeeded" && req.Status != "failed" && req.Status != "error" && req.Status != "progress" && req.Status != "synced" && req.Status != "upgraded" {
			http.Error(w, "invalid ACK status", http.StatusBadRequest)
			return
		}
		c, err := s.Commands.Get(req.CommandID)
		if err != nil || c.DeviceID != deviceID {
			http.Error(w, "command not found", http.StatusNotFound)
			return
		}
		expected := commandKindForModule(req.Module)
		githubCompatible := req.Module == "github_credentials" && (c.Kind == command.KindGitHubSync || c.Kind == command.KindGitHubRevoke)
		if expected == "" || (expected != c.Kind && !githubCompatible) {
			http.Error(w, "command kind mismatch", http.StatusConflict)
			return
		}
		if req.Status == "accepted" {
			if _, err = s.Commands.Accept(req.CommandID); err != nil {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"success": true})
			return
		}
		if req.Status == "progress" {
			if req.Module != "upgrade" {
				http.Error(w, "status=progress only allowed for upgrade module", http.StatusBadRequest)
				return
			}
			var seq uint64
			if req.Sequence != nil {
				seq = *req.Sequence
			}
			var occ time.Time
			if req.OccurredAt != nil {
				occ = time.UnixMilli(*req.OccurredAt).UTC()
			} else {
				occ = time.Now().UTC()
			}
			p := command.UpgradeProgress{
				Phase:        req.Phase,
				Sequence:     seq,
				OccurredAt:   occ,
				ErrorMessage: req.ErrorMessage,
			}
			_, _ = s.Commands.UpdateProgress(req.CommandID, p)

			if req.Phase == "commit_ready" {
				var subResult struct {
					FenceDigest string `json:"fence_digest"`
					FactsDigest string `json:"facts_digest"`
					ServerNonce string `json:"server_nonce"`
				}
				if len(req.PhaseResult) > 0 {
					_ = json.Unmarshal(req.PhaseResult, &subResult)
				}
				_, finishErr := s.Commands.Finish(req.CommandID, command.StatusSucceeded, json.RawMessage(`{"status":"converged"}`), "", "")
				if errors.Is(finishErr, command.ErrLateAckAccepted) {
					writeJSON(w, http.StatusAccepted, map[string]any{"success": true, "status": "accepted_for_audit"})
					return
				} else if finishErr != nil {
					http.Error(w, finishErr.Error(), http.StatusConflict)
					return
				}
				s.terminateActiveUpgradePlanForCommand(deviceID, req.CommandID, upgradeplan.StageSucceeded, "")
				conf := &upgrade.UpgradeConfirmation{
					State:         "committed",
					CommandID:     string(req.CommandID),
					FenceRevision: 0,
					FenceDigest:   subResult.FenceDigest,
					FactsDigest:   subResult.FactsDigest,
					ServerNonce:   subResult.ServerNonce,
				}
				writeJSON(w, http.StatusOK, map[string]any{"success": true, "upgrade_confirmation": conf})
				return
			}

			writeJSON(w, http.StatusOK, map[string]any{"success": true})
			return
		}

		status := command.StatusSucceeded
		if req.Status == "failed" || req.Status == "error" {
			status = command.StatusFailed
		}
		result := resultForAck(c.Kind, req, status)
		finished, finishErr := s.Commands.Finish(req.CommandID, status, result, req.ErrorCode, req.ErrorMessage)
		err = finishErr
		if errors.Is(err, command.ErrLateAckAccepted) {
			writeJSON(w, http.StatusAccepted, map[string]any{"success": true, "status": "accepted_for_audit"})
			return
		} else if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		commandForProjection = &finished
		if c.Kind == command.KindUpgrade {
			if status == command.StatusSucceeded {
				s.terminateActiveUpgradePlanForCommand(deviceID, req.CommandID, upgradeplan.StageSucceeded, "")
			} else {
				reason := req.ErrorCode
				if reason == "" {
					reason = req.ErrorMessage
				}
				if reason == "" {
					reason = "upgrade_failed"
				}
				s.terminateActiveUpgradePlanForCommand(deviceID, req.CommandID, upgradeplan.StageFailed, reason)
			}
		}
	}

	var projectionErr error
	switch req.Module {
	case "github_credentials":
		ghStatus := req.Status
		if ghStatus == "succeeded" {
			ghStatus = "synced"
		}
		projectionErr = s.Registry.UpdateGitHubStatus(deviceID, ghStatus, 0, req.SSHFingerprint)
	case "upgrade":
		// upgrade ACK: Do NOT overwrite SSH key sync status (AppliedVersion/AppliedHash).
		// AgentVersion is a runtime fact and is updated only by a subsequent facts report.
		if commandForProjection == nil {
			switch req.Status {
			case "succeeded", "upgraded", "synced":
				s.terminateActiveUpgradePlanForCommand(deviceID, "", upgradeplan.StageSucceeded, "")
			case "failed", "error":
				reason := req.ErrorCode
				if reason == "" {
					reason = req.ErrorMessage
				}
				if reason == "" {
					reason = "upgrade_failed"
				}
				s.terminateActiveUpgradePlanForCommand(deviceID, "", upgradeplan.StageFailed, reason)
			}
		}
		projectionErr = s.Registry.TouchLastSeen(deviceID)
	case "shutdown":
		// shutdown ACK: Do NOT overwrite SSH key sync status.
		projectionErr = s.Registry.TouchLastSeen(deviceID)
	default:
		// Default to handling ssh_keys module (or legacy ACK without explicit module)
		syncStatus := req.Status
		if syncStatus == "succeeded" {
			syncStatus = "synced"
		} else if syncStatus == "error" {
			syncStatus = "failed"
		}
		appliedVersion, appliedHash := req.AppliedVersion, req.AppliedHash
		if syncStatus == "failed" {
			if existing, getErr := s.Registry.Get(deviceID); getErr == nil {
				appliedVersion, appliedHash = existing.AppliedVersion, existing.AppliedHash
			} else {
				appliedVersion, appliedHash = 0, ""
			}
		}
		if err := s.Registry.UpdateSyncStatus(deviceID, syncStatus, appliedVersion, appliedHash, req.ErrorMessage); err != nil {
			statusError(w, err)
			return
		}
		if s.Health != nil {
			go s.Health.EvaluateDevice(context.Background(), deviceID)
		}
	}
	if commandForProjection != nil && commandForProjection.Projection.Status == "pending" {
		if projectionErr != nil {
			_, _ = s.Commands.MarkProjection(req.CommandID, "failed", projectionErr.Error())
		} else {
			_, _ = s.Commands.MarkProjection(req.CommandID, "applied", "")
		}
	}

	if s.Log != nil {
		s.Log.Info("device_ack_received",
			"device_id", deviceID,
			"module", req.Module,
			"status", req.Status,
			"applied_version", req.AppliedVersion,
			"applied_hash", req.AppliedHash,
			"agent_version", req.AgentVersion,
			"ssh_fingerprint", req.SSHFingerprint,
			"error", req.ErrorMessage,
		)
	}

	// Self-healing reconcile: check if client hash matches expected server hash
	if (req.Status == "synced" || req.Status == "succeeded") && req.AppliedHash != "" {
		if req.Module == "ssh_keys" {
			expected, err := s.resolveDeviceKeySyncPayload(deviceID)
			if err == nil && req.AppliedHash != expected.Hash && s.Broker != nil {
				if s.Log != nil {
					s.Log.Warn("device_hash_mismatch_triggering_resync",
						"device_id", deviceID,
						"reported_hash", req.AppliedHash,
						"expected_hash", expected.Hash,
					)
				}
				dataBytes, _ := json.Marshal(expected)
				s.Broker.Publish(deviceID, broker.Event{
					Type: "key_sync",
					Data: string(dataBytes),
				})
			}
		} else if req.Module == "github_credentials" && s.GitHubSyncService != nil && s.GitHubSyncService.IsConnected() {
			expected, err := s.GitHubSyncService.ResolveSyncPayload()
			if err == nil && req.AppliedHash != expected.Hash && s.Broker != nil {
				if s.Log != nil {
					s.Log.Warn("device_github_hash_mismatch_triggering_resync",
						"device_id", deviceID,
						"reported_hash", req.AppliedHash,
						"expected_hash", expected.Hash,
					)
				}
				_ = s.pushGitHubSync(deviceID)
			}
		}
	}

	writeJSON(w, 200, map[string]any{"success": true})
}

func resultForAck(kind command.Kind, req AckRequest, status command.Status) json.RawMessage {
	var value any
	switch kind {
	case command.KindSSHKeys:
		v := struct {
			AppliedVersion int64  `json:"applied_version"`
			AppliedHash    string `json:"applied_hash"`
			KeyCount       int    `json:"key_count"`
		}{AppliedVersion: req.AppliedVersion, AppliedHash: req.AppliedHash}
		decodeStrictResult(req.Result, &v)
		value = v
	case command.KindUpgrade:
		v := struct {
			PreviousVersion  string `json:"previous_version"`
			TargetVersion    string `json:"target_version"`
			BinaryReplaced   bool   `json:"binary_replaced"`
			RestartScheduled bool   `json:"restart_scheduled"`
		}{BinaryReplaced: status == command.StatusSucceeded, RestartScheduled: status == command.StatusSucceeded}
		decodeStrictResult(req.Result, &v)
		value = v
	case command.KindShutdown:
		v := struct {
			OSCommandStarted      bool `json:"os_command_started"`
			ScheduledDelaySeconds int  `json:"scheduled_delay_seconds"`
		}{OSCommandStarted: status == command.StatusSucceeded}
		decodeStrictResult(req.Result, &v)
		value = v
	case command.KindGitHubSync:
		v := struct {
			Version        int64  `json:"version"`
			Hash           string `json:"hash"`
			SSHFingerprint string `json:"ssh_fingerprint"`
		}{req.GitHubVersion, req.AppliedHash, req.SSHFingerprint}
		decodeStrictResult(req.Result, &v)
		value = v
	case command.KindGitHubRevoke:
		v := struct {
			CredentialsRemoved bool `json:"credentials_removed"`
			ConfigRemoved      bool `json:"config_removed"`
		}{status == command.StatusSucceeded, status == command.StatusSucceeded}
		decodeStrictResult(req.Result, &v)
		value = v
	}
	b, _ := json.Marshal(value)
	return b
}

func decodeStrictResult(raw json.RawMessage, dst any) bool {
	if len(raw) == 0 {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(dst) == nil
}

func (s *Server) recoverCommandProjections() {
	items, err := s.Commands.ProjectionPending(1000)
	if err != nil {
		return
	}
	for _, c := range items {
		projectionErr := s.applyCommandProjection(c)
		if projectionErr != nil {
			_, _ = s.Commands.MarkProjection(c.ID, "failed", projectionErr.Error())
		} else {
			_, _ = s.Commands.MarkProjection(c.ID, "applied", "")
		}
	}
}
func (s *Server) applyCommandProjection(c command.Command) error {
	status := "synced"
	if c.Status == command.StatusFailed {
		status = "error"
	}
	switch c.Kind {
	case command.KindSSHKeys:
		var v struct {
			AppliedVersion int64  `json:"applied_version"`
			AppliedHash    string `json:"applied_hash"`
		}
		if err := json.Unmarshal(c.Result, &v); err != nil {
			return err
		}
		return s.Registry.UpdateSyncStatus(c.DeviceID, status, v.AppliedVersion, v.AppliedHash, c.ErrorMessage)
	case command.KindUpgrade, command.KindShutdown:
		return s.Registry.TouchLastSeen(c.DeviceID)
	case command.KindGitHubSync:
		var v struct {
			SSHFingerprint string `json:"ssh_fingerprint"`
		}
		if err := json.Unmarshal(c.Result, &v); err != nil {
			return err
		}
		return s.Registry.UpdateGitHubStatus(c.DeviceID, status, 0, v.SSHFingerprint)
	case command.KindGitHubRevoke:
		return s.Registry.UpdateGitHubStatus(c.DeviceID, status, 0, "")
	}
	return nil
}

func commandKindForModule(module string) command.Kind {
	switch module {
	case "ssh_keys":
		return command.KindSSHKeys
	case "upgrade":
		return command.KindUpgrade
	case "shutdown":
		return command.KindShutdown
	case "github_credentials", "github_credentials_sync":
		return command.KindGitHubSync
	case "github_credentials_revoke":
		return command.KindGitHubRevoke
	}
	return ""
}
