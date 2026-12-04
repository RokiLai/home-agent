package command_test

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"homeagent/internal/command"
	commandfile "homeagent/internal/command/file"
)

type fixedClock struct{ now time.Time }

func (c *fixedClock) Now() time.Time { return c.now }

func TestLateAckIsAuditedWithoutChangingTerminalState(t *testing.T) {
	repo, err := commandfile.Open(filepath.Join(t.TempDir(), "commands.json"))
	if err != nil {
		t.Fatal(err)
	}
	svc := command.NewService(repo, nil)
	c, _, err := svc.Create(command.CreateRequest{Kind: command.KindShutdown, DeviceID: "dev", RequestedBy: command.Actor{Type: "admin", ID: "a"}})
	if err != nil {
		t.Fatal(err)
	}
	c, err = svc.Cancel(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.Finish(c.ID, command.StatusSucceeded, json.RawMessage(`{"os_command_started":true}`), "", "")
	if !errors.Is(err, command.ErrLateAckAccepted) {
		t.Fatalf("expected late audit, got %v", err)
	}
	if got.Status != command.StatusCanceled || len(got.LateAcks) != 1 {
		t.Fatalf("late ack changed terminal state: %#v", got)
	}
	again, err := svc.Finish(c.ID, command.StatusSucceeded, json.RawMessage(`{"os_command_started":true}`), "", "")
	if !errors.Is(err, command.ErrLateAckAccepted) || len(again.LateAcks) != 1 {
		t.Fatalf("late replay not idempotent: %#v %v", again, err)
	}
	if _, err = svc.Finish(c.ID, command.StatusFailed, json.RawMessage(`{"os_command_started":false}`), "failed", "different"); !errors.Is(err, command.ErrInvalidTransition) {
		t.Fatalf("expected conflicting late ack rejection, got %v", err)
	}
}

func TestAcceptDeadlineTimeout(t *testing.T) {
	repo, _ := commandfile.Open(filepath.Join(t.TempDir(), "commands.json"))
	clock := &fixedClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	svc := command.NewService(repo, clock)
	c, _, err := svc.Create(command.CreateRequest{Kind: command.KindUpgrade, DeviceID: "dev", RequestedBy: command.Actor{Type: "admin", ID: "a"}, TimeoutPolicy: command.TimeoutPolicy{Accept: time.Second, Finish: time.Minute}})
	if err != nil {
		t.Fatal(err)
	}
	c, err = svc.StartDispatch(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	c, err = svc.DispatchResult(c.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	clock.now = clock.now.Add(2 * time.Second)
	n, err := svc.Expire(10)
	if err != nil || n != 1 {
		t.Fatalf("expire: %d %v", n, err)
	}
	c, _ = svc.Get(c.ID)
	if c.Status != command.StatusTimedOut {
		t.Fatalf("status %s", c.Status)
	}
}

func TestDispatchingAcceptDeadlineTimeout(t *testing.T) {
	repo, _ := commandfile.Open(filepath.Join(t.TempDir(), "commands.json"))
	clock := &fixedClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	svc := command.NewService(repo, clock)
	c, _, err := svc.Create(command.CreateRequest{Kind: command.KindSSHKeys, DeviceID: "dev", RequestedBy: command.Actor{Type: "admin", ID: "a"}, TimeoutPolicy: command.TimeoutPolicy{Accept: time.Second, Finish: time.Minute}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.StartDispatch(c.ID); err != nil {
		t.Fatal(err)
	}
	clock.now = clock.now.Add(2 * time.Second)
	n, err := svc.Expire(10)
	if err != nil || n != 1 {
		t.Fatalf("expire: %d %v", n, err)
	}
	c, _ = svc.Get(c.ID)
	if c.Status != command.StatusTimedOut {
		t.Fatalf("status %s", c.Status)
	}
}

func TestRequeueWhenDeviceOffline(t *testing.T) {
	repo, err := commandfile.Open(filepath.Join(t.TempDir(), "commands.json"))
	if err != nil {
		t.Fatal(err)
	}
	svc := command.NewService(repo, nil)
	c, _, err := svc.Create(command.CreateRequest{Kind: command.KindSSHKeys, DeviceID: "offline", RequestedBy: command.Actor{Type: "admin", ID: "a"}})
	if err != nil {
		t.Fatal(err)
	}
	c, err = svc.StartDispatch(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	c, err = svc.Requeue(c.ID)
	if err != nil || c.Status != command.StatusQueued {
		t.Fatalf("requeue: %+v %v", c, err)
	}
	if _, err := svc.Finish(c.ID, command.StatusSucceeded, nil, "", ""); !errors.Is(err, command.ErrInvalidTransition) {
		t.Fatalf("queued command must not finish, got %v", err)
	}
}

func TestQueuedForDeviceOnlyReturnsRecoverableQueue(t *testing.T) {
	repo, err := commandfile.Open(filepath.Join(t.TempDir(), "commands.json"))
	if err != nil {
		t.Fatal(err)
	}
	svc := command.NewService(repo, nil)
	queued, _, err := svc.Create(command.CreateRequest{Kind: command.KindSSHKeys, DeviceID: "dev-1", RequestedBy: command.Actor{Type: "admin", ID: "a"}})
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := svc.Create(command.CreateRequest{Kind: command.KindSSHKeys, DeviceID: "dev-2", RequestedBy: command.Actor{Type: "admin", ID: "a"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Cancel(other.ID); err != nil {
		t.Fatal(err)
	}
	items, err := svc.QueuedForDevice("dev-1", 10)
	if err != nil || len(items) != 1 || items[0].ID != queued.ID {
		t.Fatalf("unexpected recoverable queue: %+v %v", items, err)
	}
}

func TestUpdateProgress(t *testing.T) {
	repo, err := commandfile.Open(filepath.Join(t.TempDir(), "commands.json"))
	if err != nil {
		t.Fatal(err)
	}
	svc := command.NewService(repo, nil)
	c, _, err := svc.Create(command.CreateRequest{
		Kind:        command.KindUpgrade,
		DeviceID:    "dev-upg",
		RequestedBy: command.Actor{Type: "admin", ID: "a"},
	})
	if err != nil {
		t.Fatal(err)
	}

	progress := command.UpgradeProgress{
		Phase:           "downloading",
		Sequence:        1,
		OccurredAt:      time.Now().UTC(),
		DetailCode:      "bytes_read",
		ConfirmedDigest: "",
	}
	updated, err := svc.UpdateProgress(c.ID, progress)
	if err != nil {
		t.Fatalf("UpdateProgress failed: %v", err)
	}
	if updated.Progress == nil || updated.Progress.Phase != "downloading" || updated.Progress.Sequence != 1 {
		t.Fatalf("unexpected progress on command: %+v", updated.Progress)
	}
}

type expireFaultRepo struct {
	command.Repository
	failID  command.ID
	ordered []command.Command
}

func (r *expireFaultRepo) ListExpired(time.Time, int) ([]command.Command, error) {
	return append([]command.Command(nil), r.ordered...), nil
}

func (r *expireFaultRepo) Transition(id command.ID, rev uint64, t command.Transition) (command.Command, error) {
	if id == r.failID {
		return command.Command{}, command.ErrInvalidTransition
	}
	return r.Repository.Transition(id, rev, t)
}

func TestExpireContinuesPastInvalidTransitionAndInvokesOnExpired(t *testing.T) {
	repo, err := commandfile.Open(filepath.Join(t.TempDir(), "commands.json"))
	if err != nil {
		t.Fatal(err)
	}
	clock := &fixedClock{now: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)}
	baseSvc := command.NewService(repo, clock)

	c1, _, err := baseSvc.Create(command.CreateRequest{
		Kind:          command.KindSSHKeys,
		DeviceID:      "dev-invalid",
		RequestedBy:   command.Actor{Type: "admin", ID: "a"},
		TimeoutPolicy: command.TimeoutPolicy{Accept: time.Second, Finish: time.Minute},
	})
	if err != nil {
		t.Fatal(err)
	}
	c1, err = baseSvc.StartDispatch(c1.ID)
	if err != nil {
		t.Fatal(err)
	}

	c2, _, err := baseSvc.Create(command.CreateRequest{
		Kind:          command.KindUpgrade,
		DeviceID:      "dev-valid",
		RequestedBy:   command.Actor{Type: "admin", ID: "a"},
		TimeoutPolicy: command.TimeoutPolicy{Accept: time.Second, Finish: time.Minute},
	})
	if err != nil {
		t.Fatal(err)
	}
	c2, err = baseSvc.StartDispatch(c2.ID)
	if err != nil {
		t.Fatal(err)
	}

	clock.now = clock.now.Add(5 * time.Second)
	faultRepo := &expireFaultRepo{
		Repository: repo,
		failID:     c1.ID,
		ordered:    []command.Command{c1, c2},
	}
	svc := command.NewService(faultRepo, clock)
	var expiredIDs []command.ID
	svc.SetOnExpired(func(c command.Command) {
		expiredIDs = append(expiredIDs, c.ID)
	})

	n, err := svc.Expire(10)
	if err != nil {
		t.Fatalf("Expire returned unexpected error: %v", err)
	}
	if n != 1 {
		t.Fatalf("expired count = %d, want 1", n)
	}
	if len(expiredIDs) != 1 || expiredIDs[0] != c2.ID {
		t.Fatalf("onExpired invoked with %v, want [%s]", expiredIDs, c2.ID)
	}
	got2, err := svc.Get(c2.ID)
	if err != nil || got2.Status != command.StatusTimedOut {
		t.Fatalf("c2 status = %s err=%v, want timed_out", got2.Status, err)
	}
}
