package domainbinding

import "context"

type ObserveRequest struct {
	FQDN                string
	RecordType          RecordType
	ProviderRecordID    string
	AllowAnyManagedType bool
}

type ApplyRequest struct {
	FQDN                string
	RecordType          RecordType
	ProviderRecordID    string
	DesiredIPv6         string
	DesiredContent      string
	TTL                 int
	Proxied             bool
	ReplaceExistingType bool
}

func (request ApplyRequest) EffectiveRecordType() RecordType {
	if request.RecordType == RecordTypeCNAME {
		return RecordTypeCNAME
	}
	return RecordTypeAAAA
}

func (request ApplyRequest) EffectiveContent() string {
	if request.DesiredContent != "" {
		return request.DesiredContent
	}
	return request.DesiredIPv6
}

type RecordObservation struct {
	Exists        bool       `json:"exists"`
	RecordDeleted bool       `json:"record_deleted,omitempty"`
	RecordID      string     `json:"record_id,omitempty"`
	RecordType    RecordType `json:"record_type,omitempty"`
	IPv6          string     `json:"ipv6,omitempty"`
	Content       string     `json:"content,omitempty"`
	TTL           int        `json:"ttl,omitempty"`
	Proxied       bool       `json:"proxied"`
	Comment       string     `json:"comment,omitempty"`
}

func (observation RecordObservation) EffectiveContent() string {
	if observation.Content != "" {
		return observation.Content
	}
	return observation.IPv6
}

type Provider interface {
	Observe(context.Context, ObserveRequest) (RecordObservation, error)
	Apply(context.Context, ApplyRequest) (RecordObservation, error)
}

type ClassifiedError interface {
	error
	Category() string
	CanRetry() bool
}
