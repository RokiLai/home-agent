package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"homeagent/internal/command"
	"net/http"
	"strings"
	"time"

	"homeagent/internal/device"
	"homeagent/internal/githubrelease"
	"homeagent/internal/openwrtagent"
)

func (s *Server) resolveOpenWrtUpgrade(d device.Device, req UpgradeRequest, r *http.Request) (UpgradePayload, error) {
	target := d.OpenWrt
	if !openwrtagent.Matches(target.PackageArch, d.OS, d.Arch) ||
		(target.Kind != "go" && target.Kind != "c") {
		return UpgradePayload{}, errors.New("unsupported OpenWrt upgrade target")
	}
	if d.UpgradeSecurityMode == "v2_locked" {
		return UpgradePayload{}, errors.New("OpenWrt package upgrades are unavailable while signed v2 upgrades are required")
	}
	if req.URL != "" || req.SHA256 != "" {
		return UpgradePayload{}, errors.New("OpenWrt upgrades require a package from the OpenWrt release channel")
	}
	source := strings.TrimSpace(req.Source)
	if source == "" {
		source = strings.TrimSpace(s.UpgradeSource)
	}
	if strings.EqualFold(source, "local") {
		return UpgradePayload{}, errors.New("OpenWrt upgrades require the GitHub OpenWrt release channel")
	}
	ctx := context.Background()
	if r != nil {
		ctx = r.Context()
	}
	client, release, err := s.openWrtRelease(ctx)
	if err != nil {
		return UpgradePayload{}, err
	}
	version := strings.TrimSpace(req.TargetVersion)
	if version == "" {
		version = strings.TrimSpace(req.Version)
	}
	// The batch UI pins its Go snapshot, not the target version of each channel.
	if req.SnapshotID == "" && version != "" && version != release.Version {
		return UpgradePayload{}, fmt.Errorf("requested version %s is not the current OpenWrt release", version)
	}
	if target.Kind == "c" && githubrelease.CompareVersions(d.AgentVersion, release.Version) > 0 {
		return UpgradePayload{}, errors.New("OpenWrt C Agent downgrade is unavailable")
	}
	asset, ok := openWrtPackageAsset(release, target.PackageArch)
	if !ok {
		return UpgradePayload{}, fmt.Errorf("OpenWrt package for %s is missing or incomplete", target.PackageArch)
	}
	digest, err := client.FetchAssetSHA256(ctx, release.TagName, asset.Name)
	if err != nil {
		return UpgradePayload{}, fmt.Errorf("fetch OpenWrt package checksum: %w", err)
	}
	return UpgradePayload{
		OpenWrtPackageArch: target.PackageArch, TargetVersion: release.Version, Version: release.Version,
		ReleaseID: release.ID, ReleaseTag: release.TagName, AssetID: asset.ID,
		URL: client.BuildAssetDownloadURL(release.TagName, asset.Name), SHA256: digest,
		Force: req.Force,
	}, nil
}

func openWrtPackageAsset(release *githubrelease.Release, packageArch string) (githubrelease.Asset, bool) {
	if release == nil {
		return githubrelease.Asset{}, false
	}
	name := "homeagent-agent-openwrt-" + packageArch + ".ipk"
	var binary, checksum githubrelease.Asset
	for _, asset := range release.Assets {
		switch asset.Name {
		case name:
			binary = asset
		case name + ".sha256":
			checksum = asset
		}
	}
	valid := func(asset githubrelease.Asset) bool {
		return asset.ID > 0 && asset.Size > 0 && asset.BrowserDownloadURL != ""
	}
	return binary, valid(binary) && valid(checksum)
}

func (s *Server) openWrtRelease(ctx context.Context) (*githubrelease.Client, *githubrelease.Release, error) {
	client := s.GitHubReleaseClient
	if client == nil {
		client = githubrelease.NewClient(githubrelease.Config{Repo: s.GitHubRepo, MirrorPrefix: s.GitHubMirrorPrefix})
	}
	release, err := client.GetLatestComponentRelease(ctx, githubrelease.ComponentAgentOpenWrt, false)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve OpenWrt release: %w", err)
	}
	if err := githubrelease.ValidateReleaseAssets(githubrelease.ComponentAgentOpenWrt, release); err != nil {
		return nil, nil, fmt.Errorf("validate OpenWrt release: %w", err)
	}
	return client, release, nil
}

func (s *Server) continueOpenWrtBridge(r *http.Request, d device.Device) {
	if s.Commands == nil || s.Broker == nil || d.UpgradeSecurityMode == "v2_locked" {
		return
	}
	page, err := s.Commands.List(command.Filter{DeviceID: d.ID, Kind: command.KindUpgrade, Limit: 1})
	if err != nil || len(page.Commands) != 1 {
		return
	}
	bridge := page.Commands[0]
	var request UpgradePayload
	if bridge.Status != command.StatusSucceeded && bridge.Status != command.StatusLegacyUntracked {
		return
	}
	if time.Since(bridge.UpdatedAt) > 15*time.Minute || json.Unmarshal(bridge.Request, &request) != nil ||
		!request.OpenWrtBridge || request.TargetVersion != d.AgentVersion {
		return
	}
	payload, err := s.resolveOpenWrtUpgrade(d, UpgradeRequest{}, r)
	if err != nil {
		if s.Log != nil {
			s.Log.Warn("openwrt_bridge_target_unavailable", "device_id", d.ID, "error", err)
		}
		return
	}
	if _, err := s.dispatchSystemCommand(command.KindUpgrade, d.ID, payload, safeUpgradeRequest(payload),
		"openwrt-bridge:"+string(bridge.ID), s.commandTimeout(command.KindUpgrade, 10*time.Minute)); err != nil && s.Log != nil {
		s.Log.Warn("openwrt_bridge_dispatch_failed", "device_id", d.ID, "error", err)
	}
}
