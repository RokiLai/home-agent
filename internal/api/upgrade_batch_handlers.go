package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"homeagent/internal/auth"
	"homeagent/internal/broker"
	"homeagent/internal/command"
	"homeagent/internal/device"
	"homeagent/internal/githubrelease"
	"homeagent/internal/upgradeplan"
	"homeagent/internal/version"
	"homeagent/internal/versionstatus"
)

func (s *Server) upgradeAll(w http.ResponseWriter, r *http.Request) {
	var req UpgradeRequest
	isV2 := r.URL.Path == "/api/v2/devices/upgrade-batch"
	requestedDeviceIDs := []string(nil)
	if isV2 {
		var request struct {
			SnapshotID string   `json:"snapshot_id"`
			DeviceIDs  []string `json:"device_ids"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil || request.SnapshotID == "" || len(request.DeviceIDs) == 0 {
			http.Error(w, `{"error":"invalid_request"}`, http.StatusBadRequest)
			return
		}
		if s.VersionStatus == nil {
			http.Error(w, `{"error":"agent_release_not_available"}`, http.StatusConflict)
			return
		}
		snapshot := s.VersionStatus.Snapshot(githubrelease.ComponentAgent)
		if snapshot.Status != versionstatus.StatusAvailable || snapshot.SnapshotID != request.SnapshotID {
			http.Error(w, `{"error":"snapshot_expired_or_unknown"}`, http.StatusConflict)
			return
		}
		req.TargetVersion = snapshot.LatestVersion
		req.SnapshotID = request.SnapshotID
		requestedDeviceIDs = request.DeviceIDs
	} else if r.Body != nil && r.ContentLength > 0 {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		_ = dec.Decode(&req)
	}

	actor := auth.GetActorFromContext(r.Context())
	isOwner := actor == nil || actor.Role == auth.RoleOwner
	userID := ""
	if actor != nil {
		userID = actor.UserID
	}
	devices := s.Registry.FilterDevicesForUser(userID, isOwner)
	if !isOwner && actor != nil {
		permitted := make([]device.Device, 0, len(devices))
		for _, d := range devices {
			if s.Registry.HasDevicePermission(actor.UserID, d.ID, auth.PermDevicesUpgrade) {
				permitted = append(permitted, d)
			}
		}
		devices = permitted
	}
	if isV2 {
		visible := make(map[string]device.Device, len(devices))
		for _, d := range devices {
			visible[d.ID] = d
		}
		selected := make([]device.Device, 0, len(requestedDeviceIDs))
		seen := make(map[string]bool, len(requestedDeviceIDs))
		for _, id := range requestedDeviceIDs {
			if seen[id] {
				http.Error(w, `{"error":"duplicate_device_id"}`, http.StatusBadRequest)
				return
			}
			seen[id] = true
			d, ok := visible[id]
			if !ok {
				http.Error(w, `{"error":"device_not_found_or_forbidden"}`, http.StatusBadRequest)
				return
			}
			selected = append(selected, d)
		}
		devices = selected
	}
	targetVer := strings.TrimSpace(req.TargetVersion)
	if targetVer == "" {
		targetVer = strings.TrimSpace(req.Version)
	}
	if targetVer == "" {
		targetVer = version.GetAgent()
	}

	var triggered []string
	commands := make([]command.Command, 0)
	type deviceResult struct {
		TargetVersion string `json:"target_version,omitempty"`
		DeviceID      string `json:"device_id"`
		Status        string `json:"status"`
		Result        string `json:"result,omitempty"`
		Reason        string `json:"reason,omitempty"`
		ReasonCode    string `json:"reason_code,omitempty"`
		Message       string `json:"message,omitempty"`
		CommandID     string `json:"command_id,omitempty"`
		PlanID        string `json:"plan_id,omitempty"`
	}
	deviceResults := make([]deviceResult, 0, len(devices))
	skippedCount := 0
	failedCount := 0
	idemKey := r.Header.Get("Idempotency-Key")
	actorObj := command.Actor{Type: "anonymous", ID: "anonymous"}
	if actor != nil {
		actorObj = command.Actor{Type: "user", ID: actor.UserID, DisplayName: actor.Username}
	}
	for _, d := range devices {
		if s.Broker == nil {
			failedCount++
			deviceResults = append(deviceResults, deviceResult{DeviceID: d.ID, Status: "failed", Result: "failed", Reason: "broker_unavailable", ReasonCode: "broker_unavailable"})
			continue
		}
		if isV2 && (s.Commands == nil || s.UpgradePlans == nil) {
			failedCount++
			deviceResults = append(deviceResults, deviceResult{DeviceID: d.ID, Status: "failed", Result: "failed", Reason: "upgrade_service_unavailable", ReasonCode: "upgrade_service_unavailable"})
			continue
		}
		if !s.Broker.IsConnected(d.ID) {
			skippedCount++
			deviceResults = append(deviceResults, deviceResult{DeviceID: d.ID, Status: "skipped", Result: "skipped", Reason: "device_offline", ReasonCode: "device_offline"})
			continue
		}
		payload, err := s.ResolveUpgradePayload(d, req, r)
		if err != nil {
			failedCount++
			deviceResults = append(deviceResults, deviceResult{DeviceID: d.ID, Status: "failed", Result: "failed", Reason: "artifact_unavailable", ReasonCode: "artifact_unavailable", Message: err.Error()})
			continue
		}
		var plan *upgradeplan.UpgradePlan
		planCreated := false
		planID := ""
		if isV2 && s.UpgradePlans != nil {
			reqDigestSum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%v", payload.TargetVersion, payload.URL, payload.SHA256, payload.Force)))
			reqDigest := hex.EncodeToString(reqDigestSum[:])
			p, created, planErr := s.UpgradePlans.CreatePlan(upgradeplan.CreatePlanRequest{
				DeviceID:       d.ID,
				RequestedBy:    actorObj,
				IdempotencyKey: idemKey,
				TargetVersion:  payload.TargetVersion,
				Snapshot: upgradeplan.PlanSnapshot{
					TargetVersion: payload.TargetVersion,
					ReleaseID:     payload.ReleaseID,
					ReleaseTag:    payload.ReleaseTag,
					AssetID:       payload.AssetID,
					TargetURL:     payload.URL,
					TargetSHA256:  payload.SHA256,
					RequestDigest: reqDigest,
				},
			})
			if planErr != nil {
				reason := "upgrade_in_progress"
				if errors.Is(planErr, upgradeplan.ErrIdempotencyConflict) {
					reason = "idempotency_conflict"
				}
				failedCount++
				deviceResults = append(deviceResults, deviceResult{DeviceID: d.ID, Status: "failed", Result: "failed", Reason: reason, ReasonCode: reason, Message: planErr.Error()})
				continue
			}
			plan = p
			planCreated = created
			planID = p.PlanID
		}
		dataBytes, _ := json.Marshal(payload)
		var cmd command.Command
		replayed := false
		if s.Commands != nil {
			cmd, dataBytes, err = s.prepareCommand(r, command.KindUpgrade, d.ID, payload, s.commandTimeout(command.KindUpgrade, 10*time.Minute))
			if err != nil {
				if plan != nil && planCreated {
					_, _ = s.UpgradePlans.TransitionStage(plan.PlanID, plan.Revision, upgradeplan.StageFailed, "command_rejected")
				}
				failedCount++
				deviceResults = append(deviceResults, deviceResult{DeviceID: d.ID, Status: "failed", Result: "failed", Reason: "command_rejected", ReasonCode: "command_rejected", Message: err.Error(), PlanID: planID})
				continue
			}
			replayed = dataBytes == nil
			commands = append(commands, cmd)
		}
		if replayed {
			plan = s.reconcileReplayedUpgradePlan(plan, cmd)
			if cmd.Status == command.StatusCanceled || cmd.Status == command.StatusFailed || cmd.Status == command.StatusTimedOut || cmd.Status == command.StatusInterrupted {
				reason := cmd.ErrorCode
				if reason == "" {
					reason = string(cmd.Status)
				}
				failedCount++
				deviceResults = append(deviceResults, deviceResult{DeviceID: d.ID, Status: "failed", Result: "failed", Reason: reason, ReasonCode: reason, CommandID: string(cmd.ID), PlanID: planID})
				continue
			}
			triggered = append(triggered, d.ID)
			deviceResults = append(deviceResults, deviceResult{DeviceID: d.ID, TargetVersion: payload.TargetVersion, Status: "dispatched", Result: "dispatched", CommandID: string(cmd.ID), PlanID: planID})
			continue
		}
		if s.Commands != nil && plan != nil && cmd.ID != "" {
			if bound, bErr := s.UpgradePlans.BindCommand(plan.PlanID, plan.Revision, string(cmd.ID)); bErr == nil {
				plan = bound
			}
		}
		count := 0
		if dataBytes != nil {
			count = s.Broker.Publish(d.ID, broker.Event{Type: "upgrade", Data: string(dataBytes), ID: string(cmd.ID)})
			if s.Commands != nil {
				cmd, _ = s.finishDispatch(cmd, count)
				commands[len(commands)-1] = cmd
			}
		}
		if count == 0 {
			if s.Commands != nil && cmd.ID != "" {
				if cancelled, cErr := s.Commands.Cancel(cmd.ID); cErr == nil {
					commands[len(commands)-1] = cancelled
				}
			}
			if plan != nil {
				if _, tErr := s.UpgradePlans.TransitionStage(plan.PlanID, plan.Revision, upgradeplan.StageFailed, "no_active_listener"); tErr != nil {
					if fresh, getErr := s.UpgradePlans.GetPlan(planID); getErr == nil {
						_, _ = s.UpgradePlans.TransitionStage(planID, fresh.Revision, upgradeplan.StageFailed, "no_active_listener")
					}
				}
			}
			failedCount++
			deviceResults = append(deviceResults, deviceResult{DeviceID: d.ID, Status: "failed", Result: "failed", Reason: "no_active_listener", ReasonCode: "no_active_listener", PlanID: planID})
			continue
		}
		triggered = append(triggered, d.ID)
		deviceResults = append(deviceResults, deviceResult{DeviceID: d.ID, TargetVersion: payload.TargetVersion, Status: "dispatched", Result: "dispatched", CommandID: string(cmd.ID), PlanID: planID})
	}

	if triggered == nil {
		triggered = []string{}
	}

	if s.Log != nil {
		s.Log.Info("upgrade_all_dispatched",
			"target_version", targetVer,
			"count", len(triggered),
		)
	}

	overallStatus := "all_dispatched"
	if len(triggered) == 0 {
		overallStatus = "none_dispatched"
	} else if skippedCount > 0 || failedCount > 0 {
		overallStatus = "partial"
	}
	statusCode := http.StatusOK
	if isV2 {
		statusCode = http.StatusAccepted
		if len(triggered) == 0 {
			statusCode = http.StatusConflict
		}
	}
	writeJSON(w, statusCode, map[string]any{
		"target_version":   targetVer,
		"triggered":        triggered,
		"total":            len(triggered),
		"dispatched_count": len(triggered),
		"skipped_count":    skippedCount,
		"failed_count":     failedCount,
		"device_results":   deviceResults,
		"overall_status":   overallStatus,
		"status":           "ok",
		"commands":         commands,
	})
}

// SSE streaming endpoint: GET /api/v1/devices/{id}/events

func (s *Server) reconcileReplayedUpgradePlan(plan *upgradeplan.UpgradePlan, cmd command.Command) *upgradeplan.UpgradePlan {
	if s.UpgradePlans == nil || plan == nil || cmd.ID == "" {
		return plan
	}
	if !plan.Stage.Terminal() && !plan.MatchesCommand(string(cmd.ID)) {
		if bound, err := s.UpgradePlans.BindCommand(plan.PlanID, plan.Revision, string(cmd.ID)); err == nil {
			plan = bound
		}
	}
	if plan.Stage.Terminal() || !cmd.Terminal() {
		return plan
	}
	switch cmd.Status {
	case command.StatusSucceeded, command.StatusLegacyUntracked:
		if updated, err := s.UpgradePlans.TransitionStage(plan.PlanID, plan.Revision, upgradeplan.StageSucceeded, ""); err == nil {
			plan = updated
		}
	case command.StatusCanceled:
		if updated, err := s.UpgradePlans.CancelPlan(plan.PlanID); err == nil {
			plan = updated
		}
	default:
		reason := cmd.ErrorCode
		if reason == "" {
			reason = string(cmd.Status)
		}
		if updated, err := s.UpgradePlans.TransitionStage(plan.PlanID, plan.Revision, upgradeplan.StageFailed, reason); err == nil {
			plan = updated
		}
	}
	return plan
}

func (s *Server) terminateActiveUpgradePlanForCommand(deviceID string, cmdID command.ID, stage upgradeplan.PlanStage, reason string) {
	if s.UpgradePlans == nil || deviceID == "" {
		return
	}
	for attempt := 0; attempt < 3; attempt++ {
		activePlan, err := s.UpgradePlans.GetActivePlanByDevice(deviceID)
		if err != nil {
			return
		}
		if cmdID != "" {
			if !activePlan.MatchesCommand(string(cmdID)) {
				return
			}
		} else if activePlan.HasBoundCommand() {
			if !s.planMatchesLegacyCommand(activePlan) {
				return
			}
		}
		if stage == upgradeplan.StageCanceled {
			_, err = s.UpgradePlans.CancelPlan(activePlan.PlanID)
		} else {
			_, err = s.UpgradePlans.TransitionStage(activePlan.PlanID, activePlan.Revision, stage, reason)
		}
		if err == nil || errors.Is(err, upgradeplan.ErrInvalidPlanTransition) || errors.Is(err, upgradeplan.ErrPlanNotFound) {
			return
		}
		if !errors.Is(err, upgradeplan.ErrPlanConflict) {
			return
		}
	}
}

func (s *Server) planMatchesLegacyCommand(plan *upgradeplan.UpgradePlan) bool {
	if s.Commands == nil || plan == nil {
		return false
	}
	for _, ptr := range []*string{plan.TargetCommandID, plan.BridgeCommandID} {
		if ptr == nil || *ptr == "" {
			continue
		}
		c, err := s.Commands.Get(command.ID(*ptr))
		if err == nil && c.Status == command.StatusLegacyUntracked {
			return true
		}
	}
	return false
}

// Pull keys fallback endpoint: GET /api/v1/devices/{id}/keys
