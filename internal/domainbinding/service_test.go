package domainbinding

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"homeagent/internal/device"
	"homeagent/internal/store"
	"homeagent/internal/store/filestore"
)

func newTestService(t *testing.T) (*Service, *store.ControlPlaneService) {
	t.Helper()
	repository, err := filestore.OpenControlPlane(filepath.Join(t.TempDir(), "control-plane.json"))
	if err != nil {
		t.Fatal(err)
	}
	control := store.NewControlPlaneService(repository)
	return NewService(control, nil), control
}

func TestCreateObservingBindingIsAtomicAndUnique(t *testing.T) {
	service, control := newTestService(t)
	if err := control.ReplaceRegistryState(context.Background(), []device.Device{{ID: "device-1", OwnerUserID: "owner-1"}}, nil); err != nil {
		t.Fatal(err)
	}
	binding, err := service.Create(context.Background(), CreateCommand{SourceType: SourceDevice, SourceID: "device-1", OwnerUserID: "user-1", FQDN: "MBP.Rokilai.Online.", ExpectedRevision: 1, ExistingRecord: true})
	if err != nil {
		t.Fatal(err)
	}
	if binding.OwnerUserID != "user-1" {
		t.Fatalf("owner_user_id=%q", binding.OwnerUserID)
	}
	if binding.ConfigState != ConfigObserving || binding.RuntimeState != RuntimeWaitingReport || binding.FQDN != "mbp.rokilai.online" {
		t.Fatalf("binding = %+v", binding)
	}
	_, err = service.Create(context.Background(), CreateCommand{SourceType: SourceServer, SourceID: LocalServerSourceID, FQDN: "mbp.rokilai.online", ExpectedRevision: binding.ControlPlaneRevision})
	if !errors.Is(err, ErrFQDNConflict) {
		t.Fatalf("duplicate err = %v", err)
	}
}

func TestEnableRequiresExplicitPublisherExclusionAndCurrentRevision(t *testing.T) {
	service, _ := newTestService(t)
	binding, err := service.Create(context.Background(), CreateCommand{SourceType: SourceServer, SourceID: LocalServerSourceID, FQDN: "srv.rokilai.online", ExpectedRevision: 0, ExistingRecord: true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.Enable(context.Background(), EnableCommand{BindingID: binding.BindingID, ExpectedRevision: binding.Revision, PublisherDisabledConfirmed: false})
	if !errors.Is(err, ErrPublisherConfirmationRequired) {
		t.Fatalf("missing confirmation err = %v", err)
	}
	enabled, err := service.Enable(context.Background(), EnableCommand{BindingID: binding.BindingID, ExpectedRevision: binding.Revision, PublisherDisabledConfirmed: true})
	if err != nil {
		t.Fatal(err)
	}
	if enabled.ConfigState != ConfigEnabled || enabled.RuntimeState != RuntimeWaitingReport {
		t.Fatalf("enabled = %+v", enabled)
	}
	_, err = service.Disable(context.Background(), enabled.BindingID, binding.Revision)
	if !errors.Is(err, ErrBindingRevisionConflict) {
		t.Fatalf("stale revision err = %v", err)
	}
}

func TestCreateIgnoresStaleRevisionAndRejectsDuplicateFQDN(t *testing.T) {
	service, _ := newTestService(t)
	if _, err := service.Create(context.Background(), CreateCommand{SourceType: SourceServer, SourceID: LocalServerSourceID, FQDN: "first.rokilai.online", ExpectedRevision: 0, ExistingRecord: true}); err != nil {
		t.Fatal(err)
	}
	// A different FQDN with stale ExpectedRevision 0 succeeds because creation does not depend on stale global control revision
	if _, err := service.Create(context.Background(), CreateCommand{SourceType: SourceServer, SourceID: LocalServerSourceID, FQDN: "second.rokilai.online", ExpectedRevision: 0, ExistingRecord: true}); err != nil {
		t.Fatalf("second create error=%v, want success", err)
	}
	// An identical FQDN with any revision returns ErrFQDNConflict
	_, err := service.Create(context.Background(), CreateCommand{SourceType: SourceServer, SourceID: LocalServerSourceID, FQDN: "first.rokilai.online", ExpectedRevision: 999, ExistingRecord: true})
	if !errors.Is(err, ErrFQDNConflict) {
		t.Fatalf("duplicate create error=%v, want ErrFQDNConflict", err)
	}
}

func TestConcurrentCreateSameFQDNOpsAtomically(t *testing.T) {
	service, _ := newTestService(t)
	const concurrent = 10
	var wg sync.WaitGroup
	successCount := 0
	conflictCount := 0
	var mu sync.Mutex

	for i := 0; i < concurrent; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := service.Create(context.Background(), CreateCommand{
				SourceType:       SourceServer,
				SourceID:         LocalServerSourceID,
				FQDN:             "concurrent.rokilai.online",
				ExpectedRevision: 0,
				ExistingRecord:   true,
			})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				successCount++
			} else if errors.Is(err, ErrFQDNConflict) {
				conflictCount++
			}
		}()
	}
	wg.Wait()

	if successCount != 1 {
		t.Fatalf("expected exactly 1 success, got %d", successCount)
	}
	if conflictCount != concurrent-1 {
		t.Fatalf("expected %d conflicts, got %d", concurrent-1, conflictCount)
	}
	list, err := service.List(context.Background(), SourceServer, LocalServerSourceID)
	if err != nil {
		t.Fatal(err)
	}
	matching := 0
	for _, b := range list {
		if b.FQDN == "concurrent.rokilai.online" {
			matching++
		}
	}
	if matching != 1 {
		t.Fatalf("expected exactly 1 binding persisted in storage, got %d", matching)
	}
}

