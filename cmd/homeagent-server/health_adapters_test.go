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
	"homeagent/internal/ddns"
	"homeagent/internal/device"
	"homeagent/internal/devicestate"
	"homeagent/internal/domainbinding"
	"homeagent/internal/githubrelease"
	"homeagent/internal/health"
	"homeagent/internal/prefixstate"
	"homeagent/internal/registry"
	"homeagent/internal/store"
	"homeagent/internal/store/filestore"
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

func TestServerHealthAdaptersGetDeviceDDNSState(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	dir := t.TempDir()

	reg, err := registry.Open(filepath.Join(dir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	cpRepo, err := filestore.OpenControlPlane(filepath.Join(dir, "control.json"))
	if err != nil {
		t.Fatal(err)
	}
	cpSvc := store.NewControlPlaneService(cpRepo)
	seqNow := now
	bindingSvc := domainbinding.NewService(cpSvc, func() time.Time {
		seqNow = seqNow.Add(time.Millisecond)
		return seqNow
	})

	devStateSvc := devicestate.NewService(nil)
	prefStore := prefixstate.NewMemoryStore()
	_ = prefStore.Save(prefixstate.RouterPrefixState{
		NetworkID:      "home",
		RouterDeviceID: "router-1",
		LastSeenAt:     now.Add(-30 * time.Minute),
		Prefixes:       []prefixstate.ReportedIPv6Prefix{{Prefix: "240e:2::/64"}},
	})
	prefSvc := prefixstate.NewService(prefStore)
	ddnsSvc := ddns.NewService(ddns.Config{Enabled: false}, devStateSvc, prefSvc, nil, nil)

	devices := []device.Device{
		{ID: "dev-unconfigured", Hostname: "unconf", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA"},
		{ID: "dev-cname-only", Hostname: "cname", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 BBBB"},
		{ID: "vps-hk-ok", Hostname: "vps-hk", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 CCCC", DDNSIgnoreRouterPrefix: true},
		{ID: "vps-hk-fail", Hostname: "vps-fail", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 DDDD", DDNSIgnoreRouterPrefix: true},
		{ID: "dev-no-ip", Hostname: "no-ip", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 EEEE"},
	}
	for _, d := range devices {
		if _, err := reg.Save(d); err != nil {
			t.Fatal(err)
		}
		_ = devStateSvc.Save(devicestate.DeviceIPv6State{DeviceID: d.ID, NetworkID: "home", Revision: 1})
	}
	_ = devStateSvc.Save(devicestate.DeviceIPv6State{
		DeviceID:       "vps-hk-ok",
		NetworkID:      "home",
		Revision:       2,
		DesiredAddress: "2a12:bec0:168:166::",
	})
	_ = devStateSvc.Save(devicestate.DeviceIPv6State{
		DeviceID:       "vps-hk-fail",
		NetworkID:      "home",
		Revision:       2,
		DesiredAddress: "2a12:bec0:168:167::",
	})

	var cpRev uint64
	create := func(devID, fqdn string, rtype domainbinding.RecordType, target string) domainbinding.Binding {
		t.Helper()
		b, err := bindingSvc.Create(ctx, domainbinding.CreateCommand{
			SourceType:       domainbinding.SourceDevice,
			SourceID:         devID,
			OwnerUserID:      "admin",
			FQDN:             fqdn,
			RecordType:       rtype,
			TargetFQDN:       target,
			ExpectedRevision: cpRev,
			TTL:              120,
		})
		if err != nil {
			t.Fatal(err)
		}
		cpRev = b.ControlPlaneRevision
		return b
	}

	_ = create("dev-cname-only", "app.rokilai.online", domainbinding.RecordTypeCNAME, "rokilai.online")
	dis := create("dev-cname-only", "dis.rokilai.online", domainbinding.RecordTypeAAAA, "")
	if dis, err := bindingSvc.Disable(ctx, dis.BindingID, dis.Revision); err != nil {
		t.Fatal(err)
	} else {
		cpRev = dis.ControlPlaneRevision
	}

	bOK := create("vps-hk-ok", "vps-hk.rokilai.online", domainbinding.RecordTypeAAAA, "")
	if _, err := bindingSvc.RecordObservation(ctx, bOK, domainbinding.RecordObservation{
		Exists: true, RecordID: "rec-ok", RecordType: domainbinding.RecordTypeAAAA, IPv6: "2a12:bec0:168:166::", TTL: 120,
	}, domainbinding.RuntimeSynced, ""); err != nil {
		t.Fatal(err)
	}
	taskOK, err := bindingSvc.QueueDesiredAddress(ctx, bOK.BindingID, bOK.Revision, "2a12:bec0:168:166::")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bindingSvc.MarkTaskSyncing(ctx, taskOK.TaskID); err != nil {
		t.Fatal(err)
	}
	if err := bindingSvc.CompleteTask(ctx, taskOK.TaskID, domainbinding.RecordObservation{
		Exists: true, RecordID: "rec-ok", RecordType: domainbinding.RecordTypeAAAA, IPv6: "2a12:bec0:168:166::", TTL: 120,
	}, nil); err != nil {
		t.Fatal(err)
	}

	bFail := create("vps-hk-fail", "vps-fail.rokilai.online", domainbinding.RecordTypeAAAA, "")
	if _, err := bindingSvc.RecordObservation(ctx, bFail, domainbinding.RecordObservation{RecordType: domainbinding.RecordTypeAAAA}, domainbinding.RuntimeFailed, "cloudflare api error"); err != nil {
		t.Fatal(err)
	}
	_ = create("dev-no-ip", "noip.rokilai.online", domainbinding.RecordTypeAAAA, "")

	adapters := &serverHealthAdapters{
		reg:            reg,
		devState:       devStateSvc,
		prefixState:    prefSvc,
		ddnsSvc:        ddnsSvc,
		domainBindings: bindingSvc,
	}

	eval := func(devID string) (*health.DDNSDeviceState, health.HealthSnapshot) {
		t.Helper()
		st, err := adapters.GetDeviceDDNSState(ctx, devID)
		if err != nil {
			t.Fatalf("%s GetDeviceDDNSState: %v", devID, err)
		}
		snap, _ := health.Evaluate(health.DefaultEvaluatorConfig(), health.EvaluationInput{
			Device:    &health.DeviceFactSummary{ID: devID, Connected: true, SyncStatus: "synced", LastSeenAt: now},
			DDNSState: st,
		})
		return st, snap
	}

	if st, snap := eval("dev-unconfigured"); st.Enabled || snap.Status != health.StatusHealthy {
		t.Fatalf("dev-unconfigured: st=%+v snap=%+v", st, snap)
	}
	if st, snap := eval("dev-cname-only"); st.Enabled || snap.Status != health.StatusHealthy {
		t.Fatalf("dev-cname-only: st=%+v snap=%+v", st, snap)
	}
	if st, snap := eval("vps-hk-ok"); !st.Enabled || st.PrefixStale || st.DesiredIPv6 != "2a12:bec0:168:166::" || st.AppliedIPv6 != "2a12:bec0:168:166::" || snap.Status != health.StatusHealthy {
		t.Fatalf("vps-hk-ok: st=%+v snap=%+v", st, snap)
	}
	if st, snap := eval("vps-hk-fail"); !st.Enabled || st.SyncStatus != "failed" || snap.Status != health.StatusDegraded || len(snap.Reasons) == 0 || snap.Reasons[0].Code != "ddns_sync_failed" {
		t.Fatalf("vps-hk-fail: st=%+v snap=%+v", st, snap)
	}
	if st, snap := eval("dev-no-ip"); !st.Enabled || snap.Status != health.StatusDegraded || len(snap.Reasons) == 0 || snap.Reasons[0].Code != "ddns_no_valid_address" {
		t.Fatalf("dev-no-ip: st=%+v snap=%+v", st, snap)
	}
}
