package domainbinding

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"homeagent/internal/store"
)

const NewBindingPattern = "*.mac." + ManagedSuffix

// IsNewBindingName checks whether a normalized name is in the new binding namespace.
func IsNewBindingName(normalized string) bool {
	label, ok := strings.CutSuffix(normalized, NewBindingPattern[1:])
	return ok && label != "" && !strings.Contains(label, ".")
}

type Service struct {
	control          *store.ControlPlaneService
	now              func() time.Time
	provider         Provider
	restrictNewNames bool
}

type CreateCommand struct {
	SourceType       SourceType
	SourceID         string
	OwnerUserID      string
	FQDN             string
	RecordType       RecordType
	TargetFQDN       string
	ExpectedRevision uint64
	ExistingRecord   bool
	ProviderRecordID string
	TTL              int
	Proxied          bool
	ProxiedSet       bool
}

type PreflightCommand struct {
	SourceType SourceType
	FQDN       string
	RecordType RecordType
	TargetFQDN string
}

type EnableCommand struct {
	BindingID                  string
	ExpectedRevision           uint64
	PublisherDisabledConfirmed bool
}

func NewService(control *store.ControlPlaneService, now func() time.Time) *Service {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Service{control: control, now: now}
}

// RestrictNewBindingNames enables the creation policy before serving requests.
func (service *Service) RestrictNewBindingNames() { service.restrictNewNames = true }

func (service *Service) AttachProvider(provider Provider) { service.provider = provider }

type PreflightResult struct {
	FQDN                    string            `json:"fqdn"`
	RecordType              RecordType        `json:"record_type"`
	TargetFQDN              string            `json:"target_fqdn,omitempty"`
	Available               bool              `json:"available"`
	RequiresTypeReplacement bool              `json:"requires_type_replacement,omitempty"`
	Observation             RecordObservation `json:"observation"`
}

func (service *Service) Preflight(ctx context.Context, fqdn string) (PreflightResult, error) {
	return service.PreflightWithOptions(ctx, PreflightCommand{FQDN: fqdn})
}

func (service *Service) PreflightWithOptions(ctx context.Context, command PreflightCommand) (PreflightResult, error) {
	recordType, err := NormalizeRecordType(string(command.RecordType))
	if err != nil {
		return PreflightResult{}, err
	}
	normalized, err := NormalizeFQDN(command.FQDN, ManagedSuffix)
	if err != nil {
		return PreflightResult{}, err
	}
	targetFQDN := ""
	if recordType == RecordTypeCNAME {
		if normalized == ManagedSuffix {
			return PreflightResult{}, ErrInvalidCNAME
		}
		targetFQDN, err = NormalizeTargetFQDN(command.TargetFQDN)
		if err != nil || targetFQDN == normalized {
			return PreflightResult{}, ErrInvalidCNAME
		}
	}
	bindings, err := service.List(ctx, "", "")
	if err != nil {
		return PreflightResult{}, err
	}
	cnameTargets := map[string]string{}
	for _, binding := range bindings {
		if binding.FQDN == normalized {
			return PreflightResult{FQDN: normalized, RecordType: recordType, TargetFQDN: targetFQDN}, nil
		}
		if binding.EffectiveRecordType() == RecordTypeCNAME && binding.TargetFQDN != "" {
			cnameTargets[binding.FQDN] = binding.TargetFQDN
		}
	}
	if service.restrictNewNames && command.SourceType != SourceDevice && !IsNewBindingName(normalized) {
		return PreflightResult{}, fmt.Errorf("%w: new server bindings require %s", ErrInvalidFQDN, NewBindingPattern)
	}
	if normalized == ManagedSuffix {
		return PreflightResult{}, fmt.Errorf("%w: apex domain %s cannot be bound", ErrInvalidFQDN, ManagedSuffix)
	}
	if recordType == RecordTypeCNAME {
		visited := map[string]bool{normalized: true}
		for current := targetFQDN; current != ""; {
			if visited[current] {
				return PreflightResult{}, ErrInvalidCNAME
			}
			visited[current] = true
			current = cnameTargets[current]
		}
	}
	result := PreflightResult{FQDN: normalized, RecordType: recordType, TargetFQDN: targetFQDN, Available: true}
	if service.provider != nil {
		result.Observation, err = service.provider.Observe(ctx, ObserveRequest{
			FQDN:                normalized,
			RecordType:          recordType,
			AllowAnyManagedType: recordType == RecordTypeCNAME,
		})
		if err != nil {
			return PreflightResult{}, err
		}
		if result.Observation.Exists && result.Observation.RecordType != "" && result.Observation.RecordType != recordType {
			result.RequiresTypeReplacement = true
		}
	}
	return result, nil
}

