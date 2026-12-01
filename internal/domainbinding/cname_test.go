package domainbinding

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"homeagent/internal/store"
	"homeagent/internal/store/filestore"
)

type stubCNAMEProvider struct {
	observations map[string]RecordObservation
	applied      []ApplyRequest
	applyResult  func(ApplyRequest) (RecordObservation, error)
}

func (provider *stubCNAMEProvider) Observe(_ context.Context, req ObserveRequest) (RecordObservation, error) {
	if obs, ok := provider.observations[req.FQDN]; ok {
		return obs, nil
	}
	return RecordObservation{}, nil
}

func (provider *stubCNAMEProvider) Apply(_ context.Context, req ApplyRequest) (RecordObservation, error) {
	provider.applied = append(provider.applied, req)
	if provider.applyResult != nil {
		return provider.applyResult(req)
	}
	return RecordObservation{
		Exists:     true,
		RecordID:   "cf-cname-1",
		RecordType: req.EffectiveRecordType(),
		Content:    req.EffectiveContent(),
		TTL:        req.TTL,
		Proxied:    req.Proxied,
	}, nil
}

type failingIPv6Resolver struct {
	called int
}

func (resolver *failingIPv6Resolver) DesiredIPv6(context.Context, Binding) (string, error) {
	resolver.called++
	return "", ErrNoDesiredAddress
}

