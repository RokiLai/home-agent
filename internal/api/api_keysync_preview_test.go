package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"homeagent/internal/broker"
	"homeagent/internal/registry"
	"homeagent/internal/sshsync"
)

func TestDeviceSyncPreviewReadOnlyAndStatus(t *testing.T) {
	regPath := filepath.Join(t.TempDir(), "devices.json")
	seedJSON := `{"devices":[` +
		`{"id":"dev-a","hostname":"dev-a","os":"linux","arch":"amd64","ssh_user":"user","ssh_port":22,"public_key":"ssh-ed25519 QUFBQQ==","addresses":["10.0.0.1"]},` +
		`{"id":"dev-bad","hostname":"dev-bad","os":"linux","arch":"amd64","ssh_user":"user","ssh_port":22,"public_key":"-----BEGIN OPENSSH PRIVATE KEY-----","addresses":["10.0.0.2"]}` +
		`],"grants":[]}`
	if err := os.WriteFile(regPath, []byte(seedJSON), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := registry.Open(regPath)
	if err != nil {
		t.Fatal(err)
	}
	b := broker.New()
	s := &Server{
		Registry:       r,
		Broker:         b,
		Token:          "secret",
		AdminPublicKey: "ssh-ed25519 QURNSU4=",
		Log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	devA, err := r.Get("dev-a")
	if err != nil {
		t.Fatal(err)
	}

	ch, unsub := b.Subscribe("dev-a")
	defer unsub()

	h := s.Handler()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/devices/dev-a/sync-preview", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}

	var resp deviceSyncPreviewResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal preview response: %v", err)
	}
	if !resp.Online || !resp.NeedsSync {
		t.Fatalf("expected online=true needs_sync=true, got %+v", resp)
	}
	if resp.KeyCount != 2 || len(resp.Keys) != 2 {
		t.Fatalf("expected 2 valid keys (admin + dev-a), got %+v", resp.Keys)
	}
	if len(resp.InvalidKeys) != 1 || resp.InvalidKeys[0].DeviceID != "dev-bad" {
		t.Fatalf("expected 1 invalid key for dev-bad, got %+v", resp.InvalidKeys)
	}
	for _, k := range resp.Keys {
		if !strings.HasPrefix(k.Fingerprint, "SHA256:") {
			t.Fatalf("expected SHA256 fingerprint, got %+v", k)
		}
	}

	// Preview must be strictly read-only: no SSE event emitted.
	select {
	case ev := <-ch:
		t.Fatalf("preview must not emit SSE events, got %+v", ev)
	default:
	}

	// Once device applied_hash matches expected_hash, needs_sync becomes false.
	devA.AppliedHash = resp.ExpectedHash
	devA.AppliedVersion = resp.ExpectedVersion
	if _, err := r.Save(devA); err != nil {
		t.Fatal(err)
	}
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/devices/dev-a/sync-preview", nil)
	req2.Header.Set("Authorization", "Bearer secret")
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("second status=%d", w2.Code)
	}
	var resp2 deviceSyncPreviewResponse
	if err := json.Unmarshal(w2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if resp2.NeedsSync {
		t.Fatalf("expected needs_sync=false after hash match, got %+v", resp2)
	}

	// Verify expected hash aligns with sshsync.ComputeKeySetHash.
	wantHash := sshsync.ComputeKeySetHash([]sshsync.Key{
		{DeviceID: "homeagent-admin", PublicKey: "ssh-ed25519 QURNSU4="},
		{DeviceID: "dev-a", PublicKey: "ssh-ed25519 QUFBQQ=="},
	})
	if resp2.ExpectedHash != wantHash {
		t.Fatalf("expected_hash=%q want=%q", resp2.ExpectedHash, wantHash)
	}
}

func TestDeviceSyncPreviewAuthAndNotFound(t *testing.T) {
	r, _ := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	s := &Server{
		Registry: r,
		Broker:   broker.New(),
		Token:    "secret",
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	h := s.Handler()

	unauthReq := httptest.NewRequest(http.MethodGet, "/api/v1/devices/missing/sync-preview", nil)
	unauthW := httptest.NewRecorder()
	h.ServeHTTP(unauthW, unauthReq)
	if unauthW.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status=%d want=401", unauthW.Code)
	}

	missingReq := httptest.NewRequest(http.MethodGet, "/api/v1/devices/missing/sync-preview", nil)
	missingReq.Header.Set("Authorization", "Bearer secret")
	missingW := httptest.NewRecorder()
	h.ServeHTTP(missingW, missingReq)
	if missingW.Code != http.StatusNotFound {
		t.Fatalf("missing device status=%d want=404", missingW.Code)
	}
}
