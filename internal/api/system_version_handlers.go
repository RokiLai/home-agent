package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"homeagent/internal/auth"
	"homeagent/internal/githubrelease"
	"homeagent/internal/serverupgrade"
	"homeagent/internal/version"
	"homeagent/internal/versionstatus"
)

func (s *Server) systemVersionCheck(w http.ResponseWriter, r *http.Request) {
	ghClient := s.GitHubReleaseClient
	if ghClient == nil {
		ghClient = githubrelease.NewClient(githubrelease.Config{
			Repo:         s.GitHubRepo,
			MirrorPrefix: s.GitHubMirrorPrefix,
		})
	}

	forceRefresh := r.URL.Query().Get("refresh") == "true" || r.URL.Query().Get("force") == "true"
	rel, err := ghClient.GetLatestComponentRelease(r.Context(), githubrelease.ComponentServer, forceRefresh)
	currentVer := version.GetServer()

	if err != nil {
		if s.Log != nil {
			s.Log.Warn("system_version_check_failed", "error", err)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"current_version": currentVer,
			"latest_version":  currentVer,
			"has_update":      false,
			"error":           err.Error(),
			"deprecated":      true,
			"replacement":     "/api/v2/system/version-status",
		})
		return
	}

	hasUpdate := githubrelease.CompareVersions(currentVer, rel.Version) < 0
	writeJSON(w, http.StatusOK, map[string]any{
		"current_version": currentVer,
		"latest_version":  rel.Version,
		"has_update":      hasUpdate,
		"release_url":     rel.HTMLURL,
		"release_notes":   rel.Body,
		"published_at":    rel.PublishedAt.Format(time.RFC3339),
		"deprecated":      true,
		"replacement":     "/api/v2/system/version-status",
	})
}