func (service *Service) Create(ctx context.Context, command CreateCommand) (Binding, error) {
	preflight, err := service.PreflightWithOptions(ctx, PreflightCommand{
		SourceType: command.SourceType,
		FQDN:       command.FQDN,
		RecordType: command.RecordType,
		TargetFQDN: command.TargetFQDN,
	})
	if err != nil {
		return Binding{}, err
	}
	if !preflight.Available {
		return Binding{}, ErrFQDNConflict
	}
	fqdn := preflight.FQDN
	recordType := preflight.RecordType
	targetFQDN := preflight.TargetFQDN
	if command.SourceType == SourceServer && command.SourceID != LocalServerSourceID {
		return Binding{}, errors.New("invalid server source")
	}
	if command.SourceType != SourceServer && command.SourceType != SourceDevice {
		return Binding{}, errors.New("invalid source type")
	}
	state := ConfigEnabled
	if preflight.Observation.Exists || (service.provider == nil && command.ExistingRecord) {
		state = ConfigObserving
	}
	runtimeState := RuntimeWaitingReport
	if recordType == RecordTypeCNAME && state == ConfigEnabled {
		runtimeState = RuntimePending
	}
	recordID, providerRecordType, ttl, proxied, providerIPv6, providerTarget := command.ProviderRecordID, "", command.TTL, command.Proxied, "", ""
	if service.provider != nil {
		recordID = preflight.Observation.RecordID
		if preflight.Observation.RecordType != "" {
			providerRecordType = string(preflight.Observation.RecordType)
		} else if preflight.Observation.Exists {
			providerRecordType = string(RecordTypeAAAA)
		}
		if recordType == RecordTypeCNAME {
			providerTarget = preflight.Observation.EffectiveContent()
			if providerRecordType == string(RecordTypeAAAA) {
				providerIPv6 = preflight.Observation.EffectiveContent()
			}
			if ttl == 0 && preflight.Observation.Exists {
				ttl = preflight.Observation.TTL
			}
			if !command.ProxiedSet && preflight.Observation.Exists {
				proxied = preflight.Observation.Proxied
			}
		} else {
			ttl, proxied, providerIPv6 = preflight.Observation.TTL, preflight.Observation.Proxied, preflight.Observation.EffectiveContent()
		}
	}
	stored := store.DomainBinding{
		BindingID:          newBindingID(service.now()),
		SourceType:         string(command.SourceType),
		SourceID:           command.SourceID,
		OwnerUserID:        strings.TrimSpace(command.OwnerUserID),
		FQDN:               fqdn,
		RecordType:         string(recordType),
		TargetFQDN:         targetFQDN,
		ConfigState:        string(state),
		RuntimeState:       string(runtimeState),
		Revision:           1,
		ProviderRecordID:   recordID,
		ProviderRecordType: providerRecordType,
		TTL:                ttl,
		Proxied:            proxied,
		ProviderIPv6:       providerIPv6,
		ProviderTarget:     providerTarget,
		UpdatedAt:          service.now(),
	}
	result, controlRevision, err := service.control.CreateDomainBinding(ctx, command.ExpectedRevision, stored)
	if errors.Is(err, store.ErrRevisionConflict) {
		return Binding{}, ErrBindingRevisionConflict
	}
	if errors.Is(err, store.ErrConflict) {
		return Binding{}, ErrFQDNConflict
	}
	return fromStore(result, controlRevision), err
}

