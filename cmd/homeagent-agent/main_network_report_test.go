package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"homeagent/internal/routermonitor"
	"homeagent/internal/sshsync"
)

func TestSendNetworkReportReusesRevisionAcrossTransportRetries(t *testing.T) {
	tempDir := t.TempDir()
	store := newRevisionStore(tempDir)
	var mu sync.Mutex
	var receivedRevisions []uint64

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		rev := uint64(req["revision"].(float64))
		mu.Lock()
		receivedRevisions = append(receivedRevisions, rev)
		count := len(receivedRevisions)
		mu.Unlock()

		if count < 3 {
			http.Error(w, "temporary error", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"accepted_revision":` + fmt.Sprint(rev) + `,"changed":true}`))
	}))
	defer server.Close()

	cfg := networkReportConfig{
		ctx:          context.Background(),
		client:       server.Client(),
		serverURLs:   []string{server.URL},
		token:        "test-token",
		deviceID:     "dev-1",
		networkID:    "home",
		reportType:   reportTypeDeviceNetworkState,
		endpointPath: "/api/v1/devices/dev-1/network-state",
		buildPayload: func(rev uint64, observedAt time.Time) (any, error) {
			return map[string]any{"network_id": "home", "revision": rev, "observed_at": observedAt}, nil
		},
		store: store,
	}

	if err := sendNetworkReport(cfg); err != nil {
		t.Fatalf("sendNetworkReport failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(receivedRevisions) != 3 {
		t.Fatalf("expected 3 attempts, got %d", len(receivedRevisions))
	}
	for i, rev := range receivedRevisions {
		if rev != 1 {
			t.Errorf("attempt %d used revision %d, want 1", i+1, rev)
		}
	}
}

func TestSendNetworkReportStructured409CatchupOnce(t *testing.T) {
	tempDir := t.TempDir()
	store := newRevisionStore(tempDir)
	var mu sync.Mutex
	var receivedRevisions []uint64

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		rev := uint64(req["revision"].(float64))
		mu.Lock()
		receivedRevisions = append(receivedRevisions, rev)
		count := len(receivedRevisions)
		mu.Unlock()

		if count == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error":             "revision_conflict",
				"current_revision":  10,
				"received_revision": rev,
			})
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"accepted_revision":` + fmt.Sprint(rev) + `,"changed":true}`))
	}))
	defer server.Close()

	cfg := networkReportConfig{
		ctx:          context.Background(),
		client:       server.Client(),
		serverURLs:   []string{server.URL},
		token:        "test-token",
		deviceID:     "dev-409",
		networkID:    "home",
		reportType:   reportTypeDeviceNetworkState,
		endpointPath: "/api/v1/devices/dev-409/network-state",
		buildPayload: func(rev uint64, observedAt time.Time) (any, error) {
			return map[string]any{"network_id": "home", "revision": rev, "observed_at": observedAt}, nil
		},
		store: store,
	}

	if err := sendNetworkReport(cfg); err != nil {
		t.Fatalf("sendNetworkReport failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(receivedRevisions) != 2 {
		t.Fatalf("expected 2 attempts (initial + catchup), got %d", len(receivedRevisions))
	}
	if receivedRevisions[0] != 1 {
		t.Errorf("initial revision = %d, want 1", receivedRevisions[0])
	}
	if receivedRevisions[1] != 11 {
		t.Errorf("catchup revision = %d, want 11", receivedRevisions[1])
	}

	cur, err := store.Current(revisionKey{ReportType: reportTypeDeviceNetworkState, DeviceID: "dev-409", NetworkID: "home"})
	if err != nil || cur != 11 {
		t.Fatalf("persisted current revision = %d, err = %v", cur, err)
	}
}

