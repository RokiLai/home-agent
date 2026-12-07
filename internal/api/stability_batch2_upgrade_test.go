package api

import (
	"context"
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
	"homeagent/internal/upgradeplan"
	"homeagent/internal/versionstatus"
)

func TestUpgradePlan_StaleDuplicateAckDoesNotTerminateNewPlan(t *testing.T) {
	_, h, _, b, _, plans := setupBatch2UpgradeServer(t, nil,
		device.Device{ID: "dev-dup-ok", Hostname: "ok", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA", ControlProtocols: []int{1}},
		device.Device{ID: "dev-dup-fail", Hostname: "fail", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA", ControlProtocols: []int{1}},
		device.Device{ID: "dev-dup-commit", Hostname: "v2", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA", ControlProtocols: []int{1, 2}},
	)

	for _, id := range []string{"dev-dup-ok", "dev-dup-fail", "dev-dup-commit"} {
		_, unsub := b.Subscribe(id)
		defer unsub()
	}

	// Case 1: duplicate succeeded ACK from upgrade 1 must not succeed upgrade 2.
	code1, resp1 := triggerTestUpgrade(t, h, "dev-dup-ok", "v0.7.0")
	if code1 != http.StatusOK {
		t.Fatalf("upgrade 1 status=%d resp=%v", code1, resp1)
	}
	cmd1, _ := resp1["command_id"].(string)
	plan1, _ := resp1["plan_id"].(string)
	if ackCode, _ := sendTestAck(t, h, "dev-dup-ok", map[string]any{"command_id": cmd1, "module": "upgrade", "status": "succeeded"}); ackCode != http.StatusOK {
		t.Fatalf("first succeeded ack status=%d", ackCode)
	}
	code2, resp2 := triggerTestUpgrade(t, h, "dev-dup-ok", "v0.7.1")
	if code2 != http.StatusOK {
		t.Fatalf("upgrade 2 status=%d resp=%v", code2, resp2)
	}
	cmd2, _ := resp2["command_id"].(string)
	plan2, _ := resp2["plan_id"].(string)
	if plan2 == plan1 || cmd2 == cmd1 {
		t.Fatalf("expected new plan/command, got %v vs %v", resp2, resp1)
	}

	if ackCode, _ := sendTestAck(t, h, "dev-dup-ok", map[string]any{"command_id": cmd1, "module": "upgrade", "status": "succeeded"}); ackCode != http.StatusOK {
		t.Fatalf("stale duplicate succeeded ack status=%d", ackCode)
	}
	p2, err := plans.GetPlan(plan2)
	if err != nil || p2.Stage.Terminal() {
		t.Fatalf("stale duplicate succeeded ACK terminated new plan %s: %+v err=%v", plan2, p2, err)
	}
	if ackCode, _ := sendTestAck(t, h, "dev-dup-ok", map[string]any{"command_id": cmd2, "module": "upgrade", "status": "succeeded"}); ackCode != http.StatusOK {
		t.Fatalf("current cmd2 succeeded ack status=%d", ackCode)
	}
	if p2After, _ := plans.GetPlan(plan2); p2After.Stage != upgradeplan.StageSucceeded {
		t.Fatalf("expected plan2 succeeded after cmd2 ACK, got %+v", p2After)
	}

	// Case 2: duplicate failed ACK from upgrade 1 must not fail upgrade 2.
	fCode1, fResp1 := triggerTestUpgrade(t, h, "dev-dup-fail", "v0.7.0")
	if fCode1 != http.StatusOK {
		t.Fatalf("fail upgrade 1 status=%d", fCode1)
	}
	fCmd1, _ := fResp1["command_id"].(string)
	failAck := map[string]any{"command_id": fCmd1, "module": "upgrade", "status": "failed", "error_code": "checksum_mismatch"}
	if ackCode, _ := sendTestAck(t, h, "dev-dup-fail", failAck); ackCode != http.StatusOK {
		t.Fatalf("first fail ack status=%d", ackCode)
	}
	fCode2, fResp2 := triggerTestUpgrade(t, h, "dev-dup-fail", "v0.7.1")
	if fCode2 != http.StatusOK {
		t.Fatalf("fail upgrade 2 status=%d resp=%v", fCode2, fResp2)
	}
	fPlan2, _ := fResp2["plan_id"].(string)
	fCmd2, _ := fResp2["command_id"].(string)
	if ackCode, _ := sendTestAck(t, h, "dev-dup-fail", failAck); ackCode != http.StatusOK {
		t.Fatalf("stale duplicate fail ack status=%d", ackCode)
	}
	if got, _ := plans.GetPlan(fPlan2); got.Stage.Terminal() {
		t.Fatalf("stale duplicate failed ACK terminated new plan %s: %+v", fPlan2, got)
	}
	if ackCode, _ := sendTestAck(t, h, "dev-dup-fail", map[string]any{"command_id": fCmd2, "module": "upgrade", "status": "succeeded"}); ackCode != http.StatusOK {
		t.Fatalf("current fCmd2 ack status=%d", ackCode)
	}
	if got, _ := plans.GetPlan(fPlan2); got.Stage != upgradeplan.StageSucceeded {
		t.Fatalf("expected fPlan2 succeeded, got %+v", got)
	}

	// Case 3: duplicate commit_ready ACK from upgrade 1 must not terminate upgrade 2.
	cCode1, cResp1 := triggerTestUpgrade(t, h, "dev-dup-commit", "v0.7.0")
	if cCode1 != http.StatusOK {
		t.Fatalf("commit upgrade 1 status=%d", cCode1)
	}
	cCmd1, _ := cResp1["command_id"].(string)
	commitAck := map[string]any{"command_id": cCmd1, "module": "upgrade", "status": "progress", "phase": "commit_ready"}
	if ackCode, _ := sendTestAck(t, h, "dev-dup-commit", commitAck); ackCode != http.StatusOK {
		t.Fatalf("first commit_ready ack status=%d", ackCode)
	}
	cCode2, cResp2 := triggerTestUpgrade(t, h, "dev-dup-commit", "v0.7.1")
	if cCode2 != http.StatusOK {
		t.Fatalf("commit upgrade 2 status=%d resp=%v", cCode2, cResp2)
	}
	cPlan2, _ := cResp2["plan_id"].(string)
	cCmd2, _ := cResp2["command_id"].(string)
	if ackCode, _ := sendTestAck(t, h, "dev-dup-commit", commitAck); ackCode != http.StatusOK {
		t.Fatalf("stale duplicate commit_ready ack status=%d", ackCode)
	}
	if got, _ := plans.GetPlan(cPlan2); got.Stage.Terminal() {
		t.Fatalf("stale duplicate commit_ready ACK terminated new plan %s: %+v", cPlan2, got)
	}
	if ackCode, _ := sendTestAck(t, h, "dev-dup-commit", map[string]any{"command_id": cCmd2, "module": "upgrade", "status": "progress", "phase": "commit_ready"}); ackCode != http.StatusOK {
		t.Fatalf("current cCmd2 commit_ready ack status=%d", ackCode)
	}
	if got, _ := plans.GetPlan(cPlan2); got.Stage != upgradeplan.StageSucceeded {
		t.Fatalf("expected cPlan2 succeeded, got %+v", got)
	}
}

func TestUpgradeAll_IdempotentRetryPreservesDispatchedCommand(t *testing.T) {
	// Subcase A: v1 /api/v1/devices/upgrade-all with Idempotency-Key retry preserves live command.
	_, h, _, b, cmdSvc, _ := setupBatch2UpgradeServer(t, nil,
		device.Device{ID: "dev-batch-v1", Hostname: "b1", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA", ControlProtocols: []int{1}},
	)
	ch1, unsub1 := b.Subscribe("dev-batch-v1")
	defer unsub1()

	v1Body := `{"target_version":"v0.7.0","url":"https://example.com/agent.bin","sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`
	req1 := httptest.NewRequest(http.MethodPost, "/api/v1/devices/upgrade-all", strings.NewReader(v1Body))
	req1.Header.Set("Authorization", "Bearer admin-token")
	req1.Header.Set("Idempotency-Key", "batch-v1-idem")
	w1 := httptest.NewRecorder()
	h.ServeHTTP(w1, req1)
	if w1.Code != http.StatusOK {
		t.Fatalf("v1 first status=%d: %s", w1.Code, w1.Body.String())
	}
	select {
	case ev := <-ch1:
		if ev.Type != "upgrade" {
			t.Fatalf("unexpected event type %q", ev.Type)
		}
	case <-time.After(time.Second):
		t.Fatal("expected upgrade event on first v1 batch call")
	}

	var resp1 struct {
		OverallStatus string `json:"overall_status"`
		DeviceResults []struct {
			DeviceID  string `json:"device_id"`
			Status    string `json:"status"`
			CommandID string `json:"command_id"`
		} `json:"device_results"`
	}
	if err := json.Unmarshal(w1.Body.Bytes(), &resp1); err != nil {
		t.Fatal(err)
	}
	if resp1.OverallStatus != "all_dispatched" || len(resp1.DeviceResults) != 1 || resp1.DeviceResults[0].CommandID == "" {
		t.Fatalf("unexpected v1 first response: %+v", resp1)
	}
	cmdID1 := resp1.DeviceResults[0].CommandID

	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/devices/upgrade-all", strings.NewReader(v1Body))
	req2.Header.Set("Authorization", "Bearer admin-token")
	req2.Header.Set("Idempotency-Key", "batch-v1-idem")
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("v1 retry status=%d: %s", w2.Code, w2.Body.String())
	}
	select {
	case ev := <-ch1:
		t.Fatalf("idempotent retry must not republish SSE event, got %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
	var resp2 struct {
		OverallStatus string `json:"overall_status"`
		DeviceResults []struct {
			DeviceID  string `json:"device_id"`
			Status    string `json:"status"`
			CommandID string `json:"command_id"`
		} `json:"device_results"`
	}
	if err := json.Unmarshal(w2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if resp2.OverallStatus != "all_dispatched" || len(resp2.DeviceResults) != 1 || resp2.DeviceResults[0].Status != "dispatched" || resp2.DeviceResults[0].CommandID != cmdID1 {
		t.Fatalf("unexpected v1 retry response: %+v", resp2)
	}
	if savedCmd, err := cmdSvc.Get(command.ID(cmdID1)); err != nil || savedCmd.Status != command.StatusDispatched {
		t.Fatalf("idempotent v1 retry altered command status: %+v err=%v", savedCmd, err)
	}

	// Subcase B: v2 /api/v2/devices/upgrade-batch with Idempotency-Key retry preserves command & plan.
	rawHash := strings.Repeat("a", 64)
	mockGitHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/RokiLai/home-agent/releases" {
			_ = json.NewEncoder(w).Encode([]githubrelease.Release{{ID: 21, TagName: "agent-v0.7.0", Assets: apiTestReleaseAssets(githubrelease.ComponentAgent)}})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/homeagent-agent-linux-arm64.sha256") {
			_, _ = fmt.Fprintf(w, "%s  homeagent-agent-linux-arm64\n", rawHash)
			return
		}
		http.NotFound(w, r)
	}))
	defer mockGitHub.Close()

	ghClient := githubrelease.NewClient(githubrelease.Config{Repo: "RokiLai/home-agent", APIBase: mockGitHub.URL, DownloadBaseURL: mockGitHub.URL})
	verSvc, err := versionstatus.NewService(ghClient, versionstatus.FileRepository{Path: filepath.Join(t.TempDir(), "versions.json")}, "v0.6.14", time.Now)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := verSvc.Refresh(context.Background(), githubrelease.ComponentAgent, true)
	if err != nil {
		t.Fatal(err)
	}
	reg2, err := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg2.Save(device.Device{ID: "dev-batch-v2", Hostname: "b2", AgentVersion: "v0.6.14", OS: "linux", Arch: "arm64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA", ControlProtocols: []int{1}}); err != nil {
		t.Fatal(err)
	}
	b2 := broker.New()
	ch2, unsub2 := b2.Subscribe("dev-batch-v2")
	defer unsub2()
	cmdRepo2, err := commandfile.Open(filepath.Join(t.TempDir(), "commands.json"))
	if err != nil {
		t.Fatal(err)
	}
	cmdSvc2 := command.NewService(cmdRepo2, nil)
	plans2 := upgradeplan.NewService()
	s2 := &Server{
		Token:               "admin-token",
		Registry:            reg2,
		Broker:              b2,
		Commands:            cmdSvc2,
		UpgradePlans:        plans2,
		VersionStatus:       verSvc,
		GitHubReleaseClient: ghClient,
		UpgradeSource:       "github",
	}
	h2 := s2.Handler()

	v2Body := fmt.Sprintf(`{"snapshot_id":%q,"device_ids":["dev-batch-v2"]}`, snap.SnapshotID)
	v2Req1 := httptest.NewRequest(http.MethodPost, "/api/v2/devices/upgrade-batch", strings.NewReader(v2Body))
	v2Req1.Header.Set("Authorization", "Bearer admin-token")
	v2Req1.Header.Set("Idempotency-Key", "batch-v2-idem")
	v2W1 := httptest.NewRecorder()
	h2.ServeHTTP(v2W1, v2Req1)
	if v2W1.Code != http.StatusAccepted {
		t.Fatalf("v2 first status=%d: %s", v2W1.Code, v2W1.Body.String())
	}
	select {
	case ev := <-ch2:
		if ev.Type != "upgrade" {
			t.Fatalf("unexpected v2 event type %q", ev.Type)
		}
	case <-time.After(time.Second):
		t.Fatal("expected upgrade event on first v2 batch call")
	}

	var v2Resp1 struct {
		OverallStatus string `json:"overall_status"`
		DeviceResults []struct {
			Status    string `json:"status"`
			CommandID string `json:"command_id"`
			PlanID    string `json:"plan_id"`
		} `json:"device_results"`
	}
	if err := json.Unmarshal(v2W1.Body.Bytes(), &v2Resp1); err != nil {
		t.Fatal(err)
	}
	if v2Resp1.OverallStatus != "all_dispatched" || len(v2Resp1.DeviceResults) != 1 || v2Resp1.DeviceResults[0].CommandID == "" || v2Resp1.DeviceResults[0].PlanID == "" {
		t.Fatalf("unexpected v2 first response: %+v", v2Resp1)
	}
	v2CmdID := v2Resp1.DeviceResults[0].CommandID
	v2PlanID := v2Resp1.DeviceResults[0].PlanID

	v2Req2 := httptest.NewRequest(http.MethodPost, "/api/v2/devices/upgrade-batch", strings.NewReader(v2Body))
	v2Req2.Header.Set("Authorization", "Bearer admin-token")
	v2Req2.Header.Set("Idempotency-Key", "batch-v2-idem")
	v2W2 := httptest.NewRecorder()
	h2.ServeHTTP(v2W2, v2Req2)
	if v2W2.Code != http.StatusAccepted {
		t.Fatalf("v2 retry status=%d: %s", v2W2.Code, v2W2.Body.String())
	}
	select {
	case ev := <-ch2:
		t.Fatalf("v2 idempotent retry must not republish SSE event, got %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
	var v2Resp2 struct {
		OverallStatus string `json:"overall_status"`
		DeviceResults []struct {
			Status    string `json:"status"`
			CommandID string `json:"command_id"`
			PlanID    string `json:"plan_id"`
		} `json:"device_results"`
	}
	if err := json.Unmarshal(v2W2.Body.Bytes(), &v2Resp2); err != nil {
		t.Fatal(err)
	}
	if v2Resp2.OverallStatus != "all_dispatched" || len(v2Resp2.DeviceResults) != 1 || v2Resp2.DeviceResults[0].Status != "dispatched" || v2Resp2.DeviceResults[0].CommandID != v2CmdID || v2Resp2.DeviceResults[0].PlanID != v2PlanID {
		t.Fatalf("unexpected v2 retry response: %+v", v2Resp2)
	}
	if savedCmd, err := cmdSvc2.Get(command.ID(v2CmdID)); err != nil || savedCmd.Status != command.StatusDispatched {
		t.Fatalf("idempotent v2 retry altered command status: %+v err=%v", savedCmd, err)
	}
	if savedPlan, err := plans2.GetPlan(v2PlanID); err != nil || savedPlan.Stage != upgradeplan.StageTargetPending || !savedPlan.MatchesCommand(v2CmdID) {
		t.Fatalf("idempotent v2 retry altered plan state: %+v err=%v", savedPlan, err)
	}
}
