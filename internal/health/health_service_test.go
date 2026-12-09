package health

import (
	"context"
	"os"
	"testing"
	"time"
)

type mockFactsPort100 struct {
	devices map[string]*DeviceFactSummary
	ids     []string
}

func (m *mockFactsPort100) GetDeviceFacts(ctx context.Context, deviceID string) (*DeviceFactSummary, error) {
	return m.devices[deviceID], nil
}

func (m *mockFactsPort100) ListAllDeviceIDs(ctx context.Context) ([]string, error) {
	return m.ids, nil
}

type mockSSHPort struct{}

func (m *mockSSHPort) GetDesiredKeySet(ctx context.Context) (int64, string, bool, error) {
	return 1, "hash1", true, nil
}

type mockDDNSPort struct{}

func (m *mockDDNSPort) GetDeviceDDNSState(ctx context.Context, deviceID string) (*DDNSDeviceState, error) {
	return &DDNSDeviceState{Enabled: false}, nil
}

type mockCmdPort struct{}

func (m *mockCmdPort) GetLatestCommand(ctx context.Context, deviceID, cmdType string) (*CommandSummary, error) {
	return nil, nil
}

type mockVersionPort struct{}

func (m *mockVersionPort) GetVersionPolicy(ctx context.Context) (string, string, error) {
	return "v0.6.0", "v0.5.0", nil
}

func setup100DevicesEnv(t testing.TB) (*Service, func()) {
	tmpDir, err := os.MkdirTemp("", "health_100dev_*")
	if err != nil {
		t.Fatal(err)
	}

	repo, err := NewFileRepository(tmpDir)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		t.Fatal(err)
	}

	now := time.Now().UTC()
	devices := make(map[string]*DeviceFactSummary, 100)
	ids := make([]string, 0, 100)

	for i := 1; i <= 100; i++ {
		id := "dev-bench-" + time.Duration(i).String()
		ids = append(ids, id)
		devices[id] = &DeviceFactSummary{
			ID:             id,
			Hostname:       "node-" + id,
			AgentVersion:   "v0.6.0",
			OS:             "linux",
			Arch:           "amd64",
			LastSeenAt:     now,
			Connected:      true,
			SyncStatus:     "synced",
			AppliedVersion: 1,
			AppliedHash:    "hash1",
			RuntimeFacts: &RuntimeFacts{
				ObservedAt:           now,
				MemoryTotalBytes:     16 * 1024 * 1024 * 1024,
				MemoryAvailableBytes: 8 * 1024 * 1024 * 1024,
				DiskMount:            "/",
				DiskTotalBytes:       500 * 1024 * 1024 * 1024,
				DiskAvailableBytes:   300 * 1024 * 1024 * 1024,
			},
		}
	}

	svc := NewService(ServiceConfig{
		Config:      DefaultEvaluatorConfig(),
		Repo:        repo,
		FactsPort:   &mockFactsPort100{devices: devices, ids: ids},
		SSHPort:     &mockSSHPort{},
		DDNSPort:    &mockDDNSPort{},
		CmdPort:     &mockCmdPort{},
		VersionPort: &mockVersionPort{},
		Clock:       NewRealClock(),
	})

	cleanup := func() {
		_ = os.RemoveAll(tmpDir)
	}
	return svc, cleanup
}

func TestService_EvaluateAll_100Devices_Performance(t *testing.T) {
	svc, cleanup := setup100DevicesEnv(t)
	defer cleanup()

	ctx := context.Background()
	start := time.Now()
	if err := svc.EvaluateAll(ctx); err != nil {
		t.Fatalf("EvaluateAll failed: %v", err)
	}
	elapsed := time.Since(start)

	t.Logf("100 devices EvaluateAll completed in: %v", elapsed)
	if elapsed >= maxEvaluateAll100DevicesDuration {
		t.Fatalf("expected 100 devices sweep to complete in < %v, took %v", maxEvaluateAll100DevicesDuration, elapsed)
	}

	summary, err := svc.GetSummary(ctx)
	if err != nil {
		t.Fatalf("GetSummary failed: %v", err)
	}
	if summary.Total != 100 || summary.Healthy != 100 {
		t.Fatalf("expected 100 healthy devices, got %+v", summary)
	}
}

