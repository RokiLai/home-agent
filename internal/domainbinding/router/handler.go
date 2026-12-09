package router

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"homeagent/internal/domainbinding"
)

func NewHandler(token string, names []string, provider domainbinding.Provider) (http.Handler, error) {
	if !validToken(token) || provider == nil || len(names) == 0 {
		return nil, errors.New("router DNS handler requires a token, DNS provider and record allowlist")
	}
	allowed := make(map[string]bool, len(names))
	allowNewNames := false
	allowAllSubdomains := false
	allSubdomainsPattern := "*." + domainbinding.ManagedSuffix
	for _, name := range names {
		trimmed := strings.TrimSuffix(strings.TrimSpace(name), ".")
		if strings.EqualFold(trimmed, domainbinding.NewBindingPattern) {
			allowNewNames = true
			continue
		}
		if strings.EqualFold(trimmed, allSubdomainsPattern) {
			allowAllSubdomains = true
			continue
		}
		normalized, err := domainbinding.NormalizeFQDN(name, domainbinding.ManagedSuffix)
		if err != nil || normalized == domainbinding.ManagedSuffix {
			return nil, errors.New("router DNS allowlist must contain subdomains only")
		}
		allowed[normalized] = true
	}

	// A queued or retried request uses the same provider logic as a direct publish.
	// Serialize mutations so concurrent requests cannot race provider record creation.
	writing := make(chan struct{}, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/observe", func(w http.ResponseWriter, r *http.Request) {
		var req domainbinding.ObserveRequest
		if !decodeRequest(w, r, &req) || !allowRecord(w, req.FQDN, allowed, allowNewNames, allowAllSubdomains) {
			return
		}
		record, err := provider.Observe(r.Context(), req)
		writeResponse(w, record, err)
	})
	mux.HandleFunc("POST /v1/apply", func(w http.ResponseWriter, r *http.Request) {
		var req domainbinding.ApplyRequest
		if !decodeRequest(w, r, &req) || !allowRecord(w, req.FQDN, allowed, allowNewNames, allowAllSubdomains) {
			return
		}
		select {
		case writing <- struct{}{}:
			defer func() { <-writing }()
		default:
			http.Error(w, "DNS writer busy", http.StatusTooManyRequests)
			return
		}
		record, err := provider.Apply(r.Context(), req)
		writeResponse(w, record, err)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	}), nil
}

func decodeRequest(w http.ResponseWriter, r *http.Request, payload any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxMessageSize))
	decoder.DisallowUnknownFields()
	if decoder.Decode(payload) != nil || decoder.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid DNS request", http.StatusBadRequest)
		return false
	}
	return true
}

func allowRecord(w http.ResponseWriter, name string, allowed map[string]bool, allowNewNames, allowAllSubdomains bool) bool {
	normalized, err := domainbinding.NormalizeFQDN(name, domainbinding.ManagedSuffix)
	if err != nil || normalized == domainbinding.ManagedSuffix || !(allowed[normalized] || allowAllSubdomains || (allowNewNames && domainbinding.IsNewBindingName(normalized))) {
		http.Error(w, "record not allowed", http.StatusForbidden)
		return false
	}
	return true
}

func writeResponse(w http.ResponseWriter, record domainbinding.RecordObservation, err error) {
	result := response{Record: &record}
	if err != nil {
		result.Error = &providerError{Kind: "upstream", Retryable: true}
		var classified domainbinding.ClassifiedError
		if errors.As(err, &classified) {
			result.Error.Kind = strings.TrimSpace(classified.Category())
			result.Error.Retryable = classified.CanRetry()
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
