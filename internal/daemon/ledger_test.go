package daemon

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCommandLedgerPersistsAndSuppressesDuplicate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.json")
	l, err := openCommandLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	_, execute, err := l.begin("cmd_1", "shutdown", `{}`)
	if err != nil || !execute {
		t.Fatalf("begin: %v %v", execute, err)
	}
	if started, err := l.start("cmd_1"); err != nil || !started {
		t.Fatalf("start: %v %v", started, err)
	}
	ack := []byte(`{"command_id":"cmd_1","status":"succeeded"}`)
	if err = l.commit("cmd_1", ack); err != nil {
		t.Fatal(err)
	}
	reopened, err := openCommandLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	record, execute, err := reopened.begin("cmd_1", "shutdown", `{}`)
	var want, got any
	_ = json.Unmarshal(ack, &want)
	_ = json.Unmarshal(record.Ack, &got)
	if err != nil || execute || record.Stage != "result_committed" || !reflect.DeepEqual(got, want) {
		t.Fatalf("duplicate: %#v execute=%v err=%v", record, execute, err)
	}
	if err = reopened.confirm("cmd_1"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("permissions: %o", info.Mode().Perm())
	}
}

func TestCommandLedgerPermissionPolicyIsPlatformAware(t *testing.T) {
	if err := validateCommandLedgerMode("windows", 0666); err != nil {
		t.Fatalf("Windows ACL-backed file must not be rejected by POSIX mode bits: %v", err)
	}
	if err := validateCommandLedgerMode("linux", 0666); err == nil {
		t.Fatal("POSIX ledger with group/other permissions must be rejected")
	}
	if err := validateCommandLedgerMode("darwin", 0600); err != nil {
		t.Fatalf("POSIX ledger with mode 0600 must be accepted: %v", err)
	}
}

func TestV1AckUsesCanonicalStatusAndCommandID(t *testing.T) {
	var received map[string]any
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{}`)), Header: make(http.Header)}, nil
	})}
	ledger, _ := openCommandLedger("")
	d := &Daemon{cfg: Config{ServerURL: "http://server.invalid", DeviceID: "dev", Token: "token", HTTPClient: client}, log: slog.New(slog.NewTextHandler(io.Discard, nil)), activeServerURL: "http://server.invalid", ledger: ledger}
	ctx := context.WithValue(context.Background(), commandIDContextKey{}, "cmd_1")
	_, _, _ = ledger.begin("cmd_1", "upgrade", `{}`)
	_, _ = ledger.start("cmd_1")
	if err := d.sendAck(ctx, "upgrade", "upgraded", 0, "", ""); err != nil {
		t.Fatal(err)
	}
	if received["command_id"] != "cmd_1" || received["status"] != "succeeded" || received["protocol"] != float64(1) {
		t.Fatalf("unexpected v1 ACK: %v", received)
	}
}

func TestCommandLedgerPersistsLastEventID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.json")
	l, err := openCommandLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.recordEventID("dev-1:00000000000000000001"); err != nil {
		t.Fatal(err)
	}
	r, err := openCommandLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.lastEventID(); got != "dev-1:00000000000000000001" {
		t.Fatalf("last event id %q", got)
	}
}

func TestPostAckAcceptedDoesNotPrematurelyConfirmLedger(t *testing.T) {
	var statuses []string
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		s, _ := body["status"].(string)
		statuses = append(statuses, s)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"success":true}`)), Header: make(http.Header)}, nil
	})}

	ledger, err := openCommandLedger(filepath.Join(t.TempDir(), "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	d := &Daemon{
		cfg:             Config{ServerURL: "http://server.invalid", DeviceID: "dev", Token: "token", HTTPClient: client},
		log:             slog.New(slog.NewTextHandler(io.Discard, nil)),
		activeServerURL: "http://server.invalid",
		ledger:          ledger,
	}

	if _, execute, err := ledger.begin("cmd-2phase", "upgrade", `{}`); err != nil || !execute {
		t.Fatalf("begin: execute=%v err=%v", execute, err)
	}
	if started, err := ledger.start("cmd-2phase"); err != nil || !started {
		t.Fatalf("start: started=%v err=%v", started, err)
	}

	ctx := context.WithValue(context.Background(), commandIDContextKey{}, "cmd-2phase")
	d.sendAccepted(ctx, "upgrade")

	// Phase-1 accepted must keep ledger non-confirmed (interrupted() still returns side_effect_started).
	interrupted := ledger.interrupted()
	if len(interrupted) != 1 || interrupted[0].CommandID != "cmd-2phase" || interrupted[0].Stage != "side_effect_started" {
		t.Fatalf("accepted ACK must not confirm ledger early; interrupted=%+v", interrupted)
	}

	if err := d.sendAck(ctx, "upgrade", "succeeded", 0, "", ""); err != nil {
		t.Fatalf("terminal sendAck failed: %v", err)
	}
	if got := ledger.interrupted(); len(got) != 0 {
		t.Fatalf("terminal ACK should confirm ledger; remaining interrupted=%+v", got)
	}
	if len(statuses) != 2 || statuses[0] != "accepted" || statuses[1] != "succeeded" {
		t.Fatalf("unexpected ACK sequence: %v", statuses)
	}
}
