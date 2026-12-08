package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"homeagent/internal/auth"
	"homeagent/internal/broker"
	"homeagent/internal/command"
	"homeagent/internal/device"
	"homeagent/internal/githubrelease"
	"homeagent/internal/openwrtagent"
	"homeagent/internal/upgradeplan"
	"homeagent/internal/version"
	"homeagent/internal/versionstatus"
)

type UpgradeRequest struct {
	TargetVersion string `json:"target_version,omitempty"`
	Version       string `json:"version,omitempty"`
	URL           string `json:"url,omitempty"`
	SHA256        string `json:"sha256,omitempty"`
	Force         bool   `json:"force,omitempty"`
	Source        string `json:"source,omitempty"`
	SnapshotID    string `json:"-"`
}

// UpgradePayload 表示通过 SSE 下发给 Agent 的 upgrade 事件载荷。
type UpgradePayload struct {
	OpenWrtBridge      bool   `json:"openwrt_bridge,omitempty"`
	OpenWrtPackageArch string `json:"openwrt_package_arch,omitempty"`
	Version            string `json:"version,omitempty"`
	TargetVersion      string `json:"target_version,omitempty"`
	ReleaseID          int64  `json:"release_id,omitempty"`
	ReleaseTag         string `json:"release_tag,omitempty"`
	AssetID            int64  `json:"asset_id,omitempty"`
	URL                string `json:"url"`
	SHA256             string `json:"sha256,omitempty"`
	Force              bool   `json:"force,omitempty"`
}

