package versionstatus

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homeagent/internal/githubrelease"
)

type fakeFetcher struct {
	releases map[githubrelease.Component]*githubrelease.Release
	errors   map[githubrelease.Component]error
	calls    map[githubrelease.Component]int
}

func (f *fakeFetcher) GetLatestComponentRelease(_ context.Context, component githubrelease.Component, _ bool) (*githubrelease.Release, error) {
	if f.calls != nil {
		f.calls[component]++
	}
	if err := f.errors[component]; err != nil {
		return nil, err
	}
	return f.releases[component], nil
}

func TestServiceKeepsComponentFailuresIsolatedAndPersists(t *testing.T) {
	now := time.Date(2026, 9, 11, 4, 0, 0, 0, time.UTC)
	fetcher := &fakeFetcher{
		releases: map[githubrelease.Component]*githubrelease.Release{
			githubrelease.ComponentServer: releaseWithAssets(githubrelease.ComponentServer, 10, "server-v0.6.15", "v0.6.15"),
			githubrelease.ComponentAgent:  releaseWithAssets(githubrelease.ComponentAgent, 20, "agent-v0.6.16", "v0.6.16"),
		},
		errors: map[githubrelease.Component]error{},
	}
	path := filepath.Join(t.TempDir(), "version-status.json")
	svc, err := NewService(fetcher, FileRepository{Path: path}, "v0.6.14", func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Refresh(context.Background(), githubrelease.ComponentServer, true); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Refresh(context.Background(), githubrelease.ComponentAgent, true); err != nil {
		t.Fatal(err)
	}

	fetcher.errors[githubrelease.ComponentServer] = errors.New("rate limited")
	now = now.Add(7 * time.Hour)
	server, err := svc.Refresh(context.Background(), githubrelease.ComponentServer, true)
	if err == nil || server.Status != StatusStale || server.LatestVersion != "v0.6.15" || server.ErrorCode == "" {
		t.Fatalf("unexpected stale server snapshot: %+v err=%v", server, err)
	}
	if server.ConsecutiveFailures != 1 || server.RetryAt.Before(now.Add(5*time.Minute)) || !server.RetryAt.Before(now.Add(6*time.Minute)) {
		t.Fatalf("unexpected first retry schedule: %+v", server)
	}
	agent := svc.Snapshot(githubrelease.ComponentAgent)
	if agent.Status != StatusStale || agent.LatestVersion != "v0.6.16" || agent.ErrorCode != "" {
		t.Fatalf("agent channel was polluted: %+v", agent)
	}

	restored, err := NewService(fetcher, FileRepository{Path: path}, "v0.6.14", func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if got := restored.Snapshot(githubrelease.ComponentAgent); got.LatestVersion != "v0.6.16" {
		t.Fatalf("persisted agent snapshot not restored: %+v", got)
	}
}

func TestServiceExpiresUntrustedSnapshotAfterMaxStaleAge(t *testing.T) {
	now := time.Date(2026, 9, 11, 4, 0, 0, 0, time.UTC)
	fetcher := &fakeFetcher{
		releases: map[githubrelease.Component]*githubrelease.Release{
			githubrelease.ComponentServer: releaseWithAssets(githubrelease.ComponentServer, 10, "server-v0.6.15", "v0.6.15"),
		},
		errors: map[githubrelease.Component]error{},
	}
	svc, err := NewService(fetcher, FileRepository{Path: filepath.Join(t.TempDir(), "state.json")}, "v0.6.14", func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Refresh(context.Background(), githubrelease.ComponentServer, true); err != nil {
		t.Fatal(err)
	}
	now = now.Add(25 * time.Hour)
	if got := svc.Snapshot(githubrelease.ComponentServer); got.Status != StatusUnknown || got.LatestVersion != "" || got.UpdateState != UpdateUnknown {
		t.Fatalf("expired snapshot must not participate in decisions: %+v", got)
	}
}

type failingSaveRepository struct{ state persistedState }

func (r *failingSaveRepository) Load() (persistedState, error) { return r.state, nil }
func (r *failingSaveRepository) Save(persistedState) error     { return errors.New("disk full") }

func TestRefreshDoesNotPublishUnpersistedSnapshot(t *testing.T) {
	repo := &failingSaveRepository{state: persistedState{SchemaVersion: 1, Channels: map[githubrelease.Component]Snapshot{}}}
	fetcher := &fakeFetcher{releases: map[githubrelease.Component]*githubrelease.Release{
		githubrelease.ComponentServer: releaseWithAssets(githubrelease.ComponentServer, 10, "server-v0.6.15", "v0.6.15"),
	}, errors: map[githubrelease.Component]error{}}
	svc, err := NewService(fetcher, repo, "v0.6.14", time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Refresh(context.Background(), githubrelease.ComponentServer, true); err == nil {
		t.Fatal("persistence failure must fail refresh")
	}
	if got := svc.Snapshot(githubrelease.ComponentServer); got.LatestVersion != "" || got.Status != StatusUnknown {
		t.Fatalf("unpersisted result became visible: %+v", got)
	}
}

func releaseWithAssets(component githubrelease.Component, id int64, tag, componentVersion string) *githubrelease.Release {
	release := &githubrelease.Release{ID: id, TagName: tag, Version: componentVersion, HTMLURL: "https://example/" + string(component)}
	for i, name := range githubrelease.RequiredAssetNames(component) {
		release.Assets = append(release.Assets, githubrelease.Asset{ID: int64(i + 1), Name: name, Size: 10, BrowserDownloadURL: "https://example/" + name})
	}
	return release
}

func TestClassifyErrorBadCredentials(t *testing.T) {
	err401 := errors.New("github api returned status 401 for releases list")
	if code := classifyError(err401); code != "bad_credentials" {
		t.Fatalf("expected bad_credentials, got %q", code)
	}

	errBadCreds := errors.New("github api returned 401: bad credentials")
	if code := classifyError(errBadCreds); code != "bad_credentials" {
		t.Fatalf("expected bad_credentials, got %q", code)
	}
}

func TestRefreshContextCanceledDoesNotPoisonSnapshotOrDisk(t *testing.T) {
	now := time.Date(2026, 9, 11, 4, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "version-status.json")
	fetcher := &fakeFetcher{
		releases: map[githubrelease.Component]*githubrelease.Release{
			githubrelease.ComponentServer: releaseWithAssets(githubrelease.ComponentServer, 10, "server-v0.6.15", "v0.6.15"),
			githubrelease.ComponentAgent:  releaseWithAssets(githubrelease.ComponentAgent, 20, "agent-v0.6.16", "v0.6.16"),
		},
		errors: map[githubrelease.Component]error{
			githubrelease.ComponentAgent: fmt.Errorf("list github releases: %w", context.Canceled),
		},
	}
	repo := FileRepository{Path: path}
	svc, err := NewService(fetcher, repo, "v0.6.14", func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	snap, err := svc.Refresh(canceledCtx, githubrelease.ComponentAgent, true)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled error, got %v", err)
	}
	if snap.Status != StatusUnknown || snap.ErrorMessage != "" || !snap.CheckedAt.IsZero() || snap.ConsecutiveFailures != 0 {
		t.Fatalf("canceled refresh poisoned empty snapshot: %+v", snap)
	}
	reloaded, err := NewService(fetcher, repo, "v0.6.14", func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Snapshot(githubrelease.ComponentAgent); got.Status != StatusUnknown || got.ErrorMessage != "" || !got.CheckedAt.IsZero() {
		t.Fatalf("canceled refresh poisoned persisted snapshot: %+v", got)
	}

	// Next non-forced refresh succeeds immediately because CheckedAt was not poisoned.
	delete(fetcher.errors, githubrelease.ComponentAgent)
	snap, err = svc.Refresh(context.Background(), githubrelease.ComponentAgent, false)
	if err != nil || snap.Status != StatusAvailable || snap.LatestVersion != "v0.6.16" {
		t.Fatalf("subsequent non-forced refresh failed: snap=%+v err=%v", snap, err)
	}

	// Canceled error on existing StatusAvailable snapshot must keep it available cleanly.
	now = now.Add(11 * time.Minute)
	fetcher.errors[githubrelease.ComponentAgent] = fmt.Errorf("list github releases: %w", context.Canceled)
	snap, err = svc.Refresh(context.Background(), githubrelease.ComponentAgent, true)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled error, got %v", err)
	}
	if snap.Status != StatusAvailable || snap.LatestVersion != "v0.6.16" || snap.ErrorMessage != "" || snap.ConsecutiveFailures != 0 {
		t.Fatalf("canceled refresh polluted available snapshot: %+v", snap)
	}
	reloaded, err = NewService(fetcher, repo, "v0.6.14", func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Snapshot(githubrelease.ComponentAgent); got.Status != StatusAvailable || got.ErrorMessage != "" || got.ConsecutiveFailures != 0 {
		t.Fatalf("canceled refresh polluted persisted available snapshot: %+v", got)
	}

	// DeadlineExceeded must still be recorded as github_unavailable.
	fetcher.errors[githubrelease.ComponentServer] = fmt.Errorf("list github releases: %w", context.DeadlineExceeded)
	serverSnap, err := svc.Refresh(context.Background(), githubrelease.ComponentServer, true)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded error, got %v", err)
	}
	if serverSnap.Status != StatusError || serverSnap.ErrorCode != "github_unavailable" || serverSnap.ConsecutiveFailures != 1 || !strings.Contains(serverSnap.ErrorMessage, "context deadline exceeded") {
		t.Fatalf("expected recorded deadline exceeded error snapshot, got %+v", serverSnap)
	}
}

func TestServiceSelfHealsPersistedCanceledErrorSnapshot(t *testing.T) {
	now := time.Date(2026, 9, 11, 4, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "version-status.json")
	repo := FileRepository{Path: path}
	poisoned := persistedState{
		SchemaVersion: 1,
		Channels: map[githubrelease.Component]Snapshot{
			githubrelease.ComponentAgent: {
				Component:           githubrelease.ComponentAgent,
				Status:              StatusError,
				UpdateState:         UpdateUnknown,
				CheckedAt:           now.Add(-time.Minute),
				RetryAt:             now.Add(5 * time.Minute),
				ConsecutiveFailures: 1,
				ErrorCode:           "github_unavailable",
				ErrorMessage:        `list github releases: Get "https://api.github.com/repos/RokiLai/home-agent/releases?per_page=100&page=1": context canceled`,
			},
			githubrelease.ComponentServer: {
				Component:           githubrelease.ComponentServer,
				Status:              StatusStale,
				CurrentVersion:      "v0.6.14",
				LatestVersion:       "v0.6.15",
				UpdateState:         UpdateAvailable,
				LastSuccessAt:       now.Add(-2 * time.Minute),
				CheckedAt:           now.Add(-time.Minute),
				RetryAt:             now.Add(5 * time.Minute),
				ConsecutiveFailures: 1,
				Stale:               true,
				ErrorCode:           "github_unavailable",
				ErrorMessage:        `list github releases: context canceled`,
			},
		},
	}
	if err := repo.Save(poisoned); err != nil {
		t.Fatal(err)
	}

	fetcher := &fakeFetcher{
		releases: map[githubrelease.Component]*githubrelease.Release{
			githubrelease.ComponentServer: releaseWithAssets(githubrelease.ComponentServer, 10, "server-v0.6.15", "v0.6.15"),
			githubrelease.ComponentAgent:  releaseWithAssets(githubrelease.ComponentAgent, 20, "agent-v0.6.16", "v0.6.16"),
		},
		errors: map[githubrelease.Component]error{},
		calls:  map[githubrelease.Component]int{},
	}
	svc, err := NewService(fetcher, repo, "v0.6.14", func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}

	if !svc.Due(githubrelease.ComponentAgent) || !svc.Due(githubrelease.ComponentServer) {
		t.Fatalf("expected Due=true for self-healed channels: agent=%v server=%v", svc.Due(githubrelease.ComponentAgent), svc.Due(githubrelease.ComponentServer))
	}
	agentSnap := svc.Snapshot(githubrelease.ComponentAgent)
	if agentSnap.Status != StatusUnknown || agentSnap.ErrorMessage != "" {
		t.Fatalf("expected normalized agent snapshot without canceled error, got %+v", agentSnap)
	}
	serverSnap := svc.Snapshot(githubrelease.ComponentServer)
	if serverSnap.Status != StatusAvailable || serverSnap.ErrorMessage != "" || serverSnap.LatestVersion != "v0.6.15" || serverSnap.UpdateState != UpdateAvailable {
		t.Fatalf("expected server snapshot recovered to available, got %+v", serverSnap)
	}

	// Non-forced Refresh must bypass the 10-minute cache window and heal agent on disk.
	healed, err := svc.Refresh(context.Background(), githubrelease.ComponentAgent, false)
	if err != nil {
		t.Fatal(err)
	}
	if fetcher.calls[githubrelease.ComponentAgent] != 1 {
		t.Fatalf("expected fetcher to be called once, got %d", fetcher.calls[githubrelease.ComponentAgent])
	}
	if healed.Status != StatusAvailable || healed.LatestVersion != "v0.6.16" || healed.ErrorMessage != "" {
		t.Fatalf("expected healed available agent snapshot, got %+v", healed)
	}
}

func TestServiceReconcilesServerCacheAfterUpgrade(t *testing.T) {
	now := time.Date(2026, 9, 11, 4, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "version-status.json")
	repo := FileRepository{Path: path}
	fetcher := &fakeFetcher{
		releases: map[githubrelease.Component]*githubrelease.Release{
			githubrelease.ComponentServer: releaseWithAssets(githubrelease.ComponentServer, 10, "server-v0.6.72", "v0.6.72"),
		},
		errors: map[githubrelease.Component]error{},
		calls:  map[githubrelease.Component]int{},
	}

	oldSvc, err := NewService(fetcher, repo, "v0.6.71", func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	snap, err := oldSvc.Refresh(context.Background(), githubrelease.ComponentServer, true)
	if err != nil {
		t.Fatal(err)
	}
	if snap.CurrentVersion != "v0.6.71" || snap.UpdateState != UpdateAvailable {
		t.Fatalf("unexpected pre-upgrade snapshot: %+v", snap)
	}

	// Simulate process restart after upgrading server binary to v0.6.72 within 1 minute.
	now = now.Add(time.Minute)
	upgradedSvc, err := NewService(fetcher, repo, "v0.6.72", func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	beforeRefresh := upgradedSvc.Snapshot(githubrelease.ComponentServer)
	if beforeRefresh.CurrentVersion != "v0.6.72" || beforeRefresh.LatestVersion != "v0.6.72" || beforeRefresh.UpdateState != UpdateCurrent || !beforeRefresh.CheckedAt.IsZero() {
		t.Fatalf("expected reconciled post-upgrade snapshot before refresh, got %+v", beforeRefresh)
	}
	if !upgradedSvc.Due(githubrelease.ComponentServer) {
		t.Fatal("expected Due=true after server version changed")
	}

	fetcher.releases[githubrelease.ComponentServer] = releaseWithAssets(githubrelease.ComponentServer, 11, "server-v0.6.73", "v0.6.73")
	callsBefore := fetcher.calls[githubrelease.ComponentServer]
	afterRefresh, err := upgradedSvc.Refresh(context.Background(), githubrelease.ComponentServer, false)
	if err != nil {
		t.Fatal(err)
	}
	if fetcher.calls[githubrelease.ComponentServer] != callsBefore+1 {
		t.Fatalf("expected non-forced Refresh to bypass 10m cache after upgrade; calls=%d", fetcher.calls[githubrelease.ComponentServer]-callsBefore)
	}
	if afterRefresh.LatestVersion != "v0.6.73" || afterRefresh.UpdateState != UpdateAvailable || afterRefresh.CurrentVersion != "v0.6.72" {
		t.Fatalf("unexpected post-refresh snapshot: %+v", afterRefresh)
	}
	persisted, err := repo.Load()
	if err != nil {
		t.Fatal(err)
	}
	if persisted.Channels[githubrelease.ComponentServer].CurrentVersion != "v0.6.72" {
		t.Fatalf("expected persisted CurrentVersion v0.6.72, got %q", persisted.Channels[githubrelease.ComponentServer].CurrentVersion)
	}

	// Verify old-version StatusError with future RetryAt is also cleared on upgrade.
	errState := persistedState{
		SchemaVersion: 1,
		Channels: map[githubrelease.Component]Snapshot{
			githubrelease.ComponentServer: {
				Component:           githubrelease.ComponentServer,
				Status:              StatusError,
				CurrentVersion:      "v0.6.72",
				UpdateState:         UpdateUnknown,
				CheckedAt:           now,
				RetryAt:             now.Add(10 * time.Minute),
				ConsecutiveFailures: 2,
				ErrorCode:           "github_unavailable",
				ErrorMessage:        "temporary outage",
			},
		},
	}
	if err := repo.Save(errState); err != nil {
		t.Fatal(err)
	}
	upgradedAgain, err := NewService(fetcher, repo, "v0.6.73", func() time.Time { return now.Add(time.Minute) })
	if err != nil {
		t.Fatal(err)
	}
	cleared := upgradedAgain.Snapshot(githubrelease.ComponentServer)
	if cleared.Status != StatusUnknown || cleared.ErrorMessage != "" || cleared.CurrentVersion != "v0.6.73" || !upgradedAgain.Due(githubrelease.ComponentServer) {
		t.Fatalf("expected old StatusError cleared on upgrade, got %+v", cleared)
	}
	refreshed, err := upgradedAgain.Refresh(context.Background(), githubrelease.ComponentServer, false)
	if err != nil || refreshed.Status != StatusAvailable || refreshed.UpdateState != UpdateCurrent {
		t.Fatalf("expected immediate refresh after upgrade from StatusError, snap=%+v err=%v", refreshed, err)
	}
}

func TestServiceTracksOpenWrtChannelIndependently(t *testing.T) {
	now := time.Date(2026, 12, 9, 5, 0, 0, 0, time.UTC)
	fetcher := &fakeFetcher{
		releases: map[githubrelease.Component]*githubrelease.Release{
			githubrelease.ComponentAgent:        releaseWithAssets(githubrelease.ComponentAgent, 21, "agent-v0.6.35", "v0.6.35"),
			githubrelease.ComponentAgentOpenWrt: releaseWithAssets(githubrelease.ComponentAgentOpenWrt, 22, "agent-openwrt-v0.6.37", "v0.6.37"),
		},
		errors: map[githubrelease.Component]error{},
	}
	path := filepath.Join(t.TempDir(), "version-status.json")
	svc, err := NewService(fetcher, FileRepository{Path: path}, "v0.6.83", func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Refresh(context.Background(), githubrelease.ComponentAgent, true); err != nil {
		t.Fatal(err)
	}
	snap, err := svc.Refresh(context.Background(), githubrelease.ComponentAgentOpenWrt, true)
	if err != nil {
		t.Fatalf("refresh openwrt channel failed: %v", err)
	}
	if snap.Status != StatusAvailable || snap.LatestVersion != "v0.6.37" {
		t.Fatalf("unexpected openwrt snapshot: %+v", snap)
	}

	reloaded, err := NewService(fetcher, FileRepository{Path: path}, "v0.6.83", func() time.Time { return now.Add(time.Minute) })
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Snapshot(githubrelease.ComponentAgentOpenWrt); got.LatestVersion != "v0.6.37" || got.Status != StatusAvailable {
		t.Fatalf("expected persisted openwrt snapshot v0.6.37, got %+v", got)
	}
	if got := reloaded.Snapshot(githubrelease.ComponentAgent); got.LatestVersion != "v0.6.35" {
		t.Fatalf("expected agent snapshot unchanged at v0.6.35, got %+v", got)
	}
}
