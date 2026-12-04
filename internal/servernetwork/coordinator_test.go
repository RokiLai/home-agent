package servernetwork

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"sync"
	"testing"
	"time"

	"homeagent/internal/networkaddr"
)

type mockDNSPublisher struct {
	mu          sync.Mutex
	records     map[string][]netip.Addr
	upsertErr   error
	getErr      error
	upsertCalls int
	getCalls    int
}

type failingConfigStore struct {
	*FileStateStore
}

func (f failingConfigStore) SaveConfig(*PersistedConfig) error {
	return errors.New("disk full")
}

func newMockDNSPublisher() *mockDNSPublisher {
	return &mockDNSPublisher{
		records: make(map[string][]netip.Addr),
	}
}

func (m *mockDNSPublisher) GetAAAA(ctx context.Context, record string) ([]netip.Addr, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.getCalls++
	if m.getErr != nil {
		return nil, m.getErr
	}
	return m.records[record], nil
}

func (m *mockDNSPublisher) UpsertAAAA(ctx context.Context, record string, address netip.Addr, ttl int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.upsertCalls++
	if m.upsertErr != nil {
		return m.upsertErr
	}
	m.records[record] = []netip.Addr{address}
	return nil
}

func (m *mockDNSPublisher) DeleteAAAA(ctx context.Context, record string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.records, record)
	return nil
}

func TestCoordinator_ReconcileSuccessAndVerification(t *testing.T) {
	tempDir := t.TempDir()
	store := NewFileStateStore(tempDir)
	pub := newMockDNSPublisher()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	prov := &mockAddressProvider{
		addrs: []networkaddr.ReportedIPv6Address{
			{Address: "240e:390:1234::100", Interface: "en0"},
		},
	}
	collector := NewCollector("en0", prov)

	coord, err := NewCoordinator(Config{
		Enabled:   true,
		Interface: "en0",
		Records:   []string{"hub.example.com"},
		Interval:  100 * time.Millisecond,
		Debounce:  10 * time.Millisecond,
		TTL:       300,
	}, collector, pub, store, logger)
	if err != nil {
		t.Fatalf("failed to create coordinator: %v", err)
	}

	ctx := context.Background()
	if err := coord.Reconcile(ctx); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	state, err := store.Load()
	if err != nil {
		t.Fatalf("load state failed: %v", err)
	}

	rec := state.Records["hub.example.com"]
	if rec == nil {
		t.Fatalf("record state not found")
	}
	if rec.Status != StatusSynced {
		t.Errorf("expected status %s, got %s", StatusSynced, rec.Status)
	}
	if rec.ConfirmedAddress != "240e:390:1234::100" {
		t.Errorf("expected confirmed address 240e:390:1234::100, got %s", rec.ConfirmedAddress)
	}
	if rec.LastError != "" {
		t.Errorf("expected empty last error, got %s", rec.LastError)
	}
}

func TestCoordinator_ReconcileAddressLossPreservesRecord(t *testing.T) {
	tempDir := t.TempDir()
	store := NewFileStateStore(tempDir)
	pub := newMockDNSPublisher()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Pre-populate synced state
	_ = store.Save(&PersistedState{
		Records: map[string]*RecordState{
			"hub.example.com": {
				Record:           "hub.example.com",
				ConfirmedAddress: "240e:390:1234::100",
				ConfirmedVersion: 1,
				Status:           StatusSynced,
			},
		},
	})
	_ = pub.UpsertAAAA(context.Background(), "hub.example.com", netip.MustParseAddr("240e:390:1234::100"), 300)

	// Now address disappears
	prov := &mockAddressProvider{addrs: []networkaddr.ReportedIPv6Address{}}
	collector := NewCollector("en0", prov)

	coord, err := NewCoordinator(Config{
		Enabled:   true,
		Interface: "en0",
		Records:   []string{"hub.example.com"},
	}, collector, pub, store, logger)
	if err != nil {
		t.Fatalf("failed to create coordinator: %v", err)
	}

	if err := coord.Reconcile(context.Background()); err != nil {
		t.Fatalf("unexpected reconcile error: %v", err)
	}

	state, _ := store.Load()
	rec := state.Records["hub.example.com"]
	if rec.Status != StatusWaitingAddress {
		t.Errorf("expected status %s, got %s", StatusWaitingAddress, rec.Status)
	}
	// DNS record must NOT be deleted
	records, _ := pub.GetAAAA(context.Background(), "hub.example.com")
	if len(records) != 1 || records[0].String() != "240e:390:1234::100" {
		t.Errorf("expected preserved DNS record 240e:390:1234::100, got %v", records)
	}
}

