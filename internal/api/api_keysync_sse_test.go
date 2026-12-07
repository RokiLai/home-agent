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
	"testing"
	"time"

	"homeagent/internal/broker"
	"homeagent/internal/command"
	commandfile "homeagent/internal/command/file"
	"homeagent/internal/device"
	"homeagent/internal/registry"
	"homeagent/internal/sshsync"
)

func TestKeySyncBatchSnapshotAndFreshPolicy(t *testing.T) {
	dir := t.TempDir()
	devices, err := registry.Open(filepath.Join(dir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		if _, err := devices.Save(device.Device{ID: id, Hostname: id, SSHUser: "user", SSHPort: 22, PublicKey: "ssh-ed25519 " + id}); err != nil {
			t.Fatal(err)
		}
	}
	aclPath := filepath.Join(dir, "acl.yaml")
	if err := os.WriteFile(aclPath, []byte("default_policy: allow_all\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s := &Server{Registry: devices, ACLPath: aclPath, AdminPublicKey: "ssh-ed25519 admin", Broker: broker.New()}
	batch := s.keySyncSnapshot()
	before, err := batch.payload("a")
	if err != nil {
		t.Fatal(err)
	}
	if len(before.Keys) != 3 || before.Version != 1 || before.Hash != sshsync.ComputeKeySetHash(before.Keys) {
		t.Fatalf("unexpected payload: %+v", before)
	}
	// Change both inputs after capture; an existing batch must stay consistent.
	if err := os.WriteFile(aclPath, []byte("default_policy: deny\n"), 0600); err != nil {
		t.Fatal(err)
	}
	d, err := devices.Get("b")
	if err != nil {
		t.Fatal(err)
	}
	d.PublicKey = "ssh-ed25519 changed"
	if _, err := devices.Save(d); err != nil {
		t.Fatal(err)
	}
	after, err := batch.payload("a")
	if err != nil {
		t.Fatal(err)
	}
	if before.Hash != after.Hash {
		t.Fatal("captured batch changed with policy/registry")
	}
	current, err := s.resolveDeviceKeySyncPayload("a")
	if err != nil {
		t.Fatal(err)
	}
	if len(current.Keys) != 2 || current.Hash == before.Hash {
		t.Fatal("next request did not refresh ACL")
	}
	if _, err := batch.payload("missing"); err != registry.ErrNotFound {
		t.Fatalf("missing target: %v", err)
	}
	// Broadcast must pick up the new policy and use a common version for every target.
	a, closeA := s.Broker.Subscribe("a")
	defer closeA()
	b, closeB := s.Broker.Subscribe("b")
	defer closeB()
	s.broadcastKeySync()
	var version int64
	for id, ch := range map[string]<-chan broker.Event{"a": a, "b": b} {
		select {
		case event := <-ch:
			var payload sshsync.KeySyncPayload
			if err := json.Unmarshal([]byte(event.Data), &payload); err != nil {
				t.Fatal(err)
			}
			if len(payload.Keys) != 2 || payload.Keys[0].DeviceID != "homeagent-admin" || payload.Keys[1].DeviceID != id {
				t.Fatalf("policy ignored: %+v", payload)
			}
			if version != 0 && version != payload.Version {
				t.Fatal("batch versions differ")
			}
			version = payload.Version
			if payload.Hash != sshsync.ComputeKeySetHash(payload.Keys) {
				t.Fatal("bad hash")
			}
		case <-time.After(time.Second):
			t.Fatal("missing broadcast")
		}
	}
}

func TestSyncAllCommandsUseBatchPolicy(t *testing.T) {
	dir := t.TempDir()
	devices, err := registry.Open(filepath.Join(dir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	repo, err := commandfile.Open(filepath.Join(dir, "commands.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		if _, err := devices.Save(device.Device{ID: id, Hostname: id, SSHUser: "user", SSHPort: 22, PublicKey: "ssh-ed25519 " + id}); err != nil {
			t.Fatal(err)
		}
	}
	aclPath := filepath.Join(dir, "acl.yaml")
	if err := os.WriteFile(aclPath, []byte("default_policy: deny\n"), 0600); err != nil {
		t.Fatal(err)
	}
	s := &Server{Registry: devices, ACLPath: aclPath, Broker: broker.New(), Commands: command.NewService(repo, nil)}
	w := httptest.NewRecorder()
	s.syncAll(w, httptest.NewRequest("POST", "/api/v1/sync", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var response struct {
		Commands []command.Command `json:"commands"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Commands) != 2 {
		t.Fatalf("commands = %d", len(response.Commands))
	}
	var version int64
	seen := map[string]bool{}
	for _, c := range response.Commands {
		var payload sshsync.KeySyncPayload
		if err := json.Unmarshal(c.Request, &payload); err != nil {
			t.Fatal(err)
		}
		if len(payload.Keys) != 1 || payload.Keys[0].DeviceID != c.DeviceID {
			t.Fatalf("incorrect per-target policy: %+v", payload)
		}
		if version != 0 && version != payload.Version {
			t.Fatal("versions differ")
		}
		version = payload.Version
		seen[c.DeviceID] = true
	}
	if !seen["a"] || !seen["b"] {
		t.Fatalf("targets = %v", seen)
	}
}

func readSSEFrame(t *testing.T, r *bufio.Reader) (eventType, eventID, data string, hasID bool) {
	t.Helper()
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("error reading SSE: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if eventType != "" || data != "" || hasID {
				return eventType, eventID, data, hasID
			}
			continue
		}
		if strings.HasPrefix(line, "event:") {
			eventType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "id:") {
			hasID = true
			eventID = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
		} else if strings.HasPrefix(line, "data:") {
			data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		}
	}
}

func TestBroadcastKeySyncOmitsBrokerSequenceIDOverSSE(t *testing.T) {
	dir := t.TempDir()
	r, err := registry.Open(filepath.Join(dir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	cmdRepo, err := commandfile.Open(filepath.Join(dir, "commands.json"))
	if err != nil {
		t.Fatal(err)
	}
	b := broker.New()
	s := &Server{
		Registry:       r,
		Broker:         b,
		Commands:       command.NewService(cmdRepo, nil),
		Token:          "test-token",
		AdminPublicKey: "ssh-ed25519 ADMIN_KEY",
		PingInterval:   5 * time.Second,
		Log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	devA := device.Device{ID: "dev-a", Hostname: "dev-a", OS: "linux", Arch: "amd64", SSHUser: "user", SSHPort: 22, PublicKey: "ssh-ed25519 KEY_A", Addresses: []string{"10.0.0.1"}}
	if _, err := r.Save(devA); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, "GET", ts.URL+"/api/v1/devices/dev-a/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer test-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	evType, _, _, hasID := readSSEFrame(t, reader)
	if evType != "key_sync" || hasID {
		t.Fatalf("initial snapshot event=%q hasID=%v, want key_sync with no id", evType, hasID)
	}

	devB := device.Device{ID: "dev-b", Hostname: "dev-b", OS: "linux", Arch: "amd64", SSHUser: "user", SSHPort: 22, PublicKey: "ssh-ed25519 KEY_B", Addresses: []string{"10.0.0.2"}}
	bJSON, _ := json.Marshal(devB)
	regReq, _ := http.NewRequest("POST", ts.URL+"/api/v1/devices/register", bytes.NewReader(bJSON))
	regReq.Header.Set("Authorization", "Bearer test-token")
	regReq.Header.Set("Content-Type", "application/json")
	regResp, err := http.DefaultClient.Do(regReq)
	if err != nil || regResp.StatusCode != 200 {
		t.Fatalf("register dev-b failed: %v", err)
	}
	regResp.Body.Close()

	for {
		evType, evID, data, hasID := readSSEFrame(t, reader)
		if evType == "ping" {
			continue
		}
		if evType != "key_sync" {
			t.Fatalf("unexpected event %q", evType)
		}
		if hasID {
			t.Fatalf("broadcast key_sync must not emit synthetic id line, got id=%q", evID)
		}
		var payload sshsync.KeySyncPayload
		if err := json.Unmarshal([]byte(data), &payload); err != nil {
			t.Fatalf("unmarshal payload: %v", err)
		}
		if len(payload.Keys) != 3 {
			t.Fatalf("expected 3 keys after dev-b registered, got %+v", payload.Keys)
		}
		break
	}
}

func TestDeviceAckBrokerSequenceIDCompatibilityAndSelfHealing(t *testing.T) {
	dir := t.TempDir()
	r, err := registry.Open(filepath.Join(dir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	cmdRepo, err := commandfile.Open(filepath.Join(dir, "commands.json"))
	if err != nil {
		t.Fatal(err)
	}
	b := broker.New()
	s := &Server{
		Registry:       r,
		Broker:         b,
		Commands:       command.NewService(cmdRepo, nil),
		Token:          "secret",
		AdminPublicKey: "ssh-ed25519 ADMIN_KEY",
		Log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	h := s.Handler()

	dev := device.Device{
		ID:             "dev-ack",
		Hostname:       "dev-ack",
		OS:             "linux",
		Arch:           "amd64",
		SSHUser:        "user",
		SSHPort:        22,
		PublicKey:      "ssh-ed25519 KEY_1",
		SyncStatus:     "synced",
		AppliedVersion: 2,
		AppliedHash:    "initial-hash",
	}
	if _, err := r.Save(dev); err != nil {
		t.Fatal(err)
	}

	expected, err := s.resolveDeviceKeySyncPayload("dev-ack")
	if err != nil {
		t.Fatal(err)
	}

	ch, unsub := b.Subscribe("dev-ack")
	defer unsub()

	// 1. Accepted phase with own broker sequence ID -> 200 OK and must NOT clobber AppliedHash/SyncStatus
	acceptBody := `{"command_id":"dev-ack:00000000000000000001","protocol":1,"ack_mode":"two_phase","module":"ssh_keys","status":"accepted"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/devices/dev-ack/ack", strings.NewReader(acceptBody))
	req.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 on broker seq accepted ACK, got %d: %s", w.Code, w.Body.String())
	}
	afterAccept, _ := r.Get("dev-ack")
	if afterAccept.AppliedHash != "initial-hash" || afterAccept.AppliedVersion != 2 || afterAccept.SyncStatus != "synced" {
		t.Fatalf("accepted ACK mutated sync state: %+v", afterAccept)
	}

	// 2. Succeeded phase with own broker sequence ID and matching hash -> 200 OK & projects state
	okBody := fmt.Sprintf(`{"command_id":"dev-ack:00000000000000000001","protocol":1,"ack_mode":"two_phase","module":"ssh_keys","status":"succeeded","applied_version":3,"applied_hash":%q}`, expected.Hash)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/devices/dev-ack/ack", strings.NewReader(okBody))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 on broker seq succeeded ACK, got %d: %s", w.Code, w.Body.String())
	}
	afterOK, _ := r.Get("dev-ack")
	if afterOK.AppliedHash != expected.Hash || afterOK.AppliedVersion != 3 || afterOK.SyncStatus != "synced" {
		t.Fatalf("succeeded ACK did not project state: %+v", afterOK)
	}

	// 3. Succeeded phase with own broker sequence ID and stale hash -> 200 OK & triggers self-healing key_sync
	staleBody := `{"command_id":"dev-ack:00000000000000000002","protocol":1,"ack_mode":"two_phase","module":"ssh_keys","status":"succeeded","applied_version":4,"applied_hash":"stale-hash"}`
	req = httptest.NewRequest(http.MethodPost, "/api/v1/devices/dev-ack/ack", strings.NewReader(staleBody))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 on stale broker seq succeeded ACK, got %d: %s", w.Code, w.Body.String())
	}
	select {
	case ev := <-ch:
		if ev.Type != "key_sync" {
			t.Fatalf("expected self-healing key_sync event, got %+v", ev)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timeout waiting for self-healing key_sync after succeeded ACK")
	}

	// 4. Broker sequence ID belonging to another device -> 404 Not Found
	otherBody := `{"command_id":"other:00000000000000000001","protocol":1,"ack_mode":"two_phase","module":"ssh_keys","status":"succeeded","applied_version":1,"applied_hash":"h"}`
	req = httptest.NewRequest(http.MethodPost, "/api/v1/devices/dev-ack/ack", strings.NewReader(otherBody))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for foreign device sequence ID, got %d: %s", w.Code, w.Body.String())
	}

	// 5. Unknown cmd_... -> 404 Not Found
	unknownCmdBody := `{"command_id":"cmd_deadbeef","protocol":1,"ack_mode":"two_phase","module":"ssh_keys","status":"succeeded","applied_version":1,"applied_hash":"h"}`
	req = httptest.NewRequest(http.MethodPost, "/api/v1/devices/dev-ack/ack", strings.NewReader(unknownCmdBody))
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown cmd ID, got %d: %s", w.Code, w.Body.String())
	}
}