func TestCNAMEValidationRulesAndCycleDetection(t *testing.T) {
	repo, err := filestore.OpenControlPlane(filepath.Join(t.TempDir(), "cp.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	tick := 0
	service := NewService(store.NewControlPlaneService(repo), func() time.Time {
		tick++
		return now.Add(time.Duration(tick) * time.Second)
	})

	// Reject zone apex CNAME
	if _, err := service.PreflightWithOptions(context.Background(), PreflightCommand{
		FQDN:       ManagedSuffix,
		RecordType: RecordTypeCNAME,
		TargetFQDN: "target.rokilai.online",
	}); !errors.Is(err, ErrInvalidCNAME) {
		t.Fatalf("apex CNAME err = %v, want ErrInvalidCNAME", err)
	}

	// Reject self-referencing CNAME
	if _, err := service.PreflightWithOptions(context.Background(), PreflightCommand{
		FQDN:       "vibeone.rokilai.online",
		RecordType: RecordTypeCNAME,
		TargetFQDN: "vibeone.rokilai.online.",
	}); !errors.Is(err, ErrInvalidCNAME) {
		t.Fatalf("self CNAME err = %v, want ErrInvalidCNAME", err)
	}

	// Reject invalid record type
	if _, err := service.PreflightWithOptions(context.Background(), PreflightCommand{
		FQDN:       "vibeone.rokilai.online",
		RecordType: RecordType("TXT"),
	}); !errors.Is(err, ErrInvalidRecordType) {
		t.Fatalf("invalid record type err = %v, want ErrInvalidRecordType", err)
	}

	// Create valid CNAME chain a -> b, then reject b -> a cycle
	if _, err := service.Create(context.Background(), CreateCommand{
		SourceType: SourceServer,
		SourceID:   LocalServerSourceID,
		FQDN:       "a.rokilai.online",
		RecordType: RecordTypeCNAME,
		TargetFQDN: "b.rokilai.online",
	}); err != nil {
		t.Fatalf("create a->b failed: %v", err)
	}
	if _, err := service.Create(context.Background(), CreateCommand{
		SourceType: SourceServer,
		SourceID:   LocalServerSourceID,
		FQDN:       "b.rokilai.online",
		RecordType: RecordTypeCNAME,
		TargetFQDN: "a.rokilai.online",
	}); !errors.Is(err, ErrInvalidCNAME) {
		t.Fatalf("cycle CNAME err = %v, want ErrInvalidCNAME", err)
	}
}

func TestCNAMEPreflightReplacementAndImmediateReconcile(t *testing.T) {
	repo, err := filestore.OpenControlPlane(filepath.Join(t.TempDir(), "cp.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	tick := 0
	service := NewService(store.NewControlPlaneService(repo), func() time.Time {
		tick++
		return now.Add(time.Duration(tick) * time.Second)
	})
	provider := &stubCNAMEProvider{
		observations: map[string]RecordObservation{
			"vibeone.rokilai.online": {
				Exists:     true,
				RecordID:   "old-aaaa-id",
				RecordType: RecordTypeAAAA,
				IPv6:       "2409:8a55:1::1",
				Content:    "2409:8a55:1::1",
				TTL:        120,
				Proxied:    false,
			},
		},
	}
	service.AttachProvider(provider)

	// Preflight should report RequiresTypeReplacement when Cloudflare has an AAAA record
	preflight, err := service.PreflightWithOptions(context.Background(), PreflightCommand{
		FQDN:       "vibeone.rokilai.online",
		RecordType: RecordTypeCNAME,
		TargetFQDN: "rokilai.online",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !preflight.Available || !preflight.RequiresTypeReplacement || preflight.Observation.RecordType != RecordTypeAAAA {
		t.Fatalf("unexpected preflight: %+v", preflight)
	}

	// Create enters observing because an existing record was detected, preserving requested Proxied
	created, err := service.Create(context.Background(), CreateCommand{
		SourceType: SourceServer,
		SourceID:   LocalServerSourceID,
		FQDN:       "vibeone.rokilai.online",
		RecordType: RecordTypeCNAME,
		TargetFQDN: "rokilai.online",
		Proxied:    true,
		ProxiedSet: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.ConfigState != ConfigObserving || created.RecordType != RecordTypeCNAME || !created.Proxied || created.TargetFQDN != "rokilai.online" {
		t.Fatalf("unexpected created binding: %+v", created)
	}

	// Enable transitions to enabled/pending
	enabled, err := service.Enable(context.Background(), EnableCommand{
		BindingID:                  created.BindingID,
		ExpectedRevision:           created.Revision,
		PublisherDisabledConfirmed: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if enabled.ConfigState != ConfigEnabled || enabled.RuntimeState != RuntimePending {
		t.Fatalf("unexpected enabled binding: %+v", enabled)
	}

	// Coordinator reconciles CNAME without calling IPv6 resolver
	resolver := &failingIPv6Resolver{}
	coordinator := NewCoordinator(service, provider, resolver)
	if err := coordinator.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if resolver.called != 0 {
		t.Fatalf("expected IPv6 resolver not to be called for CNAME, called=%d", resolver.called)
	}
	if len(provider.applied) != 1 {
		t.Fatalf("expected 1 apply call, got %d", len(provider.applied))
	}
	req := provider.applied[0]
	if req.RecordType != RecordTypeCNAME || req.DesiredContent != "rokilai.online" || !req.Proxied || !req.ReplaceExistingType {
		t.Fatalf("unexpected apply request: %+v", req)
	}

	bindings, err := service.List(context.Background(), SourceServer, LocalServerSourceID)
	if err != nil {
		t.Fatal(err)
	}
	if len(bindings) != 1 || bindings[0].RuntimeState != RuntimeSynced || bindings[0].LastAppliedTarget != "rokilai.online" || bindings[0].ProviderRecordType != RecordTypeCNAME {
		t.Fatalf("unexpected synced binding: %+v", bindings)
	}
}

func TestLegacyAAAASnapshotBackwardCompatibility(t *testing.T) {
	repo, err := filestore.OpenControlPlane(filepath.Join(t.TempDir(), "cp.json"))
	if err != nil {
		t.Fatal(err)
	}
	snapshot := store.NewControlPlaneSnapshot()
	snapshot.Bindings["legacy-1"] = &store.DomainBinding{
		BindingID:    "legacy-1",
		SourceType:   "server",
		SourceID:     LocalServerSourceID,
		FQDN:         "rokilai.online",
		ConfigState:  "enabled",
		RuntimeState: "synced",
		Revision:     3,
		ProviderIPv6: "2409:8a55:1::1",
		UpdatedAt:    time.Now().UTC(),
	}
	if _, err := repo.Commit(context.Background(), 0, snapshot); err != nil {
		t.Fatal(err)
	}
	service := NewService(store.NewControlPlaneService(repo), nil)
	bindings, err := service.List(context.Background(), SourceServer, LocalServerSourceID)
	if err != nil {
		t.Fatal(err)
	}
	if len(bindings) != 1 || bindings[0].RecordType != RecordTypeAAAA || bindings[0].ProviderIPv6 != "2409:8a55:1::1" {
		t.Fatalf("legacy binding did not default to AAAA: %+v", bindings)
	}
}
