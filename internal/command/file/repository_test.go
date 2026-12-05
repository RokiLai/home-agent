package file

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"homeagent/internal/command"
)

func TestRepositoryLifecycleIdempotencyAndRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "commands.json")
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	req := command.CreateRequest{Kind: command.KindShutdown, DeviceID: "dev-1", RequestedBy: command.Actor{Type: "admin", ID: "admin"}, IdempotencyKey: "once", Request: json.RawMessage(`{"force":false}`), TimeoutPolicy: command.TimeoutPolicy{Accept: time.Second, Finish: time.Minute}}
	c, created, err := r.CreateOrGet(req)
	if err != nil || !created {
		t.Fatalf("create: created=%v err=%v", created, err)
	}
	same, created, err := r.CreateOrGet(req)
	if err != nil || created || same.ID != c.ID {
		t.Fatalf("idempotent create: %#v %v %v", same, created, err)
	}
	conflict := req
	conflict.Request = json.RawMessage(`{"force":true}`)
	if _, _, err = r.CreateOrGet(conflict); !errors.Is(err, command.ErrIdempotencyConflict) {
		t.Fatalf("expected idempotency conflict, got %v", err)
	}
	c, err = r.Transition(c.ID, c.Revision, command.Transition{Status: command.StatusDispatching, At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.Transition(c.ID, c.Revision-1, command.Transition{Status: command.StatusDispatched}); !errors.Is(err, command.ErrConflict) {
		t.Fatalf("expected revision conflict, got %v", err)
	}
	if _, err = r.Transition(c.ID, c.Revision, command.Transition{Status: command.StatusSucceeded}); err != nil {
		t.Fatal(err)
	}
	r2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := r2.Get(c.ID)
	if err != nil || got.Status != command.StatusSucceeded {
		t.Fatalf("reload: %#v %v", got, err)
	}
}

func TestOpenRejectsUnsafePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "commands.json")
	if err := os.WriteFile(path, []byte(`{"schema_version":1,"commands":[]}`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil {
		t.Fatal("expected unsafe permissions to be rejected")
	}
}

func TestInterruptNonTerminalPreservesTerminal(t *testing.T) {
	r, _ := Open(filepath.Join(t.TempDir(), "commands.json"))
	mk := func(device string) command.Command {
		c, _, e := r.CreateOrGet(command.CreateRequest{Kind: command.KindSSHKeys, DeviceID: device, RequestedBy: command.Actor{Type: "system", ID: "test"}})
		if e != nil {
			t.Fatal(e)
		}
		return c
	}
	pending := mk("a")
	terminal := mk("b")
	terminal, _ = r.Transition(terminal.ID, terminal.Revision, command.Transition{Status: command.StatusCanceled})
	n, e := r.InterruptNonTerminal(time.Now())
	if e != nil || n != 1 {
		t.Fatalf("interrupt: %d %v", n, e)
	}
	got, _ := r.Get(pending.ID)
	if got.Status != command.StatusInterrupted {
		t.Fatalf("got %s", got.Status)
	}
	got, _ = r.Get(terminal.ID)
	if got.Status != command.StatusCanceled {
		t.Fatalf("terminal changed: %s", got.Status)
	}
}

func TestListUsesStableCursor(t *testing.T) {
	r, _ := Open(filepath.Join(t.TempDir(), "commands.json"))
	for _, id := range []string{"a", "b", "c"} {
		if _, _, err := r.CreateOrGet(command.CreateRequest{Kind: command.KindSSHKeys, DeviceID: id, RequestedBy: command.Actor{Type: "admin", ID: "a"}}); err != nil {
			t.Fatal(err)
		}
	}
	first, err := r.List(command.Filter{Limit: 2})
	if err != nil || len(first.Commands) != 2 || first.NextCursor == "" {
		t.Fatalf("first page: %#v %v", first, err)
	}
	second, err := r.List(command.Filter{Limit: 2, Cursor: first.NextCursor})
	if err != nil || len(second.Commands) != 1 {
		t.Fatalf("second page: %#v %v", second, err)
	}
	seen := map[command.ID]bool{}
	for _, c := range append(first.Commands, second.Commands...) {
		if seen[c.ID] {
			t.Fatalf("duplicate %s", c.ID)
		}
		seen[c.ID] = true
	}
}

func TestCreateOrGetDeterministicIdempotencyWithActiveCommand(t *testing.T) {
	r, err := Open(filepath.Join(t.TempDir(), "commands.json"))
	if err != nil {
		t.Fatal(err)
	}
	doneReq := command.CreateRequest{
		Kind:           command.KindUpgrade,
		DeviceID:       "dev-1",
		RequestedBy:    command.Actor{Type: "admin", ID: "admin"},
		IdempotencyKey: "done-key",
		Request:        json.RawMessage(`{"version":"v1"}`),
	}
	doneCmd, created, err := r.CreateOrGet(doneReq)
	if err != nil || !created {
		t.Fatalf("create doneCmd: created=%v err=%v", created, err)
	}
	doneCmd, err = r.Transition(doneCmd.ID, doneCmd.Revision, command.Transition{Status: command.StatusDispatching})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Transition(doneCmd.ID, doneCmd.Revision, command.Transition{Status: command.StatusSucceeded}); err != nil {
		t.Fatal(err)
	}

	// Start an active non-terminal command of the same device & kind alongside the completed idempotent one.
	if _, created, err := r.CreateOrGet(command.CreateRequest{
		Kind:        command.KindUpgrade,
		DeviceID:    "dev-1",
		RequestedBy: command.Actor{Type: "admin", ID: "admin"},
		Request:     json.RawMessage(`{"version":"v2"}`),
	}); err != nil || !created {
		t.Fatalf("create active command: created=%v err=%v", created, err)
	}

	// Across 50 map iterations, idempotency must deterministically win over active-command conflict.
	for i := 0; i < 50; i++ {
		got, created, err := r.CreateOrGet(doneReq)
		if err != nil || created || got.ID != doneCmd.ID {
			t.Fatalf("iter %d: expected idempotent hit %s, got id=%s created=%v err=%v", i, doneCmd.ID, got.ID, created, err)
		}
		mismatch := doneReq
		mismatch.Request = json.RawMessage(`{"version":"v999"}`)
		if _, _, err := r.CreateOrGet(mismatch); !errors.Is(err, command.ErrIdempotencyConflict) {
			t.Fatalf("iter %d: expected ErrIdempotencyConflict, got %v", i, err)
		}
	}
}

func TestRequeueClearsAcceptDeadlineAndSkipsListExpired(t *testing.T) {
	path := filepath.Join(t.TempDir(), "commands.json")
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	c, _, err := r.CreateOrGet(command.CreateRequest{
		Kind:          command.KindSSHKeys,
		DeviceID:      "dev-q",
		RequestedBy:   command.Actor{Type: "admin", ID: "a"},
		TimeoutPolicy: command.TimeoutPolicy{Accept: time.Second, Finish: time.Minute},
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err = r.Transition(c.ID, c.Revision, command.Transition{Status: command.StatusDispatching, AttemptID: "att-1", At: now})
	if err != nil || c.AcceptDeadline == nil {
		t.Fatalf("dispatching: %+v err=%v", c, err)
	}
	c, err = r.Transition(c.ID, c.Revision, command.Transition{Status: command.StatusQueued, At: now.Add(time.Millisecond)})
	if err != nil {
		t.Fatal(err)
	}
	if c.AcceptDeadline != nil || c.AttemptID != "" {
		t.Fatalf("requeue must clear AcceptDeadline and AttemptID, got %+v", c)
	}

	expired, err := r.ListExpired(now.Add(time.Hour), 10)
	if err != nil || len(expired) != 0 {
		t.Fatalf("queued command must not appear in ListExpired, got %+v err=%v", expired, err)
	}

	// Simulate legacy persisted state where a StatusQueued command still had a stale AcceptDeadline on disk.
	staleDeadline := now.Add(-time.Minute)
	persisted := struct {
		SchemaVersion int               `json:"schema_version"`
		Commands      []command.Command `json:"commands"`
	}{
		SchemaVersion: 1,
		Commands: []command.Command{
			{
				ID:             "cmd-legacy-queued",
				Kind:           command.KindSSHKeys,
				DeviceID:       "dev-legacy",
				Status:         command.StatusQueued,
				Revision:       2,
				AcceptDeadline: &staleDeadline,
				UpdatedAt:      now,
				CreatedAt:      now,
			},
		},
	}
	raw, err := json.Marshal(persisted)
	if err != nil {
		t.Fatal(err)
	}
	stalePath := filepath.Join(t.TempDir(), "stale.json")
	if err := os.WriteFile(stalePath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	r2, err := Open(stalePath)
	if err != nil {
		t.Fatal(err)
	}
	expired2, err := r2.ListExpired(now.Add(time.Hour), 10)
	if err != nil || len(expired2) != 0 {
		t.Fatalf("loaded StatusQueued command must be skipped by ListExpired, got %+v err=%v", expired2, err)
	}
}

func TestValidatePrivateStoreModeByOS(t *testing.T) {
	if err := validatePrivateStoreMode("windows", 0666); err != nil {
		t.Fatalf("windows 0666 mode failed: %v", err)
	}
	if err := validatePrivateStoreMode("linux", 0600); err != nil {
		t.Fatalf("linux 0600 mode failed: %v", err)
	}
	if err := validatePrivateStoreMode("linux", 0666); err == nil {
		t.Fatal("linux 0666 mode must be rejected")
	}
}