func TestRecoveryQueueDropsStaleRevisionAndRestoresCurrentPendingTask(t *testing.T) {
	service, _ := newTestService(t)
	binding, err := service.Create(context.Background(), CreateCommand{SourceType: SourceServer, SourceID: LocalServerSourceID, FQDN: "queue.rokilai.online", ExpectedRevision: 0})
	if err != nil {
		t.Fatal(err)
	}
	task, err := service.QueueDesiredAddress(context.Background(), binding.BindingID, binding.Revision, "2001:db8::10")
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != "pending" {
		t.Fatalf("task=%+v", task)
	}
	recovered, err := service.Recover(context.Background())
	if err != nil || len(recovered) != 1 || recovered[0].DesiredIPv6 != "2001:db8::10" {
		t.Fatalf("recovered=%+v err=%v", recovered, err)
	}
	if _, err := service.Disable(context.Background(), binding.BindingID, binding.Revision); err != nil {
		t.Fatal(err)
	}
	recovered, err = service.Recover(context.Background())
	if err != nil || len(recovered) != 0 {
		t.Fatalf("stale recovered=%+v err=%v", recovered, err)
	}
}

type existingRecordProvider struct{}

func (existingRecordProvider) Observe(context.Context, ObserveRequest) (RecordObservation, error) {
	return RecordObservation{Exists: true, RecordID: "record-1", IPv6: "2001:db8::1", TTL: 300, Proxied: true}, nil
}
func (existingRecordProvider) Apply(context.Context, ApplyRequest) (RecordObservation, error) {
	panic("unexpected write")
}

type mutableRecordProvider struct {
	exists bool
}

func (provider *mutableRecordProvider) Observe(context.Context, ObserveRequest) (RecordObservation, error) {
	if !provider.exists {
		return RecordObservation{}, nil
	}
	return RecordObservation{Exists: provider.exists, RecordID: "record-1", IPv6: "2001:db8::1", TTL: 300}, nil
}

func (*mutableRecordProvider) Apply(context.Context, ApplyRequest) (RecordObservation, error) {
	panic("unexpected write")
}