func TestSendNetworkReportRejectsInvalid409WithoutCatchup(t *testing.T) {
	cases := []struct {
		name        string
		contentType string
		body        string
	}{
		{name: "plaintext 409", contentType: "text/plain", body: "conflict"},
		{name: "unknown error code", contentType: "application/json", body: `{"error":"other_error","current_revision":10,"received_revision":1}`},
		{name: "mismatched received revision", contentType: "application/json", body: `{"error":"revision_conflict","current_revision":10,"received_revision":99}`},
		{name: "current revision smaller than received", contentType: "application/json", body: `{"error":"revision_conflict","current_revision":0,"received_revision":1}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tempDir := t.TempDir()
			store := newRevisionStore(tempDir)
			var attempts int

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts++
				if tc.contentType != "" {
					w.Header().Set("Content-Type", tc.contentType)
				}
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()

			cfg := networkReportConfig{
				ctx:          ctx,
				client:       server.Client(),
				serverURLs:   []string{server.URL},
				token:        "test-token",
				deviceID:     "dev-invalid-409",
				networkID:    "home",
				reportType:   reportTypeDeviceNetworkState,
				endpointPath: "/api/v1/devices/dev-invalid-409/network-state",
				buildPayload: func(rev uint64, observedAt time.Time) (any, error) {
					return map[string]any{"network_id": "home", "revision": rev, "observed_at": observedAt}, nil
				},
				store: store,
			}

			_ = sendNetworkReport(cfg)

			cur, err := store.Current(revisionKey{ReportType: reportTypeDeviceNetworkState, DeviceID: "dev-invalid-409", NetworkID: "home"})
			if err != nil || cur != 1 {
				t.Fatalf("revision must remain 1 after invalid 409: cur=%d err=%v", cur, err)
			}
		})
	}
}

func TestSendNetworkReportMultiServerCatchupBounded(t *testing.T) {
	tempDir := t.TempDir()
	store := newRevisionStore(tempDir)
	var mu sync.Mutex
	serverARevisions := []uint64{}
	serverBRevisions := []uint64{}

	serverA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		rev := uint64(req["revision"].(float64))
		mu.Lock()
		serverARevisions = append(serverARevisions, rev)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error":             "revision_conflict",
			"current_revision":  5,
			"received_revision": rev,
		})
	}))
	defer serverA.Close()

	serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		rev := uint64(req["revision"].(float64))
		mu.Lock()
		serverBRevisions = append(serverBRevisions, rev)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error":             "revision_conflict",
			"current_revision":  100,
			"received_revision": rev,
		})
	}))
	defer serverB.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	cfg := networkReportConfig{
		ctx:             ctx,
		client:          http.DefaultClient,
		serverURLs:      []string{serverA.URL, serverB.URL},
		getActiveServer: func() string { return serverA.URL },
		token:           "test-token",
		deviceID:        "dev-bounded",
		networkID:       "home",
		reportType:      reportTypeDeviceNetworkState,
		endpointPath:    "/api/v1/devices/dev-bounded/network-state",
		buildPayload: func(rev uint64, observedAt time.Time) (any, error) {
			return map[string]any{"network_id": "home", "revision": rev, "observed_at": observedAt}, nil
		},
		store: store,
	}

	_ = sendNetworkReport(cfg)

	mu.Lock()
	defer mu.Unlock()

	cur, err := store.Current(revisionKey{ReportType: reportTypeDeviceNetworkState, DeviceID: "dev-bounded", NetworkID: "home"})
	if err != nil || cur != 6 {
		t.Fatalf("revision must only advance once to 6 (max(1, 5) + 1), got cur=%d err=%v", cur, err)
	}
	if len(serverARevisions) < 2 {
		t.Fatalf("expected server A to be called at least twice (rev 1 and rev 6), got %v", serverARevisions)
	}
	if serverARevisions[0] != 1 || serverARevisions[1] != 6 {
		t.Errorf("unexpected server A revisions: %v", serverARevisions)
	}
}

func TestSendNetworkReportFailsSafeWhenStoreFails(t *testing.T) {
	tempDir := t.TempDir()
	store := newRevisionStore(tempDir)
	key := revisionKey{ReportType: reportTypeDeviceNetworkState, DeviceID: "dev-exhaust", NetworkID: "home"}
	path := store.pathFor(key)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	record := revisionRecord{SchemaVersion: 99, ReportType: key.ReportType, DeviceID: key.DeviceID, NetworkID: key.NetworkID, Revision: 1}
	b, _ := json.Marshal(record)
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}

	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cfg := networkReportConfig{
		ctx:          context.Background(),
		client:       server.Client(),
		serverURLs:   []string{server.URL},
		token:        "test-token",
		deviceID:     "dev-exhaust",
		networkID:    "home",
		reportType:   reportTypeDeviceNetworkState,
		endpointPath: "/api/v1/devices/dev-exhaust/network-state",
		buildPayload: func(rev uint64, observedAt time.Time) (any, error) {
			return map[string]any{"network_id": "home", "revision": rev, "observed_at": observedAt}, nil
		},
		store: store,
	}

	err := sendNetworkReport(cfg)
	if err == nil || !errors.Is(err, errUnknownRevisionSchema) {
		t.Fatalf("expected unknown schema error, got %v", err)
	}
	if requests != 0 {
		t.Fatalf("HTTP request must not be sent when store fails to allocate, requests=%d", requests)
	}
}

func TestJoinCommandRetiredWithMigrationGuidance(t *testing.T) {
	for _, args := range [][]string{nil, {"--server", "https://example.com", "--token", "legacy"}} {
		err := join(args)
		if err == nil {
			t.Fatalf("join(%v) expected error, got nil", args)
		}
		msg := err.Error()
		for _, want := range []string{"retired", "homeagent-agent claim", "/api/v1/devices/claim"} {
			if !strings.Contains(msg, want) {
				t.Fatalf("join(%v) error %q missing %q", args, msg, want)
			}
		}
	}
}

func TestSyncRouterMonitorEventsResetsOnGapAndLogsCollectError(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))

	gen, cur := syncRouterMonitorEvents(
		context.Background(),
		func(context.Context, string, int64, int) (routermonitor.EventBatch, error) {
			return routermonitor.EventBatch{
				Generation: "g1",
				Events:     []routermonitor.Event{{Seq: 12}},
			}, nil
		},
		func(context.Context, routermonitor.EventBatch) (int64, error) {
			return 0, fmt.Errorf("status 409: %w", routermonitor.ErrGapDetected)
		},
		"g1", 10, logger,
	)
	if gen != "" || cur != 0 {
		t.Fatalf("expected reset cursor (\"\", 0) on ErrGapDetected, got (%q, %d)", gen, cur)
	}
	if !strings.Contains(logBuf.String(), "router_events_gap_detected_resetting_cursor") {
		t.Fatalf("expected gap reset warning log, got: %s", logBuf.String())
	}

	logBuf.Reset()
	gen, cur = syncRouterMonitorEvents(
		context.Background(),
		func(context.Context, string, int64, int) (routermonitor.EventBatch, error) {
			return routermonitor.EventBatch{}, errors.New("ssh timeout")
		},
		func(context.Context, routermonitor.EventBatch) (int64, error) {
			t.Fatal("publish must not be called when collect fails")
			return 0, nil
		},
		"g1", 10, logger,
	)
	if gen != "g1" || cur != 10 {
		t.Fatalf("expected preserved cursor (\"g1\", 10) on collect failure, got (%q, %d)", gen, cur)
	}
	if !strings.Contains(logBuf.String(), "router_events_collect_failed") {
		t.Fatalf("expected collect failed warning log, got: %s", logBuf.String())
	}
}

func TestApplyKeysToPathsUpdatesDropbear(t *testing.T) {
	dir := t.TempDir()
	primary := filepath.Join(dir, "ssh", "authorized_keys")
	dropbear := filepath.Join(dir, "dropbear", "authorized_keys")
	keys := []sshsync.Key{{DeviceID: "dev-1", PublicKey: "ssh-ed25519 QkJCQg=="}}

	if err := applyKeysToPaths(primary, dropbear, keys); err != nil {
		t.Fatalf("applyKeysToPaths failed: %v", err)
	}
	primaryData, err := os.ReadFile(primary)
	if err != nil {
		t.Fatal(err)
	}
	dropbearData, err := os.ReadFile(dropbear)
	if err != nil {
		t.Fatal(err)
	}
	if string(primaryData) != string(dropbearData) || !strings.Contains(string(primaryData), keys[0].PublicKey) {
		t.Fatalf("dropbear/primary content mismatch:\nprimary=%q\ndropbear=%q", string(primaryData), string(dropbearData))
	}

	// Same path should succeed without duplicate overwrite errors.
	if err := applyKeysToPaths(primary, primary, keys); err != nil {
		t.Fatalf("applyKeysToPaths with identical paths failed: %v", err)
	}
}
