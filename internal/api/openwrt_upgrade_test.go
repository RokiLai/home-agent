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
)

func openWrtUpgradeFixture(t *testing.T) *githubrelease.Client {
	t.Helper()
	var upstream *httptest.Server
	upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/releases") {
			release := githubrelease.Release{ID: 7, TagName: "agent-openwrt-v0.6.35"}
			for i, name := range githubrelease.RequiredAssetNames(githubrelease.ComponentAgentOpenWrt) {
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
	dir := t.TempDir()
	reg, err := registry.Open(filepath.Join(dir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	repo, err := commandfile.Open(filepath.Join(dir, "commands.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Registry: reg, Broker: broker.New(), Commands: command.NewService(repo, nil), GitHubReleaseClient: openWrtUpgradeFixture(t)}
	d := device.Device{ID: "router", Hostname: "router", OS: "linux", Arch: "mipsle",
		AgentVersion: "v0.6.34", ControlProtocols: []int{1, 2}, SSHUser: "root", SSHPort: 22,
		PublicKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleValidKey",
		OpenWrt:   device.OpenWrtAgent{Kind: "go", PackageArch: "mipsel_24kc"}}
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
	if err != nil || len(queued) != 1 || !strings.Contains(string(queued[0].Request), "mipsel_24kc") {
		t.Fatalf("queued commands = %+v, %v", queued, err)
	}
	events, unsubscribe := s.Broker.Subscribe(d.ID)
	defer unsubscribe()
	s.recoverQueuedCommands(d.ID)
	select {
	case ev := <-events:
		var received UpgradePayload
		if err := json.Unmarshal([]byte(ev.Data), &received); err != nil ||
			ev.Type != "upgrade" || received.OpenWrtPackageArch != "mipsel_24kc" {
			t.Fatalf("replayed package command = %+v, %v", ev, err)
		}
	case <-time.After(time.Second):
		t.Fatal("missing package command after reconnect")
	}
}