func (s *Server) systemVersionStatus(w http.ResponseWriter, r *http.Request) {
	if s.VersionStatus == nil {
		http.Error(w, `{"error":"version_status_unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	force := r.URL.Query().Get("refresh") == "true" || r.URL.Query().Get("force") == "true"
	component := r.URL.Query().Get("component")
	if component != "" && component != string(githubrelease.ComponentServer) && component != string(githubrelease.ComponentAgent) {
		http.Error(w, `{"error":"invalid_component"}`, http.StatusBadRequest)
		return
	}
	if force {
		actor := auth.GetActorFromContext(r.Context())
		if actor != nil && actor.Role != auth.RoleOwner {
			http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
			return
		}
		key := "legacy-owner"
		if actor != nil {
			key = actor.UserID
		}
		now := time.Now()
		if previous, ok := s.versionRefreshRate.Load(key); ok && now.Sub(previous.(time.Time)) < time.Minute {
			http.Error(w, `{"error":"refresh_rate_limited"}`, http.StatusTooManyRequests)
			return
		}
		s.versionRefreshRate.Store(key, now)
	}
	refresh := func(target githubrelease.Component) {
		if component == "" || component == string(target) {
			if r.Context().Err() != nil {
				return
			}
			refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 15*time.Second)
			defer cancel()
			_, _ = s.VersionStatus.Refresh(refreshCtx, target, force)
		}
	}
	refresh(githubrelease.ComponentServer)
	refresh(githubrelease.ComponentAgent)
	if (component == "" || component == string(githubrelease.ComponentAgent)) && r.Context().Err() == nil {
		refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 15*time.Second)
		_, _ = s.VersionStatus.Refresh(refreshCtx, githubrelease.ComponentAgentOpenWrt, force)
		cancel()
	}
	agentSnapshot := s.VersionStatus.Snapshot(githubrelease.ComponentAgent)
	serverSnapshot := s.VersionStatus.Snapshot(githubrelease.ComponentServer)
	serverResponse := struct {
		versionstatus.Snapshot
		UpgradeSupported bool `json:"upgrade_supported"`
	}{Snapshot: serverSnapshot, UpgradeSupported: s.ServerUpgradeOperations != nil && s.ServerUpgradeRunner != nil}
	agentResponse := struct {
		versionstatus.Snapshot
		DeviceSummary map[string]int `json:"device_summary"`
	}{Snapshot: agentSnapshot, DeviceSummary: s.agentDeviceSummary(agentSnapshot)}
	writeJSON(w, http.StatusOK, map[string]any{
		"server": serverResponse,
		"agent":  agentResponse,
	})
}

func serverUpgradeOwnerID(r *http.Request) (string, bool) {
	actor := auth.GetActorFromContext(r.Context())
	if actor == nil {
		return "legacy-owner", true
	}
	return actor.UserID, actor.Role == auth.RoleOwner
}

func (s *Server) createServerUpgradeOperation(w http.ResponseWriter, r *http.Request) {
	ownerID, owner := serverUpgradeOwnerID(r)
	if !owner {
		http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
		return
	}
	if s.VersionStatus == nil || s.ServerUpgradeOperations == nil || s.ServerUpgradeRunner == nil {
		http.Error(w, `{"error":"server_upgrade_unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	snapshot := s.VersionStatus.Snapshot(githubrelease.ComponentServer)
	if snapshot.Status != versionstatus.StatusAvailable || snapshot.UpdateState != versionstatus.UpdateAvailable || snapshot.LatestVersion == "" {
		http.Error(w, `{"error":"server_release_not_available"}`, http.StatusConflict)
		return
	}
	var request struct {
		TargetVersion string `json:"target_version,omitempty"`
	}
	if r.Body != nil && r.ContentLength > 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&request); err != nil {
			http.Error(w, `{"error":"invalid_request"}`, http.StatusBadRequest)
			return
		}
	}
	if request.TargetVersion != "" && request.TargetVersion != snapshot.LatestVersion {
		http.Error(w, `{"error":"target_not_in_snapshot"}`, http.StatusConflict)
		return
	}
	operation, reused, err := s.ServerUpgradeOperations.Start(ownerID, snapshot.LatestVersion)
	if errors.Is(err, serverupgrade.ErrOperationInProgress) {
		http.Error(w, `{"error":"upgrade_in_progress"}`, http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, `{"error":"operation_persistence_failed"}`, http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusAccepted, operation)
	if reused {
		return
	}
	go func() {
		if runErr := s.ServerUpgradeOperations.Run(context.Background(), operation.ID, s.ServerUpgradeRunner); runErr != nil && s.Log != nil {
			s.Log.Error("server_upgrade_operation_failed", "operation_id", operation.ID, "error", runErr)
		}
	}()
}

func (s *Server) getServerUpgradeOperation(w http.ResponseWriter, r *http.Request) {
	ownerID, owner := serverUpgradeOwnerID(r)
	if !owner {
		http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
		return
	}
	if s.ServerUpgradeOperations == nil {
		http.Error(w, `{"error":"server_upgrade_unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	operation, err := s.ServerUpgradeOperations.Get(r.PathValue("id"))
	if errors.Is(err, serverupgrade.ErrOperationNotFound) {
		http.Error(w, `{"error":"not_found"}`, http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, `{"error":"operation_read_failed"}`, http.StatusInternalServerError)
		return
	}
	if operation.OwnerID != ownerID {
		http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
		return
	}
	writeJSON(w, http.StatusOK, operation)
}

func (s *Server) agentDeviceSummary(snapshot versionstatus.Snapshot) map[string]int {
	summary := map[string]int{
		"current": 0, "update_available": 0, "offline": 0, "artifact_unavailable": 0, "upgrade_in_progress": 0, "unknown": 0,
	}
	if s.Registry == nil {
		return summary
	}
	assets := make(map[string]bool, len(snapshot.Assets))
	for _, asset := range snapshot.Assets {
		assets[asset.Name] = true
	}
	var openWrt *githubrelease.Release
	openWrtChecked := false
	for _, d := range s.Registry.List() {
		if s.UpgradePlans != nil {
			if _, err := s.UpgradePlans.GetActivePlanByDevice(d.ID); err == nil {
				summary["upgrade_in_progress"]++
				continue
			}
		}
		if s.Broker == nil || !s.Broker.IsConnected(d.ID) {
			summary["offline"]++
			continue
		}
		if d.OpenWrt.PackageArch != "" {
			if d.UpgradeSecurityMode == "v2_locked" || strings.EqualFold(s.UpgradeSource, "local") {
				summary["artifact_unavailable"]++
				continue
			}
			if !openWrtChecked {
				ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
				_, openWrt, _ = s.openWrtRelease(ctx)
				cancel()
				openWrtChecked = true
			}
			_, available := openWrtPackageAsset(openWrt, d.OpenWrt.PackageArch)
			switch {
			case !available:
				summary["artifact_unavailable"]++
			case d.OpenWrt.Kind == "go" || githubrelease.CompareVersions(d.AgentVersion, openWrt.Version) < 0:
				summary["update_available"]++
			default:
				summary["current"]++
			}
			continue
		}
		if snapshot.Status != versionstatus.StatusAvailable || snapshot.LatestVersion == "" || strings.TrimSpace(d.AgentVersion) == "" {
			summary["unknown"]++
			continue
		}
		assetName := fmt.Sprintf("homeagent-agent-%s-%s", strings.ToLower(d.OS), strings.ToLower(d.Arch))
		if strings.EqualFold(d.OS, "windows") {
			assetName += ".exe"
		}
		if !assets[assetName] || !assets[assetName+".sha256"] {
			summary["artifact_unavailable"]++
			continue
		}
		if githubrelease.CompareVersions(d.AgentVersion, snapshot.LatestVersion) < 0 {
			summary["update_available"]++
		} else {
			summary["current"]++
		}
	}
	return summary
}

type systemUpgradeReq struct {
	TargetVersion string `json:"target_version,omitempty"`
	Force         bool   `json:"force,omitempty"`
}

func (s *Server) systemUpgrade(w http.ResponseWriter, r *http.Request) {
	var req systemUpgradeReq
	if r.Body != nil && r.ContentLength > 0 {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		_ = dec.Decode(&req)
	}

	ghClient := s.GitHubReleaseClient
	if ghClient == nil {
		ghClient = githubrelease.NewClient(githubrelease.Config{
			Repo:         s.GitHubRepo,
			MirrorPrefix: s.GitHubMirrorPrefix,
		})
	}

	res, err := serverupgrade.PerformServerSelfUpgrade(r.Context(), serverupgrade.Options{
		TargetVersion: req.TargetVersion,
		Force:         req.Force,
		Client:        ghClient,
		RestartCallback: func() error {
			if s.Log != nil {
				s.Log.Info("server_self_upgrade_exiting_for_restart")
			}
			os.Exit(0)
			return nil
		},
	})
	if err != nil {
		if s.Log != nil {
			s.Log.Error("server_self_upgrade_failed", "error", err)
		}
		http.Error(w, fmt.Sprintf("server self-upgrade failed: %v", err), http.StatusInternalServerError)
		return
	}

	if !res.Updated {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":           "already_up_to_date",
			"message":          fmt.Sprintf("Server is already up to date (%s)", res.TargetVersion),
			"previous_version": res.PreviousVersion,
			"target_version":   res.TargetVersion,
		})
		return
	}

	if s.Log != nil {
		s.Log.Info("server_self_upgrade_succeeded_triggering_restart", "previous", res.PreviousVersion, "target", res.TargetVersion)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":           "upgrading",
		"message":          fmt.Sprintf("Server upgraded from %s to %s, restarting...", res.PreviousVersion, res.TargetVersion),
		"previous_version": res.PreviousVersion,
		"target_version":   res.TargetVersion,
	})
}
