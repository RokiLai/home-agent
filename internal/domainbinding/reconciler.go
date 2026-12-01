package domainbinding

import "context"

type Reconciler struct{ provider Provider }

func NewReconciler(provider Provider) *Reconciler { return &Reconciler{provider: provider} }

func (reconciler *Reconciler) Reconcile(ctx context.Context, binding Binding) (RecordObservation, error) {
	if reconciler.provider == nil {
		return RecordObservation{}, nil
	}
	recordType := binding.EffectiveRecordType()
	if binding.ConfigState == ConfigObserving {
		return reconciler.provider.Observe(ctx, ObserveRequest{
			FQDN:                binding.FQDN,
			RecordType:          recordType,
			ProviderRecordID:    binding.ProviderRecordID,
			AllowAnyManagedType: recordType == RecordTypeCNAME,
		})
	}
	if binding.ConfigState != ConfigEnabled {
		return RecordObservation{}, nil
	}
	if recordType == RecordTypeCNAME {
		if binding.TargetFQDN == "" {
			return RecordObservation{}, nil
		}
		return reconciler.provider.Apply(ctx, ApplyRequest{
			FQDN:                binding.FQDN,
			RecordType:          RecordTypeCNAME,
			ProviderRecordID:    binding.ProviderRecordID,
			DesiredContent:      binding.TargetFQDN,
			TTL:                 binding.TTL,
			Proxied:             binding.Proxied,
			ReplaceExistingType: true,
		})
	}
	if binding.DesiredIPv6 == "" {
		return RecordObservation{}, nil
	}
	return reconciler.provider.Apply(ctx, ApplyRequest{
		FQDN:             binding.FQDN,
		RecordType:       RecordTypeAAAA,
		ProviderRecordID: binding.ProviderRecordID,
		DesiredIPv6:      binding.DesiredIPv6,
		DesiredContent:   binding.DesiredIPv6,
		TTL:              binding.TTL,
		Proxied:          binding.Proxied,
	})
}