func TestEnableDisabledBindingAllowsMissingProviderRecord(t *testing.T) {
	service, _ := newTestService(t)
	provider := &mutableRecordProvider{exists: false}
	service.AttachProvider(provider)
	binding, err := service.Create(context.Background(), CreateCommand{SourceType: SourceServer, SourceID: LocalServerSourceID, FQDN: "new.rokilai.online", ExpectedRevision: 0})
	if err != nil {
		t.Fatal(err)
	}
	disabled, err := service.Disable(context.Background(), binding.BindingID, binding.Revision)
	if err != nil {
		t.Fatal(err)
	}
	enabled, err := service.Enable(context.Background(), EnableCommand{BindingID: binding.BindingID, ExpectedRevision: disabled.Revision, PublisherDisabledConfirmed: true})
	if err != nil {
		t.Fatalf("disabled binding without provider record must be re-enabled for later creation: %v", err)
	}
	if enabled.ConfigState != ConfigEnabled || enabled.RuntimeState != RuntimeWaitingReport {
		t.Fatalf("enabled=%+v", enabled)
	}
}

func TestEnableObservingBindingStillRequiresProviderRecord(t *testing.T) {
	service, _ := newTestService(t)
	provider := &mutableRecordProvider{exists: true}
	service.AttachProvider(provider)
	binding, err := service.Create(context.Background(), CreateCommand{SourceType: SourceServer, SourceID: LocalServerSourceID, FQDN: "existing.rokilai.online", ExpectedRevision: 0})
	if err != nil {
		t.Fatal(err)
	}
	provider.exists = false
	if _, err := service.Enable(context.Background(), EnableCommand{BindingID: binding.BindingID, ExpectedRevision: binding.Revision, PublisherDisabledConfirmed: true}); err == nil {
		t.Fatal("observing binding must reject takeover when the observed provider record disappeared")
	}
}

func TestEnableDisabledBindingAdoptsExistingProviderRecord(t *testing.T) {
	service, _ := newTestService(t)
	provider := &mutableRecordProvider{exists: false}
	service.AttachProvider(provider)
	binding, err := service.Create(context.Background(), CreateCommand{SourceType: SourceServer, SourceID: LocalServerSourceID, FQDN: "adopt.rokilai.online", ExpectedRevision: 0})
	if err != nil {
		t.Fatal(err)
	}
	disabled, err := service.Disable(context.Background(), binding.BindingID, binding.Revision)
	if err != nil {
		t.Fatal(err)
	}
	provider.exists = true
	enabled, err := service.Enable(context.Background(), EnableCommand{BindingID: binding.BindingID, ExpectedRevision: disabled.Revision, PublisherDisabledConfirmed: true})
	if err != nil {
		t.Fatal(err)
	}
	if enabled.ProviderRecordID != "record-1" || enabled.ProviderIPv6 != "2001:db8::1" || enabled.LastAppliedIPv6 != "" {
		t.Fatalf("enabled binding must adopt provider identity without claiming sync: %+v", enabled)
	}
}

func TestCreateRechecksProviderAndPersistsObservedRecordIdentity(t *testing.T) {
	service, _ := newTestService(t)
	service.AttachProvider(existingRecordProvider{})
	binding, err := service.Create(context.Background(), CreateCommand{SourceType: SourceServer, SourceID: LocalServerSourceID, FQDN: "existing.rokilai.online", ExpectedRevision: 0})
	if err != nil {
		t.Fatal(err)
	}
	if binding.ConfigState != ConfigObserving || binding.ProviderRecordID != "record-1" || binding.TTL != 300 || !binding.Proxied || binding.ProviderIPv6 != "2001:db8::1" {
		t.Fatalf("binding=%+v", binding)
	}
}

