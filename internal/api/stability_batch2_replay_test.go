package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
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
	"homeagent/internal/upgradeplan"
	"homeagent/internal/versionstatus"
)

func TestUpgradeRestartIdempotentReplayDoesNotLockDevice(t *testing.T) {
	// Subcase A: single-device /api/v1/devices/{id}/upgrade after restart (succeeded & interrupted commands).
	dir := t.TempDir()
	reg, err := registry.Open(filepath.Join(dir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, dev := range []device.Device{
		{ID: "dev-r-ok", Hostname: "r-ok", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA", ControlProtocols: []int{1}},
		{ID: "dev-r-int", Hostname: "r-int", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA", ControlProtocols: []int{1}},
	} {
		if _, err := reg.Save(dev); err != nil {
			t.Fatal(err)
		}
	}
	b1 := broker.New()
	_, unsubOk1 := b1.Subscribe("dev-r-ok")
	defer unsubOk1()
	_, unsubInt1 := b1.Subscribe("dev-r-int")
	defer unsubInt1()

	cmdPath := filepath.Join(dir, "commands.json")
	cmdRepo1, err := commandfile.Open(cmdPath)
	if err != nil {
		t.Fatal(err)
	}
	s1 := &Server{
		Registry:      reg,
		Broker:        b1,
		Commands:      command.NewService(cmdRepo1, nil),
		UpgradePlans:  upgradeplan.NewService(),
		Token:         "admin-token",
		UpgradeSource: "local",
		Log:           slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	h1 := s1.Handler()

	upgradeBody := `{"target_version":"v0.7.0","url":"https://example.com/agent.bin","sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`
	sendUpgrade := func(h http.Handler, devID, idemKey string) (int, map[string]any) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/devices/"+devID+"/upgrade", strings.NewReader(upgradeBody))
		req.Header.Set("Authorization", "Bearer admin-token")
		req.Header.Set("Content-Type", "application/json")
		if idemKey != "" {
			req.Header.Set("Idempotency-Key", idemKey)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var decoded map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &decoded)
		return w.Code, decoded
	}

	c1, r1 := sendUpgrade(h1, "dev-r-ok", "restart-ok-1")
	if c1 != http.StatusOK {
		t.Fatalf("first upgrade ok status=%d resp=%v", c1, r1)
	}
	cmdOK1, _ := r1["command_id"].(string)
	if ackCode, _ := sendTestAck(t, h1, "dev-r-ok", map[string]any{"command_id": cmdOK1, "module": "upgrade", "status": "succeeded"}); ackCode != http.StatusOK {
		t.Fatalf("ack ok status=%d", ackCode)
	}

	cInt1, rInt1 := sendUpgrade(h1, "dev-r-int", "restart-int-1")
	if cInt1 != http.StatusOK {
		t.Fatalf("first upgrade int status=%d resp=%v", cInt1, rInt1)
	}

	// Simulate server restart: reopen persisted commands, interrupt incomplete commands, start with empty UpgradePlans.
	cmdRepo2, err := commandfile.Open(cmdPath)
	if err != nil {
		t.Fatal(err)
	}
	cmdSvc2 := command.NewService(cmdRepo2, nil)
	if _, err := cmdSvc2.InterruptNonTerminal(); err != nil {
		t.Fatal(err)
	}
	b2 := broker.New()
	_, unsubOk2 := b2.Subscribe("dev-r-ok")
	defer unsubOk2()
	_, unsubInt2 := b2.Subscribe("dev-r-int")
	defer unsubInt2()
	plans2 := upgradeplan.NewService()
	s2 := &Server{
		Registry:      reg,
		Broker:        b2,
		Commands:      cmdSvc2,
		UpgradePlans:  plans2,
		Token:         "admin-token",
		UpgradeSource: "local",
		Log:           slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	h2 := s2.Handler()

	// Replay old succeeded request -> must reconcile plan to terminal succeeded & unlock subsequent upgrades.
	cReplayOK, rReplayOK := sendUpgrade(h2, "dev-r-ok", "restart-ok-1")
	if cReplayOK != http.StatusOK || rReplayOK["plan_stage"] != string(upgradeplan.StageSucceeded) {
		t.Fatalf("replay succeeded expected terminal plan_stage=succeeded, got status=%d resp=%v", cReplayOK, rReplayOK)
	}
	if _, err := plans2.GetActivePlanByDevice("dev-r-ok"); err != upgradeplan.ErrPlanNotFound {
		t.Fatalf("expected no active plan after succeeded replay, got err=%v", err)
	}
	cNextOK, rNextOK := sendUpgrade(h2, "dev-r-ok", "restart-ok-2")
	if cNextOK != http.StatusOK || rNextOK["command_id"] == cmdOK1 {
		t.Fatalf("subsequent upgrade after replay must succeed, got status=%d resp=%v", cNextOK, rNextOK)
	}

	// Replay old interrupted request -> must reconcile plan to terminal failed & unlock subsequent upgrades.
	cReplayInt, rReplayInt := sendUpgrade(h2, "dev-r-int", "restart-int-1")
	if cReplayInt != http.StatusOK || rReplayInt["plan_stage"] != string(upgradeplan.StageFailed) {
		t.Fatalf("replay interrupted expected terminal plan_stage=failed, got status=%d resp=%v", cReplayInt, rReplayInt)
	}
	if _, err := plans2.GetActivePlanByDevice("dev-r-int"); err != upgradeplan.ErrPlanNotFound {
		t.Fatalf("expected no active plan after interrupted replay, got err=%v", err)
	}
	cNextInt, rNextInt := sendUpgrade(h2, "dev-r-int", "restart-int-2")
	if cNextInt != http.StatusOK || rNextInt["command_id"] == "" {
		t.Fatalf("subsequent upgrade after interrupted replay must succeed, got status=%d resp=%v", cNextInt, rNextInt)
	}

	// Subcase B: v2 /api/v2/devices/upgrade-batch after restart with empty UpgradePlans.
	rawHash := strings.Repeat("b", 64)
	mockGitHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/RokiLai/home-agent/releases" {
			_ = json.NewEncoder(w).Encode([]githubrelease.Release{{ID: 31, TagName: "agent-v0.7.0", Assets: apiTestReleaseAssets(githubrelease.ComponentAgent)}})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/homeagent-agent-linux-arm64.sha256") {
			_, _ = fmt.Fprintf(w, "%s  homeagent-agent-linux-arm64\n", rawHash)
			return
		}
		http.NotFound(w, r)
	}))
	defer mockGitHub.Close()

	v2Dir := t.TempDir()
	ghClient := githubrelease.NewClient(githubrelease.Config{Repo: "RokiLai/home-agent", APIBase: mockGitHub.URL, DownloadBaseURL: mockGitHub.URL})
	verSvc, err := versionstatus.NewService(ghClient, versionstatus.FileRepository{Path: filepath.Join(v2Dir, "versions.json")}, "v0.6.14", time.Now)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := verSvc.Refresh(context.Background(), githubrelease.ComponentAgent, true)
	if err != nil {
		t.Fatal(err)
	}
	v2Reg, err := registry.Open(filepath.Join(v2Dir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v2Reg.Save(device.Device{ID: "dev-r-v2", Hostname: "rv2", AgentVersion: "v0.6.14", OS: "linux", Arch: "arm64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA", ControlProtocols: []int{1}}); err != nil {
		t.Fatal(err)
	}
	v2Broker1 := broker.New()
	_, unsubV2A := v2Broker1.Subscribe("dev-r-v2")
	defer unsubV2A()
	v2CmdPath := filepath.Join(v2Dir, "commands.json")
	v2Repo1, err := commandfile.Open(v2CmdPath)
	if err != nil {
		t.Fatal(err)
	}
	v2S1 := &Server{
		Token:               "admin-token",
		Registry:            v2Reg,
		Broker:              v2Broker1,
		Commands:            command.NewService(v2Repo1, nil),
		UpgradePlans:        upgradeplan.NewService(),
		VersionStatus:       verSvc,
		GitHubReleaseClient: ghClient,
		UpgradeSource:       "github",
	}
	v2H1 := v2S1.Handler()
	v2Body := fmt.Sprintf(`{"snapshot_id":%q,"device_ids":["dev-r-v2"]}`, snap.SnapshotID)
	v2Req1 := httptest.NewRequest(http.MethodPost, "/api/v2/devices/upgrade-batch", strings.NewReader(v2Body))
	v2Req1.Header.Set("Authorization", "Bearer admin-token")
	v2Req1.Header.Set("Idempotency-Key", "restart-v2-1")
	v2W1 := httptest.NewRecorder()
	v2H1.ServeHTTP(v2W1, v2Req1)
	if v2W1.Code != http.StatusAccepted {
		t.Fatalf("v2 initial batch status=%d: %s", v2W1.Code, v2W1.Body.String())
	}
	var v2InitResp struct {
		DeviceResults []struct {
			CommandID string `json:"command_id"`
		} `json:"device_results"`
	}
	_ = json.Unmarshal(v2W1.Body.Bytes(), &v2InitResp)
	if len(v2InitResp.DeviceResults) != 1 || v2InitResp.DeviceResults[0].CommandID == "" {
		t.Fatalf("missing v2 command_id: %s", v2W1.Body.String())
	}
	if ackCode, _ := sendTestAck(t, v2H1, "dev-r-v2", map[string]any{"command_id": v2InitResp.DeviceResults[0].CommandID, "module": "upgrade", "status": "succeeded"}); ackCode != http.StatusOK {
		t.Fatalf("v2 ack status=%d", ackCode)
	}

	// Simulate restart on v2 server.
	v2Repo2, err := commandfile.Open(v2CmdPath)
	if err != nil {
		t.Fatal(err)
	}
	v2Plans2 := upgradeplan.NewService()
	v2Broker2 := broker.New()
	_, unsubV2B := v2Broker2.Subscribe("dev-r-v2")
	defer unsubV2B()
	v2S2 := &Server{
		Token:               "admin-token",
		Registry:            v2Reg,
		Broker:              v2Broker2,
		Commands:            command.NewService(v2Repo2, nil),
		UpgradePlans:        v2Plans2,
		VersionStatus:       verSvc,
		GitHubReleaseClient: ghClient,
		UpgradeSource:       "github",
	}
	v2H2 := v2S2.Handler()

	v2Replay := httptest.NewRequest(http.MethodPost, "/api/v2/devices/upgrade-batch", strings.NewReader(v2Body))
	v2Replay.Header.Set("Authorization", "Bearer admin-token")
	v2Replay.Header.Set("Idempotency-Key", "restart-v2-1")
	v2WReplay := httptest.NewRecorder()
	v2H2.ServeHTTP(v2WReplay, v2Replay)
	if v2WReplay.Code != http.StatusAccepted {
		t.Fatalf("v2 replay after restart status=%d: %s", v2WReplay.Code, v2WReplay.Body.String())
	}
	if _, err := v2Plans2.GetActivePlanByDevice("dev-r-v2"); err != upgradeplan.ErrPlanNotFound {
		t.Fatalf("v2 replay after restart left active plan locking device: err=%v", err)
	}

	v2Next := httptest.NewRequest(http.MethodPost, "/api/v2/devices/upgrade-batch", strings.NewReader(v2Body))
	v2Next.Header.Set("Authorization", "Bearer admin-token")
	v2Next.Header.Set("Idempotency-Key", "restart-v2-2")
	v2WNext := httptest.NewRecorder()
	v2H2.ServeHTTP(v2WNext, v2Next)
	if v2WNext.Code != http.StatusAccepted {
		t.Fatalf("subsequent v2 batch after restart replay failed: status=%d: %s", v2WNext.Code, v2WNext.Body.String())
	}
}
