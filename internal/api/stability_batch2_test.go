package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"homeagent/internal/broker"
	"homeagent/internal/command"
	commandfile "homeagent/internal/command/file"
	"homeagent/internal/device"
	"homeagent/internal/registry"
	"homeagent/internal/upgradeplan"
)

type apiBatch2Clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *apiBatch2Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *apiBatch2Clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func setupBatch2UpgradeServer(t *testing.T, clk command.Clock, devices ...device.Device) (*Server, http.Handler, *registry.Registry, *broker.Broker, *command.Service, *upgradeplan.Service) {
	t.Helper()
	dir := t.TempDir()
	reg, err := registry.Open(filepath.Join(dir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range devices {
		if _, err := reg.Save(d); err != nil {
			t.Fatal(err)
		}
	}
	b := broker.New()
	cmdRepo, err := commandfile.Open(filepath.Join(dir, "commands.json"))
	if err != nil {
		t.Fatal(err)
	}
	cmdSvc := command.NewService(cmdRepo, clk)
	plans := upgradeplan.NewService()
	s := &Server{
		Registry:     reg,
		Broker:       b,
		Commands:     cmdSvc,
		UpgradePlans: plans,
		CommandTimeouts: map[command.Kind]command.TimeoutPolicy{
			command.KindUpgrade:  {Accept: 2 * time.Second, Finish: 10 * time.Second},
			command.KindShutdown: {Accept: 2 * time.Second, Finish: 10 * time.Second},
		},
		Token:         "admin-token",
		UpgradeSource: "local",
		Log:           slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	return s, s.Handler(), reg, b, cmdSvc, plans
}

func triggerTestUpgrade(t *testing.T, h http.Handler, deviceID, version string) (int, map[string]any) {
	t.Helper()
	body := fmt.Sprintf(`{"target_version":%q,"url":"https://example.com/agent.bin","sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`, version)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/devices/"+deviceID+"/upgrade", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer admin-token")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var decoded map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &decoded)
	return w.Code, decoded
}

func sendTestAck(t *testing.T, h http.Handler, deviceID string, payload map[string]any) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/devices/"+deviceID+"/ack", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer admin-token")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var decoded map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &decoded)
	return w.Code, decoded
}

