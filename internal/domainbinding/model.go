package domainbinding

import (
	"errors"
	"strings"
	"time"

	"golang.org/x/net/idna"
)

const (
	ManagedSuffix       = "rokilai.online"
	LocalServerSourceID = "local-server"
)

type SourceType string
type RecordType string
type BindingState string
type RuntimeState string

const (
	SourceServer SourceType = "server"
	SourceDevice SourceType = "device"

	RecordTypeAAAA  RecordType = "AAAA"
	RecordTypeCNAME RecordType = "CNAME"

	ConfigObserving BindingState = "observing"
	ConfigEnabled   BindingState = "enabled"
	ConfigDisabled  BindingState = "disabled"
	ConfigDeleted   BindingState = "deleted"

	RuntimeWaitingReport RuntimeState = "waiting_report"
	RuntimePending       RuntimeState = "pending"
	RuntimeSyncing       RuntimeState = "syncing"
	RuntimeSynced        RuntimeState = "synced"
	RuntimeFailed        RuntimeState = "failed"
	RuntimeStale         RuntimeState = "stale"
)

var (
	ErrInvalidFQDN                   = errors.New("invalid managed fqdn")
	ErrInvalidRecordType             = errors.New("invalid dns record type")
	ErrInvalidCNAME                  = errors.New("invalid cname target")
	ErrFQDNConflict                  = errors.New("fqdn already bound")
	ErrBindingNotFound               = errors.New("domain binding not found")
	ErrBindingRevisionConflict       = errors.New("domain binding revision conflict")
	ErrPublisherConfirmationRequired = errors.New("existing publisher exclusion confirmation required")
)

type Binding struct {
	BindingID            string       `json:"binding_id"`
	SourceType           SourceType   `json:"source_type"`
	SourceID             string       `json:"source_id"`
	OwnerUserID          string       `json:"owner_user_id,omitempty"`
	FQDN                 string       `json:"fqdn"`
	RecordType           RecordType   `json:"record_type"`
	TargetFQDN           string       `json:"target_fqdn,omitempty"`
	ConfigState          BindingState `json:"config_state"`
	RuntimeState         RuntimeState `json:"runtime_state"`
	Revision             uint64       `json:"revision"`
	ControlPlaneRevision uint64       `json:"control_plane_revision"`
	ProviderRecordID     string       `json:"provider_record_id,omitempty"`
	ProviderRecordType   RecordType   `json:"provider_record_type,omitempty"`
	TTL                  int          `json:"ttl,omitempty"`
	Proxied              bool         `json:"proxied"`
	DesiredIPv6          string       `json:"desired_ipv6,omitempty"`
	ProviderIPv6         string       `json:"provider_ipv6,omitempty"`
	LastAppliedIPv6      string       `json:"last_applied_ipv6,omitempty"`
	ProviderTarget       string       `json:"provider_target,omitempty"`
	LastAppliedTarget    string       `json:"last_applied_target,omitempty"`
	LastError            string       `json:"last_error,omitempty"`
	LastSyncedAt         *time.Time   `json:"last_synced_at,omitempty"`
	UpdatedAt            time.Time    `json:"updated_at"`
}

func (binding Binding) EffectiveRecordType() RecordType {
	if strings.EqualFold(string(binding.RecordType), string(RecordTypeCNAME)) {
		return RecordTypeCNAME
	}
	return RecordTypeAAAA
}

func NormalizeRecordType(value string) (RecordType, error) {
	trimmed := strings.ToUpper(strings.TrimSpace(value))
	switch trimmed {
	case "", string(RecordTypeAAAA):
		return RecordTypeAAAA, nil
	case string(RecordTypeCNAME):
		return RecordTypeCNAME, nil
	default:
		return "", ErrInvalidRecordType
	}
}

func NormalizeTargetFQDN(value string) (string, error) {
	value = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(value)), ".")
	ascii, err := idna.Lookup.ToASCII(value)
	if err != nil || ascii == "" || len(ascii) > 253 || !strings.Contains(ascii, ".") {
		return "", ErrInvalidCNAME
	}
	for _, label := range strings.Split(ascii, ".") {
		if label == "" || len(label) > 63 {
			return "", ErrInvalidCNAME
		}
	}
	return ascii, nil
}

func NormalizeFQDN(value, suffix string) (string, error) {
	value = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(value)), ".")
	ascii, err := idna.Lookup.ToASCII(value)
	if err != nil || ascii == "" || len(ascii) > 253 {
		return "", ErrInvalidFQDN
	}
	for _, label := range strings.Split(ascii, ".") {
		if label == "" || len(label) > 63 {
			return "", ErrInvalidFQDN
		}
	}
	suffix = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(suffix), "."))
	if ascii != suffix && !strings.HasSuffix(ascii, "."+suffix) {
		return "", ErrInvalidFQDN
	}
	return ascii, nil
}
