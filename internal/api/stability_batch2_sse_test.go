package api

import (
	"bufio"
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
	"testing"
	"time"

	"homeagent/internal/broker"
	"homeagent/internal/command"
	commandfile "homeagent/internal/command/file"
	"homeagent/internal/device"
	"homeagent/internal/githubsync"
	"homeagent/internal/registry"
)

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