func (service *Service) List(ctx context.Context, sourceType SourceType, sourceID string) ([]Binding, error) {
	items, revision, err := service.control.ListDomainBindings(ctx)
	if err != nil {
		return nil, err
	}
	result := []Binding{}
	for _, item := range items {
		if (sourceType == "" || item.SourceType == string(sourceType)) && (sourceID == "" || item.SourceID == sourceID) && item.ConfigState != string(ConfigDeleted) {
			result = append(result, fromStore(item, revision))
		}
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].FQDN == result[j].FQDN {
			return result[i].BindingID < result[j].BindingID
		}
		return result[i].FQDN < result[j].FQDN
	})
	return result, nil
}

func (service *Service) ControlPlaneRevision(ctx context.Context) (uint64, error) {
	_, revision, err := service.control.ListDomainBindings(ctx)
	return revision, err
}

func (service *Service) QueueDesiredAddress(ctx context.Context, bindingID string, revision uint64, desiredIPv6 string) (store.ReconcileTask, error) {
	return service.control.QueueReconcileTask(ctx, bindingID, revision, desiredIPv6, service.now())
}

func (service *Service) Recover(ctx context.Context) ([]store.ReconcileTask, error) {
	return service.control.RecoverReconcileTasks(ctx)
}

func (service *Service) RecordObservation(ctx context.Context, binding Binding, observation RecordObservation, runtime RuntimeState, lastError string) (Binding, error) {
	item, err := service.control.UpdateDomainBindingProviderObservation(ctx, binding.BindingID, binding.Revision, observation.RecordID, string(observation.RecordType), observation.EffectiveContent(), observation.TTL, observation.Proxied, string(runtime), lastError, service.now())
	return fromStore(item, binding.ControlPlaneRevision), err
}

func (service *Service) MarkTaskSyncing(ctx context.Context, taskID string) (store.ReconcileTask, error) {
	return service.control.MarkReconcileTaskSyncing(ctx, taskID)
}

func (service *Service) CompleteTask(ctx context.Context, taskID string, observation RecordObservation, reconcileErr error) error {
	category, message, retryable := "", "", false
	if reconcileErr != nil {
		message = reconcileErr.Error()
		var classified ClassifiedError
		if errors.As(reconcileErr, &classified) {
			category, retryable = classified.Category(), classified.CanRetry()
		} else {
			category = "internal"
		}
	}
	return service.control.CompleteReconcileTask(ctx, taskID, observation.RecordID, observation.EffectiveContent(), observation.TTL, observation.Proxied, category, message, retryable, service.now())
}

func (service *Service) Enable(ctx context.Context, command EnableCommand) (Binding, error) {
	if !command.PublisherDisabledConfirmed {
		return Binding{}, ErrPublisherConfirmationRequired
	}
	var current *Binding
	bindings, err := service.List(ctx, "", "")
	if err != nil {
		return Binding{}, err
	}
	for index := range bindings {
		if bindings[index].BindingID == command.BindingID {
			current = &bindings[index]
			break
		}
	}
	if current == nil {
		return Binding{}, ErrBindingNotFound
	}
	if current.Revision != command.ExpectedRevision {
		return Binding{}, ErrBindingRevisionConflict
	}
	if service.provider != nil {
		recordType := current.EffectiveRecordType()
		observation, err := service.provider.Observe(ctx, ObserveRequest{
			FQDN:                current.FQDN,
			RecordType:          recordType,
			ProviderRecordID:    current.ProviderRecordID,
			AllowAnyManagedType: recordType == RecordTypeCNAME,
		})
		if err != nil {
			return Binding{}, err
		}
		if current.ConfigState == ConfigObserving && !observation.Exists {
			return Binding{}, errors.New("provider record disappeared before enable")
		}
		if current.ConfigState == ConfigDisabled {
			adopted, err := service.RecordObservation(ctx, *current, observation, current.RuntimeState, current.LastError)
			if err != nil {
				return Binding{}, err
			}
			current = &adopted
		}
	}
	runtimeState := RuntimeWaitingReport
	if current.EffectiveRecordType() == RecordTypeCNAME {
		runtimeState = RuntimePending
	}
	return service.transitionWithRuntime(ctx, command.BindingID, command.ExpectedRevision, ConfigEnabled, runtimeState)
}