// ResolveUpgradePayload 根据目标设备的操作系统和 CPU 架构解析并填充可执行文件下载 URL、目标版本号与 SHA256 校验和。
func (s *Server) ResolveUpgradePayload(d device.Device, req UpgradeRequest, r *http.Request) (UpgradePayload, error) {
	if d.OpenWrt.PackageArch != "" {
		return s.resolveOpenWrtUpgrade(d, req, r)
	}
	var frozen versionstatus.Snapshot
	if req.SnapshotID != "" && s.VersionStatus != nil {
		frozen = s.VersionStatus.Snapshot(githubrelease.ComponentAgent)
		if frozen.Status != versionstatus.StatusAvailable || frozen.SnapshotID != req.SnapshotID {
			return UpgradePayload{}, fmt.Errorf("agent release snapshot expired or unknown")
		}
	}

	targetVer := strings.TrimSpace(req.TargetVersion)
	if targetVer == "" {
		targetVer = strings.TrimSpace(req.Version)
	}
	if targetVer == "" {
		if s.VersionStatus != nil {
			frozen = s.VersionStatus.Snapshot(githubrelease.ComponentAgent)
			if frozen.Status != versionstatus.StatusAvailable || frozen.LatestVersion == "" {
				return UpgradePayload{}, fmt.Errorf("agent release snapshot is not available")
			}
			targetVer = frozen.LatestVersion
		} else {
			targetVer = version.GetAgent()
		}
	}

	source := strings.ToLower(strings.TrimSpace(req.Source))
	if source == "" {
		source = strings.ToLower(strings.TrimSpace(s.UpgradeSource))
	}
	if source == "" {
		source = "auto"
	}

	url := strings.TrimSpace(req.URL)
	sha := strings.ToLower(strings.TrimSpace(req.SHA256))

	if url == "" || sha == "" {
		osName := strings.ToLower(strings.TrimSpace(d.OS))
		archName := strings.ToLower(strings.TrimSpace(d.Arch))
		if osName == "" {
			osName = "linux"
		}
		if archName == "" {
			archName = "amd64"
		}

		binaryName := fmt.Sprintf("homeagent-agent-%s-%s", osName, archName)
		if osName == "windows" {
			binaryName = fmt.Sprintf("homeagent-agent-windows-%s.exe", archName)
		}
		if frozen.LatestVersion != "" {
			for _, asset := range frozen.Assets {
				if asset.Name == binaryName {
					frozen.Assets = []githubrelease.Asset{asset}
					break
				}
			}
			if len(frozen.Assets) != 1 || frozen.Assets[0].Name != binaryName {
				return UpgradePayload{}, fmt.Errorf("agent asset %s is unavailable in frozen release", binaryName)
			}
		}

		// 1. Try local candidate files if source is "local" or "auto"
		if source == "local" || source == "auto" {
			var binaryPath string
			candidates := []string{}
			if s.DownloadsDir != "" {
				candidates = append(candidates, filepath.Join(s.DownloadsDir, binaryName))
			}
			candidates = append(candidates,
				filepath.Join("dist", binaryName),
				filepath.Join("bin", binaryName),
			)

			for _, cand := range candidates {
				if info, err := os.Stat(cand); err == nil && !info.IsDir() {
					binaryPath = cand
					break
				}
			}

			if binaryPath != "" {
				if sha == "" {
					b, err := os.ReadFile(binaryPath)
					if err == nil {
						sum := sha256.Sum256(b)
						sha = hex.EncodeToString(sum[:])
					}
				}
				if url == "" && r != nil {
					scheme := "http"
					if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
						scheme = "https"
					}
					host := resolveServerHost(r)
					url = fmt.Sprintf("%s://%s/downloads/%s", scheme, host, binaryName)
				}
			}
		}

		// 2. If still unpopulated and source is "github" or "auto", resolve from GitHub Releases
		if (url == "" || sha == "") && source != "local" {
			ghClient := s.GitHubReleaseClient
			if ghClient == nil {
				ghClient = githubrelease.NewClient(githubrelease.Config{
					Repo:         s.GitHubRepo,
					MirrorPrefix: s.GitHubMirrorPrefix,
				})
			}
			releaseTag := "agent-" + targetVer
			if url == "" {
				url = ghClient.BuildAssetDownloadURL(releaseTag, binaryName)
			}
			if sha == "" {
				ctx := context.Background()
				if r != nil {
					ctx = r.Context()
				}
				var err error
				sha, err = ghClient.FetchAssetSHA256(ctx, releaseTag, binaryName)
				if err != nil {
					return UpgradePayload{}, fmt.Errorf("failed to fetch sha256 for %s (%s) from github: %w", binaryName, targetVer, err)
				}
			}
		}
	}

	if url == "" {
		return UpgradePayload{}, fmt.Errorf("could not determine download URL for device %s (%s/%s)", d.ID, d.OS, d.Arch)
	}

	bridgeVersion := openwrtagent.BridgeVersion(d.OS, d.Arch)
	return UpgradePayload{
		OpenWrtBridge: bridgeVersion != "" &&
			d.UpgradeSecurityMode != "v2_locked" && req.URL == "" && req.SHA256 == "" &&
			(req.TargetVersion == "" && req.Version == "" || req.SnapshotID != "") &&
			githubrelease.CompareVersions(targetVer, bridgeVersion) >= 0,
		TargetVersion: targetVer,
		Version:       targetVer,
		ReleaseID:     frozen.ReleaseID,
		ReleaseTag:    frozen.Tag,
		AssetID: func() int64 {
			if len(frozen.Assets) == 1 {
				return frozen.Assets[0].ID
			}
			return 0
		}(),
		URL:    url,
		SHA256: sha,
		Force:  req.Force,
	}, nil
}