func TestEnableDisabledBindingClearsDeletedProviderRecordID(t *testing.T) {
	service, _ := newTestService(t)
	provider := &mutableRecordProvider{exists: true}
	service.AttachProvider(provider)

	binding, err := service.Create(context.Background(), CreateCommand{
		SourceType:       SourceServer,
		SourceID:         LocalServerSourceID,
		FQDN:             "deleted-while-disabled.rokilai.online",
		ExpectedRevision: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	if binding.ProviderRecordID != "record-1" || binding.TTL != 300 {
		t.Fatalf("unexpected initial observing binding: %+v", binding)
	}

	disabled, err := service.Disable(context.Background(), binding.BindingID, binding.Revision)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate external deletion in DNS provider before re-enabling.
	provider.exists = false
	enabled, err := service.Enable(context.Background(), EnableCommand{
		BindingID:                  disabled.BindingID,
		ExpectedRevision:           disabled.Revision,
		PublisherDisabledConfirmed: true,
	})
	if err != nil {
		t.Fatalf("Enable after external delete failed: %v", err)
	}
	if enabled.ConfigState != ConfigEnabled || enabled.ProviderRecordID != "" || enabled.ProviderIPv6 != "" {
		t.Fatalf("stale provider ID must be cleared when record missing on re-enable: %+v", enabled)
	}
	if enabled.TTL != 300 {
		t.Fatalf("configured TTL must be preserved on re-enable after delete, got TTL=%d", enabled.TTL)
	}
}

func TestNewBindingNameRestrictionPreservesExistingBindings(t *testing.T) {
	ctx := context.Background()
	service, _ := newTestService(t)
	command := CreateCommand{SourceType: SourceServer, SourceID: LocalServerSourceID, FQDN: "legacy.rokilai.online"}
	legacy, err := service.Create(ctx, command)
	if err != nil {
		t.Fatal(err)
	}
	service.RestrictNewBindingNames()

	for _, name := range []string{
		"rokilai.online", "mac.rokilai.online", "app.rokilai.online",
		"two.labels.mac.rokilai.online", "app.fake-mac.rokilai.online",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := service.Preflight(ctx, name); !errors.Is(err, ErrInvalidFQDN) {
				t.Fatalf("preflight error = %v", err)
			}
			rejected := command
			rejected.FQDN = name
			if _, err := service.Create(ctx, rejected); !errors.Is(err, ErrInvalidFQDN) {
				t.Fatalf("create error = %v", err)
			}
		})
	}
	result, err := service.Preflight(ctx, " App.Mac.Rokilai.Online. ")
	if err != nil || !result.Available || result.FQDN != "app.mac.rokilai.online" {
		t.Fatalf("preflight = %+v, %v", result, err)
	}
	items, err := service.List(ctx, SourceServer, LocalServerSourceID)
	if err != nil || len(items) != 1 || items[0] != legacy {
		t.Fatalf("bindings = %+v, %v", items, err)
	}
	if _, err := service.Delete(ctx, legacy.BindingID, legacy.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Create(ctx, command); !errors.Is(err, ErrInvalidFQDN) {
		t.Fatalf("recreate error = %v", err)
	}
	command.FQDN = result.FQDN
	command.RecordType = RecordTypeCNAME
	command.TargetFQDN = "rokilai.online"
	created, err := service.Create(ctx, command)
	if err != nil || created.TargetFQDN != command.TargetFQDN {
		t.Fatalf("create = %+v, %v", created, err)
	}
}

func TestDeviceBindingsAllowArbitraryManagedSubdomainWhileBlockingApex(t *testing.T) {
	ctx := context.Background()
	service, _ := newTestService(t)
	service.RestrictNewBindingNames()

	// Device binding allows arbitrary subdomain under rokilai.online
	pf, err := service.PreflightWithOptions(ctx, PreflightCommand{
		SourceType: SourceDevice,
		FQDN:       "vps-hk.rokilai.online",
	})
	if err != nil || !pf.Available || pf.FQDN != "vps-hk.rokilai.online" {
		t.Fatalf("device preflight = %+v, %v", pf, err)
	}
	created, err := service.Create(ctx, CreateCommand{
		SourceType: SourceDevice,
		SourceID:   "dev-vps-hk",
		FQDN:       "vps-hk.rokilai.online",
	})
	if err != nil || created.FQDN != "vps-hk.rokilai.online" {
		t.Fatalf("device create = %+v, %v", created, err)
	}

	// Apex domain must still be rejected for devices
	if _, err := service.PreflightWithOptions(ctx, PreflightCommand{
		SourceType: SourceDevice,
		FQDN:       ManagedSuffix,
	}); !errors.Is(err, ErrInvalidFQDN) {
		t.Fatalf("apex domain preflight err = %v, want ErrInvalidFQDN", err)
	}
}
