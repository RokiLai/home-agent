package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homeagent/internal/broker"
	"homeagent/internal/command"
	commandfile "homeagent/internal/command/file"
	"homeagent/internal/device"
	"homeagent/internal/githubrelease"
	"homeagent/internal/registry"
	"homeagent/internal/version"
	"homeagent/internal/versionstatus"
)

func openWrtUpgradeFixture(t *testing.T, additionalAssets ...string) *githubrelease.Client {
	t.Helper()
	var upstream *httptest.Server
	upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/releases") {
			release := githubrelease.Release{ID: 7, TagName: "agent-openwrt-v0.6.35"}
			if len(additionalAssets) > 0 {
				release.TagName = "agent-openwrt-v0.6.36"
			}
			names := append(githubrelease.RequiredAssetNames(githubrelease.ComponentAgentOpenWrt), additionalAssets...)
			for i, name := range names {
				release.Assets = append(release.Assets, githubrelease.Asset{
					ID: int64(i + 1), Name: name, Size: 100, BrowserDownloadURL: upstream.URL + "/" + name,
				})
			}
			_ = json.NewEncoder(w).Encode([]githubrelease.Release{release, {TagName: "agent-v0.6.99"}})
			return
		}
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			fmt.Fprintf(w, "%s  %s\n", strings.Repeat("a", 64), strings.TrimSuffix(filepath.Base(r.URL.Path), ".sha256"))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(upstream.Close)
	return githubrelease.NewClient(githubrelease.Config{
		Repo: "test/homeagent", APIBase: upstream.URL, DownloadBaseURL: upstream.URL,
	})
}

func TestOpenWrtUpgradeSelectsPackageAndProtectsSignedDevices(t *testing.T) {
	s := &Server{GitHubReleaseClient: openWrtUpgradeFixture(t)}
	d := device.Device{ID: "router", OS: "linux", Arch: "mipsle", AgentVersion: "v0.6.35",
		OpenWrt: device.OpenWrtAgent{Kind: "go", PackageArch: "mipsel_24kc"}}
	payload, err := s.ResolveUpgradePayload(d, UpgradeRequest{}, nil)
	if err != nil || payload.ReleaseTag != "agent-openwrt-v0.6.35" ||
		payload.TargetVersion != "v0.6.35" || payload.Force ||
		!strings.HasSuffix(payload.URL, "homeagent-agent-openwrt-mipsel_24kc.ipk") ||
		payload.SHA256 != strings.Repeat("a", 64) || payload.OpenWrtPackageArch != "mipsel_24kc" {
		t.Fatalf("resolve = %+v, %v", payload, err)
	}
	d.OpenWrt.Kind = "c"
	payload, err = s.ResolveUpgradePayload(d, UpgradeRequest{}, nil)
	if err != nil || payload.Force {
		t.Fatalf("C channel same version unexpectedly forced: %+v, %v", payload, err)
	}
	d.UpgradeSecurityMode = "v2_locked"
	if _, err := s.ResolveUpgradePayload(d, UpgradeRequest{}, nil); err == nil {
		t.Fatal("signed device fell back to an unsigned package")
	}
	d.UpgradeSecurityMode = ""
	d.Arch = "mips"
	if _, err := s.ResolveUpgradePayload(d, UpgradeRequest{}, nil); err == nil {
		t.Fatal("package architecture did not match")
	}
}

func TestOpenWrtBridgePersistsPackageCommandForReconnect(t *testing.T) {
	t.Run("MIPSLE", func(t *testing.T) {
		testOpenWrtBridge(t, "mipsle", "mipsel_24kc", openWrtUpgradeFixture(t))
	})
	t.Run("ImmortalWrt ARM64", func(t *testing.T) {
		testOpenWrtBridge(t, "arm64", "aarch64_cortex-a53", openWrtUpgradeFixture(t,
			"homeagent-agent-openwrt-aarch64_cortex-a53.ipk", "homeagent-agent-openwrt-aarch64_cortex-a53.ipk.sha256"))
	})
}