func TestCoordinator_AddressChangeRequiresTwoStableObservations(t *testing.T) {
	tempDir := t.TempDir()
	store := NewFileStateStore(tempDir)
	pub := newMockDNSPublisher()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	oldAddress := netip.MustParseAddr("240e:390:1234::100")
	_ = store.Save(&PersistedState{Records: map[string]*RecordState{
		"hub.example.com": {Record: "hub.example.com", ConfirmedAddress: oldAddress.String(), Status: StatusSynced},
	}})
	_ = pub.UpsertAAAA(context.Background(), "hub.example.com", oldAddress, 300)
	pub.upsertCalls = 0
	provider := &mockAddressProvider{addrs: []networkaddr.ReportedIPv6Address{{Address: "240e:390:1234::200", Interface: "en0"}}}
	coord, err := NewCoordinator(Config{Enabled: true, Records: []string{"hub.example.com"}, Debounce: 5 * time.Millisecond}, NewCollector("en0", provider), pub, store, logger)
	if err != nil {
		t.Fatal(err)
	}

	if err := coord.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if pub.upsertCalls != 0 {
		t.Fatalf("first changed observation must not write DNS, got %d calls", pub.upsertCalls)
	}
	time.Sleep(10 * time.Millisecond)
	if err := coord.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if pub.upsertCalls != 1 {
		t.Fatalf("second stable observation must write DNS once, got %d calls", pub.upsertCalls)
	}
}

func TestCoordinator_DetectExternalRewriteAndReconcile(t *testing.T) {
	tempDir := t.TempDir()
	store := NewFileStateStore(tempDir)
	pub := newMockDNSPublisher()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	prov := &mockAddressProvider{
		addrs: []networkaddr.ReportedIPv6Address{
			{Address: "240e:390:1234::100", Interface: "en0"},
		},
	}
	collector := NewCollector("en0", prov)

	coord, _ := NewCoordinator(Config{
		Enabled:   true,
		Interface: "en0",
		Records:   []string{"hub.example.com"},
	}, collector, pub, store, logger)

	_ = coord.Reconcile(context.Background())

	// Simulate external overwrite in DNS
	_ = pub.UpsertAAAA(context.Background(), "hub.example.com", netip.MustParseAddr("2001:db8::999"), 300)

	// Next reconcile detects mismatch and re-upserts desired address
	if err := coord.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	records, _ := pub.GetAAAA(context.Background(), "hub.example.com")
	if len(records) != 1 || records[0].String() != "240e:390:1234::100" {
		t.Errorf("expected recovered DNS record 240e:390:1234::100, got %v", records)
	}
}

func TestCoordinator_ConflictWithExistingDeviceRecords(t *testing.T) {
	tempDir := t.TempDir()
	store := NewFileStateStore(tempDir)
	pub := newMockDNSPublisher()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	prov := &mockAddressProvider{
		addrs: []networkaddr.ReportedIPv6Address{
			{Address: "240e:390:1234::100", Interface: "en0"},
		},
	}
	collector := NewCollector("en0", prov)

	_, err := NewCoordinator(Config{
		Enabled:   true,
		Interface: "en0",
		Records:   []string{"device-a.example.com"},
		ConflictChecker: func(records []string) error {
			for _, r := range records {
				if r == "device-a.example.com" {
					return errors.New("ownership conflict: record already managed by device DDNS")
				}
			}
			return nil
		},
	}, collector, pub, store, logger)

	if err == nil {
		t.Fatalf("expected conflict error, got nil")
	}
}

