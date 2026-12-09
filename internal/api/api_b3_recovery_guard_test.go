package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"homeagent/internal/broker"
	"homeagent/internal/command"
	commandfile "homeagent/internal/command/file"
	"homeagent/internal/device"
	"homeagent/internal/registry"
)

func TestRecoverQueuedCommandsBlocksHighRiskAndExpiredCommands(t *testing.T) {
	dir := t.TempDir()
	reg, err := registry.Open(filepath.Join(dir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = reg.Save(device.Device{
		ID:               "dev-1",
		Hostname:         "dev-1",
		OS:               "linux",
		Arch:             "amd64",
		SSHUser:          "roki",
		SSHPort:          22,
		PublicKey:        "ssh-ed25519 QUFBQQ==",
		ControlProtocols: []int{1},
	})
	if err != nil {
		t.Fatal(err)
	}

	cmdRepo, err := commandfile.Open(filepath.Join(dir, "commands.json"))
	if err != nil {
		t.Fatal(err)
	}
	delRepo, err := commandfile.OpenDeliveryRepository(filepath.Join(dir, "deliveries.json"))
	if err != nil {
		t.Fatal(err)
	}

	b := broker.New()
	cmdSvc := command.NewService(cmdRepo, nil)
	s := &Server{
		Registry:     reg,
		Broker:       b,
		Commands:     cmdSvc,
		DeliveryRepo: delRepo,
		Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	// 1. Expired queued shutdown command (must NEVER be delivered on reconnect)
	shutdownCmd, _, err := cmdSvc.Create(command.CreateRequest{
		Kind:          command.KindShutdown,
		DeviceID:      "dev-1",
		RequestedBy:   command.Actor{Type: "user", ID: "u1"},
		Request:       json.RawMessage(`{"reason":"test"}`),
		TimeoutPolicy: command.TimeoutPolicy{Accept: time.Nanosecond, Finish: time.Nanosecond},
		Protocol:      1,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 2. Expired queued ssh_keys command (TTL = 1ns)
	expiredSyncCmd, _, err := cmdSvc.Create(command.CreateRequest{
		Kind:          command.KindSSHKeys,
		DeviceID:      "dev-1",
		RequestedBy:   command.Actor{Type: "user", ID: "u1"},
		Request:       json.RawMessage(`{"version":1,"hash":"old","keys":[]}`),
		TimeoutPolicy: command.TimeoutPolicy{Accept: time.Nanosecond, Finish: time.Nanosecond},
		Protocol:      1,
	})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)

	ch, unsub := b.Subscribe("dev-1")
	defer unsub()

	s.recoverQueuedCommands("dev-1")

	select {
	case extra := <-ch:
		t.Fatalf("high-risk or expired commands must not be delivered: %+v", extra)
	default:
	}

	gotShutdown, _ := cmdSvc.Get(shutdownCmd.ID)
	if gotShutdown.Status != command.StatusCanceled {
		t.Fatalf("queued shutdown status=%s want canceled", gotShutdown.Status)
	}
	gotExpired, _ := cmdSvc.Get(expiredSyncCmd.ID)
	if gotExpired.Status != command.StatusCanceled {
		t.Fatalf("expired ssh_keys status=%s want canceled", gotExpired.Status)
	}

	// 3. Valid queued ssh_keys command (must be delivered on reconnect)
	validSyncCmd, _, err := cmdSvc.Create(command.CreateRequest{
		Kind:          command.KindSSHKeys,
		DeviceID:      "dev-1",
		RequestedBy:   command.Actor{Type: "user", ID: "u1"},
		Request:       json.RawMessage(`{"version":2,"hash":"fresh","keys":[]}`),
		TimeoutPolicy: command.TimeoutPolicy{Accept: 15 * time.Second, Finish: 5 * time.Minute},
		Protocol:      1,
	})
	if err != nil {
		t.Fatal(err)
	}

	s.recoverQueuedCommands("dev-1")

	select {
	case ev := <-ch:
		if ev.Type != "key_sync" || ev.ID != string(validSyncCmd.ID) {
			t.Fatalf("unexpected delivered event: %+v (want %s)", ev, validSyncCmd.ID)
		}
	case <-time.After(time.Second):
		t.Fatal("expected valid queued ssh_keys command to be delivered")
	}
}

func TestFinishDispatchUniqueDeliveryIDsAndHighRiskNoRequeue(t *testing.T) {
	dir := t.TempDir()
	reg, _ := registry.Open(filepath.Join(dir, "devices.json"))
	_, _ = reg.Save(device.Device{
		ID:               "dev-1",
		Hostname:         "dev-1",
		OS:               "linux",
		Arch:             "amd64",
		SSHUser:          "roki",
		SSHPort:          22,
		PublicKey:        "ssh-ed25519 QUFBQQ==",
		ControlProtocols: []int{1},
	})
	cmdRepo, _ := commandfile.Open(filepath.Join(dir, "commands.json"))
	delRepo, _ := commandfile.OpenDeliveryRepository(filepath.Join(dir, "deliveries.json"))
	cmdSvc := command.NewService(cmdRepo, nil)
	s := &Server{
		Registry:     reg,
		Broker:       broker.New(),
		Commands:     cmdSvc,
		DeliveryRepo: delRepo,
		Log:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	// High-risk shutdown with listeners=0 must NOT requeue
	shut, _, err := cmdSvc.Create(command.CreateRequest{
		Kind:          command.KindShutdown,
		DeviceID:      "dev-1",
		RequestedBy:   command.Actor{Type: "user", ID: "u1"},
		TimeoutPolicy: command.TimeoutPolicy{Accept: 15 * time.Second, Finish: time.Minute},
		Protocol:      1,
	})
	if err != nil {
		t.Fatal(err)
	}
	shutStarted, err := cmdSvc.StartDispatch(shut.ID)
	if err != nil {
		t.Fatal(err)
	}
	shutDone, err := s.finishDispatch(shutStarted, 0)
	if err != nil {
		t.Fatalf("finishDispatch shutdown failed: %v", err)
	}
	if shutDone.Status != command.StatusFailed {
		t.Fatalf("offline shutdown status=%s want failed (never queued)", shutDone.Status)
	}

	// Retryable ssh_keys command: multiple dispatch attempts produce distinct Delivery IDs
	syncCmd, _, err := cmdSvc.Create(command.CreateRequest{
		Kind:          command.KindSSHKeys,
		DeviceID:      "dev-1",
		RequestedBy:   command.Actor{Type: "user", ID: "u1"},
		TimeoutPolicy: command.TimeoutPolicy{Accept: 15 * time.Second, Finish: 5 * time.Minute},
		Protocol:      1,
	})
	if err != nil {
		t.Fatal(err)
	}
	attempt1, err := cmdSvc.StartDispatch(syncCmd.ID)
	if err != nil {
		t.Fatal(err)
	}
	requeued, err := s.finishDispatch(attempt1, 0)
	if err != nil || requeued.Status != command.StatusQueued {
		t.Fatalf("first offline dispatch should requeue: status=%s err=%v", requeued.Status, err)
	}

	attempt2, err := cmdSvc.StartDispatch(syncCmd.ID)
	if err != nil {
		t.Fatal(err)
	}
	dispatched, err := s.finishDispatch(attempt2, 1)
	if err != nil || dispatched.Status != command.StatusDispatched {
		t.Fatalf("second dispatch should succeed with unique Delivery ID: status=%s err=%v", dispatched.Status, err)
	}
	if _, err := delRepo.Get(string(syncCmd.ID) + ":1"); err != nil {
		t.Fatalf("expected delivery record :1: %v", err)
	}
	// Another dispatch attempt for the same command gets :2 without collision
	if nextID := s.nextDeliveryID(syncCmd.ID); nextID != string(syncCmd.ID)+":2" {
		t.Fatalf("nextDeliveryID = %q, want :2", nextID)
	}
}
