package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"homeagent/internal/broker"
	"homeagent/internal/command"
	commandfile "homeagent/internal/command/file"
	"homeagent/internal/device"
	"homeagent/internal/githubrelease"
	"homeagent/internal/githubsync"
	"homeagent/internal/registry"
	"homeagent/internal/upgradeplan"
	"homeagent/internal/versionstatus"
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

func TestSSE_ReconnectDoesNotDuplicateRecoveredCommandAndCapsAt16(t *testing.T) {
	// Subcase A: reconnect with Last-Event-ID sends recovered queued command exactly once (no Replay + ch duplicate).
	dir := t.TempDir()
	reg, err := registry.Open(filepath.Join(dir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	dev := device.Device{
		ID:               "dev-sse",
		Hostname:         "sse",
		OS:               "linux",
		Arch:             "amd64",
		SSHUser:          "root",
		SSHPort:          22,
		PublicKey:        "ssh-ed25519 AAAA",
		ControlProtocols: []int{1},
	}
	if _, err := reg.Save(dev); err != nil {
		t.Fatal(err)
	}
	b := broker.New()
	cmdRepo, err := commandfile.Open(filepath.Join(dir, "commands.json"))
	if err != nil {
		t.Fatal(err)
	}
	cmdSvc := command.NewService(cmdRepo, nil)
	s := &Server{
		Registry:       reg,
		Broker:         b,
		Commands:       cmdSvc,
		Token:          "admin-token",
		AdminPublicKey: "ssh-ed25519 ADMIN",
		PingInterval:   5 * time.Second,
		Log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	// Seed prior event ID 0001 and a retained event 0002, then create an offline-queued shutdown command.
	b.Publish("dev-sse", broker.Event{Type: "ping", Data: `{"seq":1}`})
	b.Publish("dev-sse", broker.Event{Type: "ping", Data: `{"seq":2}`})

	queuedCmd, created, err := cmdSvc.Create(command.CreateRequest{
		Kind:          command.KindShutdown,
		DeviceID:      "dev-sse",
		RequestedBy:   command.Actor{Type: "admin", ID: "admin"},
		Request:       json.RawMessage(`{"reason":"queued_offline"}`),
		TimeoutPolicy: command.TimeoutPolicy{Accept: 2 * time.Second, Finish: 10 * time.Second},
		Protocol:      1,
	})
	if err != nil || !created {
		t.Fatalf("create queued shutdown cmd: created=%v err=%v", created, err)
	}
	if _, err := cmdSvc.StartDispatch(queuedCmd.ID); err != nil {
		t.Fatalf("StartDispatch failed: %v", err)
	}
	if _, err := cmdSvc.Requeue(queuedCmd.ID); err != nil {
		t.Fatalf("Requeue failed: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	evReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/v1/devices/dev-sse/events", nil)
	evReq.Header.Set("Authorization", "Bearer admin-token")
	evReq.Header.Set("Last-Event-ID", "dev-sse:00000000000000000001")
	evResp, err := http.DefaultClient.Do(evReq)
	if err != nil {
		t.Fatal(err)
	}
	defer evResp.Body.Close()

	type frame struct {
		evType string
		evID   string
	}
	frames := make(chan frame, 16)
	go func() {
		reader := bufio.NewReader(evResp.Body)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			if strings.HasPrefix(line, "event:") {
				evType := strings.TrimSpace(strings.TrimPrefix(line, "event:"))
				evID := ""
				for {
					next, nErr := reader.ReadString('\n')
					if nErr != nil {
						return
					}
					next = strings.TrimRight(next, "\r\n")
					if next == "" {
						frames <- frame{evType: evType, evID: evID}
						break
					}
					if strings.HasPrefix(next, "id:") {
						evID = strings.TrimSpace(strings.TrimPrefix(next, "id:"))
					}
				}
			}
		}
	}()

	shutdownCount := 0
	deadline := time.After(350 * time.Millisecond)
collectLoop:
	for {
		select {
		case f := <-frames:
			if f.evType == "shutdown" {
				shutdownCount++
			}
		case <-deadline:
			break collectLoop
		}
	}
	if shutdownCount != 1 {
		t.Fatalf("expected recovered shutdown command exactly once on SSE reconnect, got %d", shutdownCount)
	}

	// Subcase B: >16 queued commands recover at most 16 per connect, and disconnected recovery does not pollute history.
	capDir := t.TempDir()
	capReg, err := registry.Open(filepath.Join(capDir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = capReg.Save(device.Device{ID: "dev-cap", Hostname: "cap", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA"})

	now := time.Now().UTC()
	var seeded []command.Command
	for i := 0; i < 20; i++ {
		seeded = append(seeded, command.Command{
			ID:        command.ID(fmt.Sprintf("cmd-cap-%02d", i)),
			Kind:      command.KindSSHKeys,
			DeviceID:  "dev-cap",
			Status:    command.StatusQueued,
			Revision:  1,
			Protocol:  1,
			Request:   json.RawMessage(`{"seq":1}`),
			CreatedAt: now.Add(time.Duration(i) * time.Millisecond),
			UpdatedAt: now.Add(time.Duration(i) * time.Millisecond),
		})
	}
	rawSeed, err := json.Marshal(map[string]any{"schema_version": 1, "commands": seeded})
	if err != nil {
		t.Fatal(err)
	}
	capCmdPath := filepath.Join(capDir, "commands.json")
	if err := os.WriteFile(capCmdPath, rawSeed, 0600); err != nil {
		t.Fatal(err)
	}
	capRepo, err := commandfile.Open(capCmdPath)
	if err != nil {
		t.Fatal(err)
	}
	capSvc := command.NewService(capRepo, nil)
	capBroker := broker.New()
	capServer := &Server{Registry: capReg, Broker: capBroker, Commands: capSvc}

	chCap, unsubCap := capBroker.Subscribe("dev-cap")
	capServer.recoverQueuedCommands("dev-cap")
	if len(chCap) != 16 {
		t.Fatalf("expected 16 recovered commands buffered in channel, got %d", len(chCap))
	}
	remaining, err := capSvc.QueuedForDevice("dev-cap", 32)
	if err != nil || len(remaining) != 4 {
		t.Fatalf("expected 4 commands to remain queued after cap=16 recovery, got %d err=%v", len(remaining), err)
	}
	unsubCap()

	// Offline call must leave history untouched for a device with no subscriber.
	capBroker.Publish("dev-never-connected", broker.Event{Type: "ping", Data: `{"anchor":1}`})
	capBroker.PublishIfConnected("dev-never-connected", broker.Event{Type: "key_sync", Data: "{}"})
	if hist, ok := capBroker.Replay("dev-never-connected", "dev-never-connected:00000000000000000001"); !ok || len(hist) != 0 {
		t.Fatalf("offline PublishIfConnected polluted history: ok=%v hist=%+v", ok, hist)
	}
}

func TestGitHubSync_OfflineRecoveryResolvesLiveCredentialsAndToggleRepeats(t *testing.T) {
	tempDir := t.TempDir()
	reg, err := registry.Open(filepath.Join(tempDir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	dev := device.Device{
		ID:                "dev-gh-toggle",
		Hostname:          "gh-toggle",
		OS:                "linux",
		Arch:              "amd64",
		SSHUser:           "root",
		SSHPort:           22,
		PublicKey:         "ssh-ed25519 AAAA",
		ControlProtocols:  []int{1},
		GitHubSyncEnabled: false,
	}
	if _, err := reg.Save(dev); err != nil {
		t.Fatal(err)
	}

	fakeGitHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/login/device/code":
			_ = json.NewEncoder(w).Encode(githubsync.DeviceCodeResponse{
				DeviceCode: "dc-1", UserCode: "UC-1", VerificationURI: "https://github.com/login/device", ExpiresIn: 30, Interval: 1,
			})
		case r.URL.Path == "/login/oauth/access_token":
			_ = json.NewEncoder(w).Encode(githubsync.TokenResponse{
				AccessToken: "gho_test_mock_token_12345", TokenType: "bearer", Scope: "repo",
			})
		case r.URL.Path == "/user":
			_ = json.NewEncoder(w).Encode(githubsync.GitHubUser{Login: "tester", ID: 99})
		case strings.HasPrefix(r.URL.Path, "/user/keys/") && r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer fakeGitHub.Close()

	ghClient := githubsync.NewClient(fakeGitHub.Client())
	ghClient.OAuthBase = fakeGitHub.URL
	ghClient.APIBase = fakeGitHub.URL
	ghSvc, err := githubsync.NewService(tempDir, ghClient, nil)
	if err != nil {
		t.Fatal(err)
	}

	b := broker.New()
	cmdRepo, err := commandfile.Open(filepath.Join(tempDir, "commands.json"))
	if err != nil {
		t.Fatal(err)
	}
	cmdSvc := command.NewService(cmdRepo, nil)
	s := &Server{
		Registry:          reg,
		Broker:            b,
		Commands:          cmdSvc,
		GitHubSyncService: ghSvc,
		Token:             "admin-token",
		AdminPublicKey:    "ssh-ed25519 ADMIN",
		PingInterval:      5 * time.Second,
		Log:               slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	h := s.Handler()
	ts := httptest.NewServer(h)
	defer ts.Close()

	// Connect GitHub OAuth account.
	if _, err := ghSvc.StartDeviceFlow(context.Background()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for !ghSvc.IsConnected() && time.Now().Before(deadline) {
		_, _ = ghSvc.PollAndSaveDeviceFlow(context.Background())
		time.Sleep(50 * time.Millisecond)
	}
	if !ghSvc.IsConnected() {
		t.Fatal("expected GitHubSyncService connected")
	}

	patchSync := func(enabled bool) {
		t.Helper()
		body := fmt.Sprintf(`{"github_sync_enabled":%v}`, enabled)
		req, _ := http.NewRequest(http.MethodPatch, ts.URL+"/api/v1/devices/dev-gh-toggle", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer admin-token")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("patch github_sync_enabled=%v failed: resp=%v err=%v", enabled, resp, err)
		}
		resp.Body.Close()
	}

	// 1. Enable sync while OFFLINE -> queues KindGitHubSync with redacted stored Request.
	patchSync(true)

	// Connect SSE listener and assert recovered command resolves LIVE OAuth token & SSH config.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	evReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/v1/devices/dev-gh-toggle/events", nil)
	evReq.Header.Set("Authorization", "Bearer admin-token")
	evResp, err := http.DefaultClient.Do(evReq)
	if err != nil {
		t.Fatal(err)
	}
	defer evResp.Body.Close()
	reader := bufio.NewReader(evResp.Body)

	readCommandEvent := func(wantType string) (string, map[string]any) {
		t.Helper()
		for {
			evType, evID, data, hasID := readSSEFrame(t, reader)
			if evType != wantType || !hasID || evID == "" {
				continue
			}
			var decoded map[string]any
			if err := json.Unmarshal([]byte(data), &decoded); err != nil {
				t.Fatalf("decode %s: %v", wantType, err)
			}
			cmdID, _ := decoded["command_id"].(string)
			if cmdID == "" {
				continue
			}
			return cmdID, decoded
		}
	}

	ackCmd := func(cmdID string) {
		t.Helper()
		ackCode, _ := sendTestAck(t, h, "dev-gh-toggle", map[string]any{
			"command_id": cmdID,
			"module":     "github_credentials",
			"status":     "succeeded",
		})
		if ackCode != http.StatusOK {
			t.Fatalf("ack %s status=%d", cmdID, ackCode)
		}
	}

	syncCmd1, syncPayload1 := readCommandEvent("github_credentials_sync")
	ghCfg, _ := syncPayload1["gh_config"].(map[string]any)
	sshCfg, _ := syncPayload1["ssh"].(map[string]any)
	if ghCfg["oauth_token"] != "gho_test_mock_token_12345" || ghCfg["user"] != "tester" || sshCfg["ensure_key"] != true {
		t.Fatalf("offline recovered github sync sent redacted/empty credentials: %+v", syncPayload1)
	}
	ackCmd(syncCmd1)

	// 2. Repeated OFF -> ON -> OFF toggles must dispatch fresh revoke/sync/revoke commands without static idempotency key hits.
	patchSync(false)
	revCmd1, _ := readCommandEvent("github_credentials_revoke")
	ackCmd(revCmd1)

	patchSync(true)
	syncCmd2, syncPayload2 := readCommandEvent("github_credentials_sync")
	if syncCmd2 == syncCmd1 {
		t.Fatalf("second sync reused stale command ID %s", syncCmd2)
	}
	ghCfg2, _ := syncPayload2["gh_config"].(map[string]any)
	if ghCfg2["oauth_token"] != "gho_test_mock_token_12345" {
		t.Fatalf("second sync missing oauth token: %+v", syncPayload2)
	}
	ackCmd(syncCmd2)

	patchSync(false)
	revCmd2, _ := readCommandEvent("github_credentials_revoke")
	if revCmd2 == revCmd1 {
		t.Fatalf("second revoke reused stale command ID %s", revCmd2)
	}
	ackCmd(revCmd2)
}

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