func BenchmarkService_EvaluateAll_100Devices(b *testing.B) {
	svc, cleanup := setup100DevicesEnv(b)
	defer cleanup()

	ctx := context.Background()
	b.ResetTimer()
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		if err := svc.EvaluateAll(ctx); err != nil {
			b.Fatalf("EvaluateAll failed: %v", err)
		}
	}
}

type mockPerDeviceSSHPort struct {
	globalHash    string
	perDeviceHash map[string]string
	calledWith    []string
}

func (m *mockPerDeviceSSHPort) GetDesiredKeySet(ctx context.Context) (int64, string, bool, error) {
	return 1, m.globalHash, true, nil
}

func (m *mockPerDeviceSSHPort) GetDeviceDesiredKeySet(ctx context.Context, deviceID string) (int64, string, bool, error) {
	m.calledWith = append(m.calledWith, deviceID)
	return 0, m.perDeviceHash[deviceID], true, nil
}

type errMissingFactsPort struct {
	err error
}

func (m errMissingFactsPort) GetDeviceFacts(context.Context, string) (*DeviceFactSummary, error) {
	return nil, m.err
}

func (m errMissingFactsPort) ListAllDeviceIDs(context.Context) ([]string, error) {
	return nil, nil
}

func TestService_EvaluateDeviceMissingDeviceDoesNotPersistGhostSnapshot(t *testing.T) {
	repo, err := NewFileRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(ServiceConfig{
		Config:    DefaultEvaluatorConfig(),
		Repo:      repo,
		FactsPort: errMissingFactsPort{err: os.ErrNotExist},
		Clock:     NewRealClock(),
	})

	if _, err := svc.EvaluateDevice(context.Background(), "deleted-dev"); err == nil {
		t.Fatal("expected EvaluateDevice error for missing device, got nil")
	}
	snaps, err := svc.ListSnapshots(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snaps) != 0 {
		t.Fatalf("expected 0 persisted snapshots, got %+v", snaps)
	}
	summary, err := svc.GetSummary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if summary.Total != 0 {
		t.Fatalf("expected empty summary after missing device evaluation, got %+v", summary)
	}
}

type mockPerDeviceVersionPort struct {
	globalRec    string
	perDeviceRec map[string]string
	calledWith   []string
}

func (m *mockPerDeviceVersionPort) GetVersionPolicy(context.Context) (string, string, error) {
	return m.globalRec, "", nil
}

func (m *mockPerDeviceVersionPort) GetDeviceVersionPolicy(_ context.Context, deviceID string) (string, string, error) {
	m.calledWith = append(m.calledWith, deviceID)
	return m.perDeviceRec[deviceID], "", nil
}

func TestService_EvaluateDeviceUsesDeviceVersionPolicyPort(t *testing.T) {
	repo, err := NewFileRepository(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 9, 5, 0, 0, 0, time.UTC)
	devID := "openwrt-router-1"
	verPort := &mockPerDeviceVersionPort{
		globalRec:    "v0.6.35",
		perDeviceRec: map[string]string{devID: "v0.6.37"},
	}
	svc := NewService(ServiceConfig{
		Config: DefaultEvaluatorConfig(),
		Repo:   repo,
		FactsPort: &mockFactsPort100{
			ids: []string{devID},
			devices: map[string]*DeviceFactSummary{
				devID: {
					ID:           devID,
					Hostname:     "ax6000",
					AgentVersion: "v0.6.36",
					LastSeenAt:   now,
					Connected:    true,
				},
			},
		},
		VersionPort: verPort,
		Clock:       ClockFunc(func() time.Time { return now }),
	})

	snap, err := svc.EvaluateDevice(context.Background(), devID)
	if err != nil {
		t.Fatalf("EvaluateDevice failed: %v", err)
	}
	if len(verPort.calledWith) != 1 || verPort.calledWith[0] != devID {
		t.Fatalf("expected GetDeviceVersionPolicy called with %q, got %v", devID, verPort.calledWith)
	}
	if snap.Status != StatusDegraded || len(snap.Reasons) == 0 || snap.Reasons[0].Code != "agent_version_outdated" {
		t.Fatalf("expected agent_version_outdated against per-device v0.6.37, got %s (reasons=%+v)", snap.Status, snap.Reasons)
	}
	if got := snap.Reasons[0].Evidence["recommended_version"]; got != "v0.6.37" {
		t.Fatalf("expected recommended_version=v0.6.37, got %v", got)
	}
}