func TestCoordinator_StartAndStop(t *testing.T) {
	tempDir := t.TempDir()
	store := NewFileStateStore(tempDir)
	pub := newMockDNSPublisher()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	prov := &mockAddressProvider{
		addrs: []networkaddr.ReportedIPv6Address{
			{Address: "240e:390:1234::100", Interface: "en0"},
		},
	}
	collector := NewCollector("en0", prov)

	coord, err := NewCoordinator(Config{
		Enabled:   true,
		Interface: "en0",
		Records:   []string{"hub.example.com"},
		Interval:  20 * time.Millisecond,
		Debounce:  5 * time.Millisecond,
	}, collector, pub, store, logger)
	if err != nil {
		t.Fatalf("failed to create coordinator: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	coord.Start(ctx)
	// Duplicate start should be no-op
	coord.Start(ctx)

	time.Sleep(50 * time.Millisecond)
	coord.Stop()
	// Duplicate stop should be safe
	coord.Stop()
}

func TestCoordinator_ReconcileUpsertFailureAndBackoff(t *testing.T) {
	tempDir := t.TempDir()
	store := NewFileStateStore(tempDir)
	pub := newMockDNSPublisher()
	pub.upsertErr = errors.New("cloudflare api 500 error")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	prov := &mockAddressProvider{
		addrs: []networkaddr.ReportedIPv6Address{
			{Address: "240e:390:1234::100", Interface: "en0"},
		},
	}
	collector := NewCollector("en0", prov)

	coord, _ := NewCoordinator(Config{
		Enabled:    true,
		Interface:  "en0",
		Records:    []string{"hub.example.com"},
		MaxBackoff: 10 * time.Second,
	}, collector, pub, store, logger)

	_ = coord.Reconcile(context.Background())

	state, _ := store.Load()
	rec := state.Records["hub.example.com"]
	if rec.Status != StatusFailed {
		t.Errorf("expected status %s, got %s", StatusFailed, rec.Status)
	}
	if rec.RetryCount != 1 {
		t.Errorf("expected retry count 1, got %d", rec.RetryCount)
	}
	if rec.NextRetryTime == nil {
		t.Errorf("expected non-nil next retry time")
	}

	// Reconcile immediately should be skipped due to backoff
	pub.upsertCalls = 0
	_ = coord.Reconcile(context.Background())
	if pub.upsertCalls != 0 {
		t.Errorf("expected 0 upsert calls during backoff, got %d", pub.upsertCalls)
	}
}

func TestCoordinator_ReconcileVerificationMismatch(t *testing.T) {
	tempDir := t.TempDir()
	store := NewFileStateStore(tempDir)
	pub := newMockDNSPublisher()
	// Upsert succeeds, but GetAAAA returns mismatched IP
	pub.getErr = errors.New("dns timeout")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	prov := &mockAddressProvider{
		addrs: []networkaddr.ReportedIPv6Address{
			{Address: "240e:390:1234::100", Interface: "en0"},
		},
	}
	collector := NewCollector("en0", prov)

	coord, _ := NewCoordinator(Config{
		Enabled:   true,
		Interface: "en0",
		Records:   []string{"hub.example.com"},
	}, collector, pub, store, logger)

	_ = coord.Reconcile(context.Background())

	state, _ := store.Load()
	rec := state.Records["hub.example.com"]
	if rec.Status != StatusFailed {
		t.Errorf("expected status %s on verification failure, got %s", StatusFailed, rec.Status)
	}
}

func TestCoordinator_ReconcileDisabled(t *testing.T) {
	tempDir := t.TempDir()
	store := NewFileStateStore(tempDir)
	pub := newMockDNSPublisher()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	coord, _ := NewCoordinator(Config{
		Enabled:   false,
		Interface: "en0",
		Records:   []string{"hub.example.com"},
	}, nil, pub, store, logger)

	_ = coord.Reconcile(context.Background())

	state, _ := store.Load()
	rec := state.Records["hub.example.com"]
	if rec.Status != StatusDisabled {
		t.Errorf("expected status %s, got %s", StatusDisabled, rec.Status)
	}
}

func TestCoordinator_InvalidConfigValidation(t *testing.T) {
	pub := newMockDNSPublisher()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	coord, err := NewCoordinator(Config{
		Enabled:   true,
		Interface: "",
		Records:   []string{"hub.example.com"},
	}, nil, pub, nil, logger)
	if err != nil || coord == nil {
		t.Fatalf("automatic interface configuration should be accepted, got %v", err)
	}

	_, err = NewCoordinator(Config{
		Enabled:   true,
		Interface: "en0",
		Records:   nil,
	}, nil, pub, nil, logger)
	if err == nil {
		t.Fatalf("expected error for empty records")
	}
}

func TestCoordinator_GetStatusAndUpdateConfig(t *testing.T) {
	tempDir := t.TempDir()
	store := NewFileStateStore(tempDir)
	pub := newMockDNSPublisher()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	prov := &mockAddressProvider{
		addrs: []networkaddr.ReportedIPv6Address{
			{Address: "240e:390:1234::100", Interface: "en0"},
		},
	}
	collector := NewCollector("en0", prov)

	coord, err := NewCoordinator(Config{
		Enabled:   false,
		Interface: "en0",
		Records:   []string{"hub.example.com"},
	}, collector, pub, store, logger)
	if err != nil {
		t.Fatalf("failed to create coordinator: %v", err)
	}

	ctx := context.Background()
	status := coord.GetStatus(ctx)
	if status.Enabled || status.Status != StatusDisabled {
		t.Fatalf("expected disabled status, got %+v", status)
	}

	// 动态开启
	err = coord.UpdateConfig(ctx, Config{
		Enabled:   true,
		Interface: "en0",
		Records:   []string{"hub.example.com"},
	})
	if err != nil {
		t.Fatalf("update config failed: %v", err)
	}

	status = coord.GetStatus(ctx)
	if !status.Enabled || status.Status != StatusSynced || status.CurrentAddress != "240e:390:1234::100" {
		t.Fatalf("expected synced status after update, got %+v", status)
	}

	// 动态关闭
	err = coord.UpdateConfig(ctx, Config{
		Enabled:   false,
		Interface: "en0",
		Records:   []string{"hub.example.com"},
	})
	if err != nil {
		t.Fatalf("update config to disabled failed: %v", err)
	}

	status = coord.GetStatus(ctx)
	if status.Enabled || status.Status != StatusDisabled {
		t.Fatalf("expected disabled status after toggle, got %+v", status)
	}
}

func TestCoordinator_UpdateConfigPersistenceFailureKeepsOldConfigAndDoesNotWriteDNS(t *testing.T) {
	baseStore := NewFileStateStore(t.TempDir())
	store := failingConfigStore{FileStateStore: baseStore}
	pub := newMockDNSPublisher()
	provider := &mockAddressProvider{addrs: []networkaddr.ReportedIPv6Address{{Address: "240e:390:1234::100", Interface: "en0"}}}
	coord, err := NewCoordinator(Config{Enabled: false, Records: []string{"old.example.com"}}, NewCollector("en0", provider), pub, store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}

	err = coord.UpdateConfig(context.Background(), Config{Enabled: true, Records: []string{"new.example.com"}, Version: 1})
	if err == nil {
		t.Fatal("expected persistence failure")
	}
	got := coord.GetConfig()
	if got.Enabled || len(got.Records) != 1 || got.Records[0] != "old.example.com" {
		t.Fatalf("in-memory config changed after failed save: %+v", got)
	}
	if pub.upsertCalls != 0 {
		t.Fatalf("failed config save must not write DNS, got %d calls", pub.upsertCalls)
	}
}

func TestCoordinator_GetStatusAggregatesAllRecords(t *testing.T) {
	store := NewFileStateStore(t.TempDir())
	_ = store.Save(&PersistedState{Records: map[string]*RecordState{
		"a.example.com": {Record: "a.example.com", Status: StatusSynced, ConfirmedAddress: "240e:390::1"},
		"b.example.com": {Record: "b.example.com", Status: StatusFailed, LastError: "provider failed"},
	}})
	coord, err := NewCoordinator(Config{Enabled: true, Interface: "en0", Records: []string{"a.example.com", "b.example.com"}}, NewCollector("en0", &mockAddressProvider{}), newMockDNSPublisher(), store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	status := coord.GetStatus(context.Background())
	if status.Status != StatusFailed || status.LastError != "provider failed" {
		t.Fatalf("expected aggregate failure, got %+v", status)
	}
}

type syncAddressProvider struct {
	mu      sync.Mutex
	counter int
	addr    string
}

func (p *syncAddressProvider) GetAddresses(_ context.Context, _ string) ([]networkaddr.ReportedIPv6Address, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.addr != "" {
		return []networkaddr.ReportedIPv6Address{{Address: p.addr, Interface: "en0"}}, nil
	}
	p.counter++
	return []networkaddr.ReportedIPv6Address{
		{Address: "240e:390:1234::" + string(rune('1'+(p.counter%9))), Interface: "en0"},
	}, nil
}

func (p *syncAddressProvider) setAddress(addr string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.addr = addr
}

func TestCoordinatorStopAndDisableNoDeadlockWithWatcher(t *testing.T) {
	store := NewFileStateStore(t.TempDir())
	pub := newMockDNSPublisher()
	prov := &syncAddressProvider{}
	coord, err := NewCoordinator(Config{
		Enabled:   true,
		Interface: "en0",
		Records:   []string{"hub.example.com"},
		Interval:  5 * time.Millisecond,
		Debounce:  2 * time.Millisecond,
		TTL:       300,
	}, NewCollector("en0", prov), pub, store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	coord.Start(ctx)
	time.Sleep(25 * time.Millisecond)

	done := make(chan error, 1)
	go func() {
		if err := coord.UpdateConfig(ctx, Config{
			Enabled:   false,
			Interface: "en0",
			Records:   []string{"hub.example.com"},
		}); err != nil {
			done <- err
			return
		}
		coord.Stop()
		done <- nil
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("UpdateConfig/Stop failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("deadlock waiting for UpdateConfig(Enabled:false) + Stop")
	}
}

func TestCoordinatorHotEnableStartsBackgroundLoop(t *testing.T) {
	store := NewFileStateStore(t.TempDir())
	pub := newMockDNSPublisher()
	prov := &syncAddressProvider{addr: "240e:390:1234::10"}
	coord, err := NewCoordinator(Config{
		Enabled:   false,
		Interface: "en0",
		Records:   []string{"hub.example.com"},
		Interval:  10 * time.Millisecond,
		Debounce:  5 * time.Millisecond,
		TTL:       300,
	}, NewCollector("en0", prov), pub, store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	coord.Start(ctx)
	defer coord.Stop()

	if err := coord.UpdateConfig(ctx, Config{
		Enabled:   true,
		Interface: "en0",
		Records:   []string{"hub.example.com"},
		Interval:  10 * time.Millisecond,
		Debounce:  5 * time.Millisecond,
		TTL:       300,
	}); err != nil {
		t.Fatal(err)
	}

	// Change address dynamically and verify the newly started background loop/watcher picks it up automatically.
	prov.setAddress("240e:390:1234::20")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st := coord.GetStatus(ctx)
		if st.Status == StatusSynced && st.CurrentAddress == "240e:390:1234::20" {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("hot-enabled background loop did not converge to updated address, status=%+v", coord.GetStatus(ctx))
}

func TestCoordinatorGetStatusDoesNotMaskFirstRecordFailure(t *testing.T) {
	store := NewFileStateStore(t.TempDir())
	if err := store.Save(&PersistedState{Records: map[string]*RecordState{
		"a.example.com": {Record: "a.example.com", Status: StatusFailed, LastError: "dns failed"},
		"b.example.com": {Record: "b.example.com", Status: StatusSynced, ConfirmedAddress: "240e:390::1"},
	}}); err != nil {
		t.Fatal(err)
	}
	coord, err := NewCoordinator(Config{
		Enabled:   true,
		Interface: "en0",
		Records:   []string{"a.example.com", "b.example.com"},
	}, NewCollector("en0", &mockAddressProvider{}), newMockDNSPublisher(), store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	status := coord.GetStatus(context.Background())
	if status.Status != StatusFailed || status.LastError != "dns failed" {
		t.Fatalf("subsequent synced record masked failure: %+v", status)
	}
}