func testOpenWrtBridge(t *testing.T, arch, packageArch string, releases *githubrelease.Client) {
	t.Helper()
	dir := t.TempDir()
	reg, err := registry.Open(filepath.Join(dir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	repo, err := commandfile.Open(filepath.Join(dir, "commands.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Registry: reg, Broker: broker.New(), Commands: command.NewService(repo, nil), GitHubReleaseClient: releases}
	d := device.Device{ID: "router", Hostname: "router", OS: "linux", Arch: arch,
		AgentVersion: version.GetAgent(), ControlProtocols: []int{1, 2}, SSHUser: "root", SSHPort: 22,
		PublicKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleValidKey",
		OpenWrt:   device.OpenWrtAgent{Kind: "go", PackageArch: packageArch}}
	d, err = reg.Save(d)
	if err != nil {
		t.Fatal(err)
	}
	legacy := d
	legacy.OpenWrt = device.OpenWrtAgent{}
	payload, err := s.ResolveUpgradePayload(legacy, UpgradeRequest{}, httptest.NewRequest(http.MethodPost, "/", nil))
	if err != nil {
		t.Fatal(err)
	}
	if !payload.OpenWrtBridge {
		t.Fatalf("legacy router did not receive a bridge candidate: %+v", payload)
	}
	r := httptest.NewRequest(http.MethodPut, "/api/v1/devices/router/facts", nil)
	bridge, _, err := s.prepareCommand(r, command.KindUpgrade, d.ID, payload, s.commandTimeout(command.KindUpgrade, time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Commands.DispatchResult(bridge.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Commands.Accept(bridge.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Commands.Finish(bridge.ID, command.StatusSucceeded, nil, "", ""); err != nil {
		t.Fatal(err)
	}

	s.continueOpenWrtBridge(r, d)
	s.continueOpenWrtBridge(r, d)
	queued, err := s.Commands.QueuedForDevice(d.ID, 10)
	if err != nil || len(queued) != 1 || !strings.Contains(string(queued[0].Request), packageArch) {
		t.Fatalf("queued commands = %+v, %v", queued, err)
	}
	events, unsubscribe := s.Broker.Subscribe(d.ID)
	defer unsubscribe()
	s.recoverQueuedCommands(d.ID)
	select {
	case ev := <-events:
		var received UpgradePayload
		if err := json.Unmarshal([]byte(ev.Data), &received); err != nil ||
			ev.Type != "upgrade" || received.OpenWrtPackageArch != packageArch {
			t.Fatalf("replayed package command = %+v, %v", ev, err)
		}
	case <-time.After(time.Second):
		t.Fatal("missing package command after reconnect")
	}
}

func TestOpenWrtARM64RequiresMatchingAssetAndCurrentBridge(t *testing.T) {
	const asset = "homeagent-agent-openwrt-aarch64_cortex-a53.ipk"
	d := device.Device{ID: "router", OS: "linux", Arch: "arm64", AgentVersion: "v0.6.34"}
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	for _, assets := range [][]string{nil, {asset}} {
		s := &Server{GitHubReleaseClient: openWrtUpgradeFixture(t, assets...)}
		oldBridge, err := s.ResolveUpgradePayload(d, UpgradeRequest{
			TargetVersion: "v0.6.34", SnapshotID: "fixture",
		}, r)
		if err != nil || oldBridge.OpenWrtBridge {
			t.Fatalf("old generic Agent selected as an ARM64 bridge: %+v, %v", oldBridge, err)
		}
		qualified := d
		qualified.OpenWrt = device.OpenWrtAgent{Kind: "go", PackageArch: "aarch64_cortex-a53"}
		if _, err := s.ResolveUpgradePayload(qualified, UpgradeRequest{}, r); err == nil {
			t.Fatal("ARM64 release without complete package and checksum was accepted")
		}
	}
	s := &Server{GitHubReleaseClient: openWrtUpgradeFixture(t, asset, asset+".sha256")}
	d.OpenWrt = device.OpenWrtAgent{Kind: "c", PackageArch: "aarch64_cortex-a53"}
	payload, err := s.ResolveUpgradePayload(d, UpgradeRequest{}, r)
	if err != nil || payload.ReleaseTag != "agent-openwrt-v0.6.36" || !strings.HasSuffix(payload.URL, "/"+asset) {
		t.Fatalf("ARM64 package upgrade = %+v, %v", payload, err)
	}
}

func TestOpenWrtDeviceSummaryUsesPackageForEachArchitecture(t *testing.T) {
	const armPackage = "homeagent-agent-openwrt-aarch64_cortex-a53.ipk"
	reg, err := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	b := broker.New()
	for arch, packageArch := range map[string]string{"arm64": "aarch64_cortex-a53", "mipsle": "mipsel_24kc"} {
		d := device.Device{ID: arch, Hostname: arch, OS: "linux", Arch: arch, AgentVersion: "v0.6.35",
			SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA",
			OpenWrt: device.OpenWrtAgent{Kind: "go", PackageArch: packageArch}}
		if _, err := reg.Save(d); err != nil {
			t.Fatal(err)
		}
		_, unsubscribe := b.Subscribe(d.ID)
		t.Cleanup(unsubscribe)
	}
	for _, tc := range []struct {
		name        string
		assets      []string
		unavailable int
	}{
		{name: "missing checksum", assets: []string{armPackage}, unavailable: 1},
		{name: "complete", assets: []string{armPackage, armPackage + ".sha256"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{Registry: reg, Broker: b, GitHubReleaseClient: openWrtUpgradeFixture(t, tc.assets...)}
			got := s.agentDeviceSummary(versionstatus.Snapshot{})
			if got["artifact_unavailable"] != tc.unavailable || got["update_available"] != 2-tc.unavailable {
				t.Fatalf("unexpected device summary: %+v", got)
			}
		})
	}
}
