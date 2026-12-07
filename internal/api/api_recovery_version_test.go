package api

import (
	"bufio"
	"context"
	"encoding/json"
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
	"homeagent/internal/githubrelease"
	"homeagent/internal/registry"
	"homeagent/internal/sshsync"
	"homeagent/internal/versionstatus"
)

func TestSSEReconnectWithLastEventIDConvergesKeySync(t *testing.T) {
	dir := t.TempDir()
	r, err := registry.Open(filepath.Join(dir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	b := broker.New()
	s := &Server{
		Registry:       r,
		Broker:         b,
		Token:          "test-token",
		AdminPublicKey: "ssh-ed25519 ADMIN_KEY",
		PingInterval:   5 * time.Second,
		Log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	devA := device.Device{ID: "dev-a", Hostname: "dev-a", OS: "linux", Arch: "amd64", SSHUser: "user", SSHPort: 22, PublicKey: "ssh-ed25519 KEY_A"}
	if _, err := r.Save(devA); err != nil {
		t.Fatal(err)
	}
	oldPayload, err := s.resolveDeviceKeySyncPayload("dev-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.UpdateSyncStatus("dev-a", "synced", 1, oldPayload.Hash, ""); err != nil {
		t.Fatal(err)
	}

	// Seed broker history so Last-Event-ID hits Replay returning ([], true)
	b.Publish("dev-a", broker.Event{Type: "ping", Data: `{"timestamp":1}`})
	replay, ok := b.Replay("dev-a", "dev-a:00000000000000000001")
	if !ok || len(replay) != 0 {
		t.Fatalf("expected empty replay hit, got ok=%v len=%d", ok, len(replay))
	}

	// Register dev-b while dev-a is disconnected so dev-a's AppliedHash becomes stale
	devB := device.Device{ID: "dev-b", Hostname: "dev-b", OS: "linux", Arch: "amd64", SSHUser: "user", SSHPort: 22, PublicKey: "ssh-ed25519 KEY_B"}
	if _, err := r.Save(devB); err != nil {
		t.Fatal(err)
	}
	newPayload, err := s.resolveDeviceKeySyncPayload("dev-a")
	if err != nil {
		t.Fatal(err)
	}
	if newPayload.Hash == oldPayload.Hash {
		t.Fatal("expected desired hash to change after registering dev-b")
	}

	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	// Case 1: Reconnect with valid Last-Event-ID while AppliedHash is stale -> receives converging key_sync snapshot
	ctx1, cancel1 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel1()
	req1, _ := http.NewRequestWithContext(ctx1, "GET", ts.URL+"/api/v1/devices/dev-a/events", nil)
	req1.Header.Set("Authorization", "Bearer test-token")
	req1.Header.Set("Last-Event-ID", "dev-a:00000000000000000001")
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatal(err)
	}
	reader1 := bufio.NewReader(resp1.Body)
	evType, _, data, hasID := readSSEFrame(t, reader1)
	resp1.Body.Close()
	if evType != "key_sync" || hasID {
		t.Fatalf("expected converging key_sync without id, got type=%q hasID=%v", evType, hasID)
	}
	var gotPayload sshsync.KeySyncPayload
	if err := json.Unmarshal([]byte(data), &gotPayload); err != nil {
		t.Fatal(err)
	}
	if gotPayload.Hash != newPayload.Hash {
		t.Fatalf("expected new hash %q, got %q", newPayload.Hash, gotPayload.Hash)
	}

	// Case 2: Once AppliedHash matches expected hash and Replay hits -> no redundant key_sync
	if err := r.UpdateSyncStatus("dev-a", "synced", 2, newPayload.Hash, ""); err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()
	req2, _ := http.NewRequestWithContext(ctx2, "GET", ts.URL+"/api/v1/devices/dev-a/events", nil)
	req2.Header.Set("Authorization", "Bearer test-token")
	req2.Header.Set("Last-Event-ID", "dev-a:00000000000000000001")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()

	// Publish a sentinel event; first frame must be sentinel, not key_sync
	go func() {
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if b.IsConnected("dev-a") {
				b.Publish("dev-a", broker.Event{Type: "ping", Data: `{"sentinel":true}`})
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	reader2 := bufio.NewReader(resp2.Body)
	evType2, _, _, _ := readSSEFrame(t, reader2)
	if evType2 != "ping" {
		t.Fatalf("expected no redundant key_sync when AppliedHash converged, got first event %q", evType2)
	}
}

func TestRecoverQueuedSSHKeysCommandPublishesKeySyncEvent(t *testing.T) {
	dir := t.TempDir()
	r, err := registry.Open(filepath.Join(dir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	cmdRepo, err := commandfile.Open(filepath.Join(dir, "commands.json"))
	if err != nil {
		t.Fatal(err)
	}
	cmdSvc := command.NewService(cmdRepo, nil)
	b := broker.New()
	s := &Server{
		Registry: r,
		Broker:   b,
		Commands: cmdSvc,
		Token:    "secret",
	}

	dev := device.Device{ID: "dev-q", Hostname: "dev-q", OS: "linux", Arch: "amd64", SSHUser: "u", SSHPort: 22, PublicKey: "ssh-ed25519 KEY_Q", ControlProtocols: []int{1}}
	if _, err := r.Save(dev); err != nil {
		t.Fatal(err)
	}

	// Sync while offline so command is requeued as queued
	w := httptest.NewRecorder()
	syncReq := httptest.NewRequest(http.MethodPost, "/api/v1/devices/dev-q/sync", nil)
	syncReq.Header.Set("Authorization", "Bearer secret")
	s.Handler().ServeHTTP(w, syncReq)
	if w.Code != http.StatusOK {
		t.Fatalf("syncDevice failed: %d %s", w.Code, w.Body.String())
	}
	var syncResp struct {
		CommandID command.ID `json:"command_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &syncResp); err != nil || syncResp.CommandID == "" {
		t.Fatalf("missing command_id in syncDevice response: %s", w.Body.String())
	}

	ch, unsub := b.Subscribe("dev-q")
	defer unsub()
	s.recoverQueuedCommands("dev-q")

	select {
	case ev := <-ch:
		if ev.Type != "key_sync" {
			t.Fatalf("expected recovered ssh_keys command event type key_sync, got %q", ev.Type)
		}
		if ev.ID != string(syncResp.CommandID) {
			t.Fatalf("expected event ID %q, got %q", syncResp.CommandID, ev.ID)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timeout waiting for recovered key_sync command")
	}
}

func TestSystemVersionStatusClientCancelDoesNotPoisonChannel(t *testing.T) {
	started := make(chan struct{})
	proceed := make(chan struct{})
	var startOnce sync.Once
	var proceedOnce sync.Once
	releaseProceed := func() { proceedOnce.Do(func() { close(proceed) }) }
	defer releaseProceed()

	mockGitHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/RokiLai/home-agent/releases" {
			http.NotFound(w, r)
			return
		}
		startOnce.Do(func() { close(started) })
		<-proceed
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]githubrelease.Release{
			{ID: 12, TagName: "agent-v0.7.0", HTMLURL: "https://example/agent", Assets: apiTestReleaseAssets(githubrelease.ComponentAgent)},
		})
	}))
	defer mockGitHub.Close()

	client := githubrelease.NewClient(githubrelease.Config{Repo: "RokiLai/home-agent", APIBase: mockGitHub.URL})
	status, err := versionstatus.NewService(client, versionstatus.FileRepository{Path: filepath.Join(t.TempDir(), "versions.json")}, "v0.6.14", time.Now)
	if err != nil {
		t.Fatal(err)
	}
	h := (&Server{Token: "admin-token", GitHubReleaseClient: client, VersionStatus: status, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}).Handler()

	reqCtx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/api/v2/system/version-status?component=agent", nil).WithContext(reqCtx)
	req.Header.Set("Authorization", "Bearer admin-token")
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(w, req)
	}()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("timed out waiting for mock GitHub request")
	}
	cancel()
	time.Sleep(20 * time.Millisecond)
	releaseProceed()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for handler completion")
	}

	snap := status.Snapshot(githubrelease.ComponentAgent)
	if snap.Status != versionstatus.StatusAvailable || snap.LatestVersion != "v0.7.0" || snap.ErrorMessage != "" {
		t.Fatalf("canceled client request poisoned agent channel: %+v", snap)
	}

	req2 := httptest.NewRequest(http.MethodGet, "/api/v2/system/version-status", nil)
	req2.Header.Set("Authorization", "Bearer admin-token")
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("second version-status status = %d: %s", w2.Code, w2.Body.String())
	}
	var body struct {
		Agent versionstatus.Snapshot `json:"agent"`
	}
	if err := json.NewDecoder(w2.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Agent.Status != versionstatus.StatusAvailable || body.Agent.LatestVersion != "v0.7.0" || body.Agent.ErrorMessage != "" {
		t.Fatalf("unexpected second version-status agent snapshot: %+v", body.Agent)
	}
}

func TestDeviceAckSSHKeysFailurePreservesAppliedHashAndNormalizesStatus(t *testing.T) {
	r, err := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	dev := device.Device{
		ID:             "dev-ssh-err",
		Hostname:       "dev-ssh-err",
		OS:             "linux",
		Arch:           "amd64",
		SSHUser:        "root",
		SSHPort:        22,
		PublicKey:      "ssh-ed25519 KEY_OLD",
		SyncStatus:     "synced",
		AppliedVersion: 3,
		AppliedHash:    "prior-applied-hash",
	}
	if _, err := r.Save(dev); err != nil {
		t.Fatal(err)
	}
	s := &Server{Registry: r, Token: "admin-token"}
	h := s.Handler()

	// Legacy ACK sends status="error" along with failed target version/hash.
	ackBody := `{"module":"ssh_keys","status":"error","applied_version":4,"applied_hash":"failed-target-hash","error_message":"chmod failed"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/devices/dev-ssh-err/ack", strings.NewReader(ackBody))
	req.Header.Set("Authorization", "Bearer admin-token")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("ack status = %d: %s", w.Code, w.Body.String())
	}

	got, err := r.Get("dev-ssh-err")
	if err != nil {
		t.Fatal(err)
	}
	if got.SyncStatus != "failed" {
		t.Fatalf("SyncStatus = %q, want \"failed\"", got.SyncStatus)
	}
	if got.AppliedHash != "prior-applied-hash" || got.AppliedVersion != 3 {
		t.Fatalf("failed ACK overwrote applied state: version=%d hash=%q", got.AppliedVersion, got.AppliedHash)
	}
}