func TestUpgradePlan_SingleHopSuccessTerminatesPlan(t *testing.T) {
	_, h, _, b, _, plans := setupBatch2UpgradeServer(t, nil,
		device.Device{ID: "dev-u1", Hostname: "u1", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA", ControlProtocols: []int{1}},
		device.Device{ID: "dev-u2", Hostname: "u2", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA", ControlProtocols: []int{1}},
	)

	// Subcase A: tracked command v1 succeeded ACK terminates plan and allows next upgrade.
	_, unsub1 := b.Subscribe("dev-u1")
	defer unsub1()

	code, resp := triggerTestUpgrade(t, h, "dev-u1", "v0.7.0")
	if code != http.StatusOK {
		t.Fatalf("first upgrade status=%d resp=%v", code, resp)
	}
	cmdID, _ := resp["command_id"].(string)
	planID1, _ := resp["plan_id"].(string)
	if cmdID == "" || planID1 == "" {
		t.Fatalf("expected command_id and plan_id, got %v", resp)
	}

	if ackCode, _ := sendTestAck(t, h, "dev-u1", map[string]any{"command_id": cmdID, "module": "upgrade", "status": "accepted"}); ackCode != http.StatusOK {
		t.Fatalf("accepted ack status=%d", ackCode)
	}
	if ackCode, _ := sendTestAck(t, h, "dev-u1", map[string]any{"command_id": cmdID, "module": "upgrade", "status": "succeeded"}); ackCode != http.StatusOK {
		t.Fatalf("succeeded ack status=%d", ackCode)
	}

	p1, err := plans.GetPlan(planID1)
	if err != nil || p1.Stage != upgradeplan.StageSucceeded {
		t.Fatalf("expected plan %s succeeded, got %+v err=%v", planID1, p1, err)
	}

	code2, resp2 := triggerTestUpgrade(t, h, "dev-u1", "v0.7.1")
	if code2 != http.StatusOK || resp2["plan_id"] == planID1 {
		t.Fatalf("retry upgrade after single-hop success failed: status=%d resp=%v", code2, resp2)
	}

	// Subcase B: legacy upgrade ACK without command_id also terminates active plan.
	legacyPlan, created, err := plans.CreatePlan(upgradeplan.CreatePlanRequest{DeviceID: "dev-u2", TargetVersion: "v0.7.0"})
	if err != nil || !created {
		t.Fatalf("create legacy plan: created=%v err=%v", created, err)
	}
	if ackCode, _ := sendTestAck(t, h, "dev-u2", map[string]any{"module": "upgrade", "status": "upgraded"}); ackCode != http.StatusOK {
		t.Fatalf("legacy upgrade ack status=%d", ackCode)
	}
	gotLegacy, err := plans.GetPlan(legacyPlan.PlanID)
	if err != nil || gotLegacy.Stage != upgradeplan.StageSucceeded {
		t.Fatalf("legacy upgrade ACK did not terminate plan: %+v err=%v", gotLegacy, err)
	}
}

func TestUpgradePlan_FailureAllowsRetry(t *testing.T) {
	_, h, _, b, _, plans := setupBatch2UpgradeServer(t, nil,
		device.Device{ID: "dev-u3", Hostname: "u3", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA", ControlProtocols: []int{1}},
	)
	_, unsub := b.Subscribe("dev-u3")
	defer unsub()

	code, resp := triggerTestUpgrade(t, h, "dev-u3", "v0.7.0")
	if code != http.StatusOK {
		t.Fatalf("upgrade status=%d resp=%v", code, resp)
	}
	cmdID, _ := resp["command_id"].(string)
	planID1, _ := resp["plan_id"].(string)

	if ackCode, _ := sendTestAck(t, h, "dev-u3", map[string]any{
		"command_id":    cmdID,
		"module":        "upgrade",
		"status":        "failed",
		"error_code":    "checksum_mismatch",
		"error_message": "bad sha256",
	}); ackCode != http.StatusOK {
		t.Fatalf("failed ack status=%d", ackCode)
	}

	p1, err := plans.GetPlan(planID1)
	if err != nil || p1.Stage != upgradeplan.StageFailed || p1.FailureReason != "checksum_mismatch" {
		t.Fatalf("expected plan failed with checksum_mismatch, got %+v err=%v", p1, err)
	}

	code2, resp2 := triggerTestUpgrade(t, h, "dev-u3", "v0.7.0")
	if code2 != http.StatusOK || resp2["plan_id"] == planID1 {
		t.Fatalf("retry upgrade after failure must succeed with a new plan, got status=%d resp=%v", code2, resp2)
	}
}

func TestUpgradePlan_CancelTimeoutPrepareFailureAndLateCommitReady(t *testing.T) {
	clk := &apiBatch2Clock{now: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)}
	_, h, _, b, cmdSvc, plans := setupBatch2UpgradeServer(t, clk,
		device.Device{ID: "dev-c", Hostname: "c", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA", ControlProtocols: []int{1}},
		device.Device{ID: "dev-t", Hostname: "t", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA", ControlProtocols: []int{1}},
		device.Device{ID: "dev-p", Hostname: "p", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA", ControlProtocols: []int{1}},
		device.Device{ID: "dev-v2", Hostname: "v2", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA", ControlProtocols: []int{1, 2}},
	)

	// 1. Cancel command terminates active UpgradePlan and frees retry.
	_, unsubC := b.Subscribe("dev-c")
	defer unsubC()
	code, resp := triggerTestUpgrade(t, h, "dev-c", "v0.7.0")
	if code != http.StatusOK {
		t.Fatalf("upgrade dev-c status=%d", code)
	}
	cmdID, _ := resp["command_id"].(string)
	planID, _ := resp["plan_id"].(string)

	cancelReq := httptest.NewRequest(http.MethodPost, "/api/v1/commands/"+cmdID+"/cancel", nil)
	cancelReq.Header.Set("Authorization", "Bearer admin-token")
	wCancel := httptest.NewRecorder()
	h.ServeHTTP(wCancel, cancelReq)
	if wCancel.Code != http.StatusOK {
		t.Fatalf("cancelCommand status=%d: %s", wCancel.Code, wCancel.Body.String())
	}
	if p, err := plans.GetPlan(planID); err != nil || p.Stage != upgradeplan.StageCanceled {
		t.Fatalf("expected canceled plan, got %+v err=%v", p, err)
	}
	if retryCode, _ := triggerTestUpgrade(t, h, "dev-c", "v0.7.1"); retryCode != http.StatusOK {
		t.Fatalf("retry after cancel failed: %d", retryCode)
	}

	// 2. Command timeout via Expire triggers SetOnExpired and terminates active plan.
	_, unsubT := b.Subscribe("dev-t")
	defer unsubT()
	code, resp = triggerTestUpgrade(t, h, "dev-t", "v0.7.0")
	if code != http.StatusOK {
		t.Fatalf("upgrade dev-t status=%d", code)
	}
	timeoutPlanID, _ := resp["plan_id"].(string)
	clk.advance(5 * time.Second)
	n, err := cmdSvc.Expire(16)
	if err != nil || n == 0 {
		t.Fatalf("Expire = (%d, %v)", n, err)
	}
	if p, err := plans.GetPlan(timeoutPlanID); err != nil || p.Stage != upgradeplan.StageFailed || p.FailureReason != "command_timeout" {
		t.Fatalf("expected command_timeout plan failure, got %+v err=%v", p, err)
	}
	if retryCode, _ := triggerTestUpgrade(t, h, "dev-t", "v0.7.1"); retryCode != http.StatusOK {
		t.Fatalf("retry after timeout failed: %d", retryCode)
	}

	// 3. prepareCommand conflict (active shutdown) must fail the created UpgradePlan rather than leaking it.
	_, unsubP := b.Subscribe("dev-p")
	defer unsubP()
	shutReq := httptest.NewRequest(http.MethodPost, "/api/v1/devices/dev-p/shutdown", nil)
	shutReq.Header.Set("Authorization", "Bearer admin-token")
	wShut := httptest.NewRecorder()
	h.ServeHTTP(wShut, shutReq)
	if wShut.Code != http.StatusOK {
		t.Fatalf("shutdown status=%d: %s", wShut.Code, wShut.Body.String())
	}
	conflictCode, _ := triggerTestUpgrade(t, h, "dev-p", "v0.7.0")
	if conflictCode != http.StatusConflict {
		t.Fatalf("expected 409 when shutdown in progress, got %d", conflictCode)
	}
	if _, err := plans.GetActivePlanByDevice("dev-p"); err != upgradeplan.ErrPlanNotFound {
		t.Fatalf("expected no active leaked plan after prepareCommand failure, got err=%v", err)
	}

	// 4. commit_ready ACK on a canceled command must return non-200 (202 late audit) rather than 200 committed.
	_, unsubV2 := b.Subscribe("dev-v2")
	defer unsubV2()
	codeV2, respV2 := triggerTestUpgrade(t, h, "dev-v2", "v0.7.0")
	if codeV2 != http.StatusOK {
		t.Fatalf("upgrade dev-v2 status=%d", codeV2)
	}
	cmdV2, _ := respV2["command_id"].(string)
	cancelV2 := httptest.NewRequest(http.MethodPost, "/api/v1/commands/"+cmdV2+"/cancel", nil)
	cancelV2.Header.Set("Authorization", "Bearer admin-token")
	wCancelV2 := httptest.NewRecorder()
	h.ServeHTTP(wCancelV2, cancelV2)
	if wCancelV2.Code != http.StatusOK {
		t.Fatalf("cancel dev-v2 status=%d", wCancelV2.Code)
	}
	commitCode, commitResp := sendTestAck(t, h, "dev-v2", map[string]any{
		"command_id": cmdV2,
		"module":     "upgrade",
		"status":     "progress",
		"phase":      "commit_ready",
	})
	if commitCode != http.StatusAccepted {
		t.Fatalf("expected 202 accepted_for_audit on canceled commit_ready, got %d resp=%v", commitCode, commitResp)
	}
}
