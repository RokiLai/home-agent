package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"homeagent/internal/command"
	commandfile "homeagent/internal/command/file"
	"homeagent/internal/device"
	"homeagent/internal/githubrelease"
	"homeagent/internal/registry"
	"homeagent/internal/versionstatus"
)

func testReleaseAssets(component githubrelease.Component) []githubrelease.Asset {
	names := githubrelease.RequiredAssetNames(component)
	assets := make([]githubrelease.Asset, 0, len(names))
	for i, name := range names {
		assets = append(assets, githubrelease.Asset{
			ID:                 int64(i + 1),
			Name:               name,
			Size:               128,
			BrowserDownloadURL: "https://example.invalid/" + name,
		})
	}
	return assets
}

func TestServerHealthAdaptersGetDeviceVersionPolicyByChannel(t *testing.T) {
	dir := t.TempDir()
	reg, err := registry.Open(filepath.Join(dir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []device.Device{
		{
			ID:        "openwrt-c",
			Hostname:  "ax6000",
			OS:        "linux",
			Arch:      "arm64",
			SSHUser:   "root",
			SSHPort:   22,
			PublicKey: "ssh-ed25519 AAAA",
			OpenWrt:   device.OpenWrtAgent{PackageArch: "aarch64_cortex-a53", Kind: "c"},
		},
		{
			ID:                  "openwrt-locked",
			Hostname:            "ax6000-locked",
			OS:                  "linux",
			Arch:                "arm64",
			SSHUser:             "root",
			SSHPort:             22,
			PublicKey:           "ssh-ed25519 AAAA",
			UpgradeSecurityMode: "v2_locked",
			OpenWrt:             device.OpenWrtAgent{PackageArch: "aarch64_cortex-a53", Kind: "c"},
		},
		{
			ID:        "linux-go",
			Hostname:  "srv",
			OS:        "linux",
			Arch:      "amd64",
			SSHUser:   "root",
			SSHPort:   22,
			PublicKey: "ssh-ed25519 AAAA",
		},
	} {
		if _, err := reg.Save(d); err != nil {
			t.Fatal(err)
		}
	}

	mockGitHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]githubrelease.Release{
			{ID: 1, TagName: "agent-v0.6.35", Assets: testReleaseAssets(githubrelease.ComponentAgent)},
			{ID: 2, TagName: "agent-openwrt-v0.6.37", Assets: testReleaseAssets(githubrelease.ComponentAgentOpenWrt)},
		})
	}))
	defer mockGitHub.Close()

	ghClient := githubrelease.NewClient(githubrelease.Config{Repo: "RokiLai/home-agent", APIBase: mockGitHub.URL})
	verStatus, err := versionstatus.NewService(ghClient, versionstatus.FileRepository{Path: filepath.Join(dir, "versions.json")}, "v0.6.83", time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verStatus.Refresh(context.Background(), githubrelease.ComponentAgent, true); err != nil {
		t.Fatal(err)
	}
	if _, err := verStatus.Refresh(context.Background(), githubrelease.ComponentAgentOpenWrt, true); err != nil {
		t.Fatal(err)
	}

	adapters := &serverHealthAdapters{reg: reg, versionStatus: verStatus}
	cases := []struct {
		deviceID string
		want     string
	}{
		{"openwrt-c", "v0.6.37"},
		{"openwrt-locked", "v0.6.35"},
		{"linux-go", "v0.6.35"},
		{"missing-device", "v0.6.35"},
	}
	for _, tc := range cases {
		rec, min, err := adapters.GetDeviceVersionPolicy(context.Background(), tc.deviceID)
		if err != nil {
			t.Fatalf("%s: unexpected err: %v", tc.deviceID, err)
		}
		if rec != tc.want || min != "" {
			t.Fatalf("%s: got (%q, %q), want (%q, \"\")", tc.deviceID, rec, min, tc.want)
		}
	}
}

func TestServerHealthAdaptersGetLatestCommandExtractsTargetVersion(t *testing.T) {
	cmdRepo, err := commandfile.Open(filepath.Join(t.TempDir(), "commands.json"))
	if err != nil {
		t.Fatal(err)
	}
	cmdSvc := command.NewService(cmdRepo, nil)
	policy := command.TimeoutPolicy{Accept: time.Minute, Finish: 5 * time.Minute}
	actor := command.Actor{Type: "admin", ID: "admin"}

	if _, _, err := cmdSvc.Create(command.CreateRequest{
		Kind:          command.KindUpgrade,
		DeviceID:      "dev-1",
		RequestedBy:   actor,
		Request:       json.RawMessage(`{"target_version":"v0.6.36","url":"https://example/pkg.ipk"}`),
		TimeoutPolicy: policy,
		Protocol:      1,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cmdSvc.Create(command.CreateRequest{
		Kind:          command.KindUpgrade,
		DeviceID:      "dev-2",
		RequestedBy:   actor,
		Request:       json.RawMessage(`{"version":"v0.6.35","url":"https://example/agent"}`),
		TimeoutPolicy: policy,
		Protocol:      1,
	}); err != nil {
		t.Fatal(err)
	}

	adapters := &serverHealthAdapters{cmdRepo: cmdRepo}
	summary1, err := adapters.GetLatestCommand(context.Background(), "dev-1", "upgrade")
	if err != nil || summary1 == nil || summary1.TargetVersion != "v0.6.36" {
		t.Fatalf("dev-1 summary = %+v, err=%v", summary1, err)
	}
	summary2, err := adapters.GetLatestCommand(context.Background(), "dev-2", "upgrade")
	if err != nil || summary2 == nil || summary2.TargetVersion != "v0.6.35" {
		t.Fatalf("dev-2 summary = %+v, err=%v", summary2, err)
	}
}