func (s *Server) upgradeDevice(w http.ResponseWriter, r *http.Request) {
	deviceID := r.PathValue("id")
	if deviceID == "all" {
		s.upgradeAll(w, r)
		return
	}

	d, err := s.Registry.Get(deviceID)
	if err != nil {
		statusError(w, err)
		return
	}

	if d.UpgradeSecurityMode == "v2_locked" && !s.MacOSAppUpgradeV2Enabled {
		http.Error(w, "v2_upgrade_temporarily_unavailable", http.StatusBadRequest)
		return
	}

	var req UpgradeRequest
	if r.Body != nil && r.ContentLength > 0 {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		_ = dec.Decode(&req)
	}

	payload, err := s.ResolveUpgradePayload(d, req, r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	var plan *upgradeplan.UpgradePlan
	planCreated := false
	if s.UpgradePlans != nil {
		idemKey := r.Header.Get("Idempotency-Key")
		actor := auth.GetActorFromContext(r.Context())
		actorObj := command.Actor{Type: "anonymous", ID: "anonymous"}
		if actor != nil {
			actorObj = command.Actor{Type: "user", ID: actor.UserID, DisplayName: actor.Username}
		}

		reqDigestSum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%v", payload.TargetVersion, payload.URL, payload.SHA256, payload.Force)))
		reqDigest := hex.EncodeToString(reqDigestSum[:])

		var bridgeVerPtr *string
		if len(d.ControlProtocols) < 2 {
			bv := payload.TargetVersion
			bridgeVerPtr = &bv
		}

		p, created, pErr := s.UpgradePlans.CreatePlan(upgradeplan.CreatePlanRequest{
			DeviceID:       deviceID,
			RequestedBy:    actorObj,
			IdempotencyKey: idemKey,
			TargetVersion:  payload.TargetVersion,
			BridgeVersion:  bridgeVerPtr,
			Snapshot: upgradeplan.PlanSnapshot{
				TargetVersion:       payload.TargetVersion,
				ReleaseID:           payload.ReleaseID,
				ReleaseTag:          payload.ReleaseTag,
				AssetID:             payload.AssetID,
				TargetURL:           payload.URL,
				TargetSHA256:        payload.SHA256,
				InitialSecurityMode: d.UpgradeSecurityMode,
				InitialProtocols:    d.ControlProtocols,
				RequestDigest:       reqDigest,
			},
		})
		if errors.Is(pErr, upgradeplan.ErrIdempotencyConflict) {
			http.Error(w, "idempotency conflict on upgrade plan", http.StatusConflict)
			return
		} else if errors.Is(pErr, upgradeplan.ErrPlanInProgress) {
			http.Error(w, "upgrade plan already in progress for device", http.StatusConflict)
			return
		}
		plan = p
		planCreated = created
	}

	listeners := 0
	var cmd command.Command
	if s.Broker == nil {
		if plan != nil && planCreated {
			if updated, tErr := s.UpgradePlans.TransitionStage(plan.PlanID, plan.Revision, upgradeplan.StageFailed, "broker_unavailable"); tErr == nil {
				plan = updated
			}
		}
	} else {
		var dataBytes []byte
		if s.Commands != nil {
			cmd, dataBytes, err = s.prepareCommand(r, command.KindUpgrade, deviceID, payload, s.commandTimeout(command.KindUpgrade, 10*time.Minute))
			if err != nil {
				if plan != nil && planCreated {
					_, _ = s.UpgradePlans.TransitionStage(plan.PlanID, plan.Revision, upgradeplan.StageFailed, "command_rejected")
				}
				commandHTTPError(w, err)
				return
			}
		} else {
			dataBytes, _ = json.Marshal(payload)
		}
		if dataBytes == nil {
			plan = s.reconcileReplayedUpgradePlan(plan, cmd)
		} else {
			if s.Commands != nil && plan != nil && cmd.ID != "" {
				if bound, bErr := s.UpgradePlans.BindCommand(plan.PlanID, plan.Revision, string(cmd.ID)); bErr == nil {
					plan = bound
				}
			}
			listeners = s.Broker.Publish(deviceID, broker.Event{Type: "upgrade", Data: string(dataBytes), ID: string(cmd.ID)})
			if s.Commands != nil {
				cmd, _ = s.finishDispatch(cmd, listeners)
				if plan != nil {
					if listeners == 0 {
						_, _ = s.Commands.Cancel(cmd.ID)
						if updated, tErr := s.UpgradePlans.TransitionStage(plan.PlanID, plan.Revision, upgradeplan.StageFailed, "delivery_unavailable"); tErr == nil {
							plan = updated
						}
					} else if cmd.Status == command.StatusFailed {
						if updated, tErr := s.UpgradePlans.TransitionStage(plan.PlanID, plan.Revision, upgradeplan.StageFailed, cmd.ErrorCode); tErr == nil {
							plan = updated
						}
					}
				}
			}
		}
	}

	if s.Log != nil {
		s.Log.Info("upgrade_instruction_dispatched",
			"device_id", deviceID,
			"target_version", payload.TargetVersion,
			"url", payload.URL,
			"listeners", listeners,
		)
	}

	response := map[string]any{
		"device_id":        deviceID,
		"target_version":   payload.TargetVersion,
		"url":              payload.URL,
		"sha256":           payload.SHA256,
		"active_listeners": listeners,
		"status":           "ok",
	}
	if cmd.ID != "" {
		response["command_id"] = cmd.ID
		response["legacy_status"] = response["status"]
		response["status"] = cmd.Status
	}
	if plan != nil {
		response["plan_id"] = plan.PlanID
		response["plan_stage"] = plan.Stage
		if plan.BridgeCommandID != nil {
			response["bridge_command_id"] = *plan.BridgeCommandID
		}
		if plan.TargetCommandID != nil {
			response["target_command_id"] = *plan.TargetCommandID
		}
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) listUpgradePlans(w http.ResponseWriter, r *http.Request) {
	if s.UpgradePlans == nil {
		writeJSON(w, http.StatusOK, []upgradeplan.UpgradePlan{})
		return
	}
	deviceID := r.URL.Query().Get("device_id")
	stage := upgradeplan.PlanStage(r.URL.Query().Get("stage"))
	actor := auth.GetActorFromContext(r.Context())
	if actor != nil && actor.Role != auth.RoleOwner && s.Registry != nil {
		visibleDevs := s.Registry.FilterDevicesForUser(actor.UserID, false)
		visibleMap := make(map[string]bool, len(visibleDevs))
		for _, d := range visibleDevs {
			visibleMap[d.ID] = true
		}
		if deviceID != "" && !visibleMap[deviceID] {
			writeJSON(w, http.StatusOK, []upgradeplan.UpgradePlan{})
			return
		}
		plans, err := s.UpgradePlans.ListPlans(upgradeplan.Filter{
			DeviceID: deviceID,
			Stage:    stage,
		})
		if err != nil {
			statusError(w, err)
			return
		}
		filtered := make([]upgradeplan.UpgradePlan, 0, len(plans))
		for _, p := range plans {
			if visibleMap[p.DeviceID] {
				filtered = append(filtered, p)
			}
		}
		writeJSON(w, http.StatusOK, filtered)
		return
	}
	plans, err := s.UpgradePlans.ListPlans(upgradeplan.Filter{
		DeviceID: deviceID,
		Stage:    stage,
	})
	if err != nil {
		statusError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, plans)
}

func (s *Server) getUpgradePlan(w http.ResponseWriter, r *http.Request) {
	if s.UpgradePlans == nil {
		http.Error(w, "upgrade plans not supported", http.StatusNotFound)
		return
	}
	planID := r.PathValue("id")
	p, err := s.UpgradePlans.GetPlan(planID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	actor := auth.GetActorFromContext(r.Context())
	if actor != nil && actor.Role != auth.RoleOwner && s.Registry != nil {
		if visible, exists := s.Registry.IsDeviceVisible(actor.UserID, p.DeviceID); !visible || !exists {
			http.Error(w, "upgrade plan not found", http.StatusNotFound)
			return
		}
	}
	writeJSON(w, http.StatusOK, p)
}