func (service *Service) Disable(ctx context.Context, bindingID string, revision uint64) (Binding, error) {
	return service.transition(ctx, bindingID, revision, ConfigDisabled)
}

func (service *Service) Delete(ctx context.Context, bindingID string, revision uint64) (Binding, error) {
	return service.transition(ctx, bindingID, revision, ConfigDeleted)
}

func (service *Service) transition(ctx context.Context, bindingID string, expected uint64, state BindingState) (Binding, error) {
	return service.transitionWithRuntime(ctx, bindingID, expected, state, RuntimeWaitingReport)
}

func (service *Service) transitionWithRuntime(ctx context.Context, bindingID string, expected uint64, state BindingState, runtime RuntimeState) (Binding, error) {
	item, controlRevision, err := service.control.TransitionDomainBinding(ctx, bindingID, expected, string(state), string(runtime), service.now())
	if errors.Is(err, store.ErrRevisionConflict) {
		return Binding{}, ErrBindingRevisionConflict
	}
	if errors.Is(err, store.ErrNotFound) {
		return Binding{}, ErrBindingNotFound
	}
	return fromStore(item, controlRevision), err
}

func newBindingID(now time.Time) string { return fmt.Sprintf("binding-%d", now.UnixNano()) }

func fromStore(item store.DomainBinding, controlRevision uint64) Binding {
	recordType := RecordTypeAAAA
	if strings.EqualFold(strings.TrimSpace(item.RecordType), string(RecordTypeCNAME)) {
		recordType = RecordTypeCNAME
	}
	var providerRecordType RecordType
	if strings.EqualFold(strings.TrimSpace(item.ProviderRecordType), string(RecordTypeCNAME)) {
		providerRecordType = RecordTypeCNAME
	} else if strings.EqualFold(strings.TrimSpace(item.ProviderRecordType), string(RecordTypeAAAA)) {
		providerRecordType = RecordTypeAAAA
	}
	return Binding{
		BindingID:            item.BindingID,
		SourceType:           SourceType(item.SourceType),
		SourceID:             item.SourceID,
		OwnerUserID:          item.OwnerUserID,
		FQDN:                 item.FQDN,
		RecordType:           recordType,
		TargetFQDN:           item.TargetFQDN,
		ConfigState:          BindingState(item.ConfigState),
		RuntimeState:         RuntimeState(item.RuntimeState),
		Revision:             item.Revision,
		ControlPlaneRevision: controlRevision,
		ProviderRecordID:     item.ProviderRecordID,
		ProviderRecordType:   providerRecordType,
		TTL:                  item.TTL,
		Proxied:              item.Proxied,
		DesiredIPv6:          item.DesiredIPv6,
		ProviderIPv6:         item.ProviderIPv6,
		LastAppliedIPv6:      item.LastAppliedIPv6,
		ProviderTarget:       item.ProviderTarget,
		LastAppliedTarget:    item.LastAppliedTarget,
		LastError:            item.LastError,
		LastSyncedAt:         item.LastSyncedAt,
		UpdatedAt:            item.UpdatedAt,
	}
}
