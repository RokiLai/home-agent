package cloudflare

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"homeagent/internal/domainbinding"
)

type ErrorKind string

const (
	ErrorAuthentication  ErrorKind = "authentication"
	ErrorPermission      ErrorKind = "permission"
	ErrorZone            ErrorKind = "zone"
	ErrorRecordConflict  ErrorKind = "record_conflict"
	ErrorRecordIdentity  ErrorKind = "record_identity"
	ErrorRateLimited     ErrorKind = "rate_limited"
	ErrorUpstream        ErrorKind = "upstream"
	ErrorTimeout         ErrorKind = "timeout"
	ErrorMalformed       ErrorKind = "malformed_response"
	ErrorDNSNotConverged ErrorKind = "dns_not_converged"
)

type Error struct {
	Kind      ErrorKind
	Retryable bool
	Status    int
	Code      int
	Message   string
}

func (err *Error) Error() string    { return fmt.Sprintf("cloudflare %s: %s", err.Kind, err.Message) }
func (err *Error) Category() string { return string(err.Kind) }
func (err *Error) CanRetry() bool   { return err.Retryable }

type DNSVerifier interface {
	LookupAAAA(context.Context, string) ([]string, error)
}

type CNAMEVerifier interface {
	LookupCNAME(context.Context, string) ([]string, error)
}

type Config struct {
	APIToken          string
	ZoneID            string
	ManagedSuffix     string
	BaseURL           string
	HTTPClient        *http.Client
	DNSVerifier       DNSVerifier
	DoHEndpoints      []string
	VerificationDelay time.Duration
}

type Client struct {
	token             string
	zoneID            string
	managedSuffix     string
	baseURL           string
	httpClient        *http.Client
	dnsVerifier       DNSVerifier
	verificationDelay time.Duration
}

type response[T any] struct {
	Success bool       `json:"success"`
	Errors  []apiError `json:"errors"`
	Result  T          `json:"result"`
}
type apiError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}
type zone struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Paused bool   `json:"paused"`
}
type record struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	TTL     int    `json:"ttl"`
	Proxied bool   `json:"proxied"`
	Comment string `json:"comment"`
}

func New(config Config) (*Client, error) {
	if strings.TrimSpace(config.APIToken) == "" || strings.TrimSpace(config.ZoneID) == "" || strings.TrimSpace(config.ManagedSuffix) == "" {
		return nil, errors.New("cloudflare token, zone id and managed suffix are required")
	}
	baseURL := strings.TrimRight(strings.TrimSpace(config.BaseURL), "/")
	if baseURL == "" {
		baseURL = "https://api.cloudflare.com/client/v4"
	}
	httpClient := config.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	verifier := config.DNSVerifier
	if verifier == nil {
		verifier = newDoHVerifier(httpClient, config.DoHEndpoints)
	}
	delay := config.VerificationDelay
	if delay == 0 {
		delay = 3 * time.Second
	}
	return &Client{token: strings.TrimSpace(config.APIToken), zoneID: strings.TrimSpace(config.ZoneID), managedSuffix: strings.TrimSpace(config.ManagedSuffix), baseURL: baseURL, httpClient: httpClient, dnsVerifier: verifier, verificationDelay: delay}, nil
}

func (client *Client) Observe(ctx context.Context, request domainbinding.ObserveRequest) (domainbinding.RecordObservation, error) {
	if err := client.validateZone(ctx); err != nil {
		return domainbinding.RecordObservation{}, err
	}
	records, err := client.listRecords(ctx, request.FQDN)
	if err != nil {
		return domainbinding.RecordObservation{}, err
	}
	if len(records) == 0 {
		return domainbinding.RecordObservation{}, nil
	}
	expectedType := request.RecordType
	if expectedType == "" {
		expectedType = domainbinding.RecordTypeAAAA
	}
	if len(records) != 1 {
		return domainbinding.RecordObservation{}, &Error{Kind: ErrorRecordConflict, Message: "expected a single managed DNS record"}
	}
	item := records[0]
	itemType := domainbinding.RecordType(strings.ToUpper(strings.TrimSpace(item.Type)))
	if request.AllowAnyManagedType {
		if itemType != domainbinding.RecordTypeAAAA && itemType != domainbinding.RecordTypeCNAME {
			return domainbinding.RecordObservation{}, &Error{Kind: ErrorRecordConflict, Message: "unsupported conflicting DNS record type"}
		}
	} else if itemType != expectedType {
		return domainbinding.RecordObservation{}, &Error{Kind: ErrorRecordConflict, Message: fmt.Sprintf("expected exactly one %s record", expectedType)}
	}
	if request.ProviderRecordID != "" && request.ProviderRecordID != item.ID {
		return domainbinding.RecordObservation{}, &Error{Kind: ErrorRecordIdentity, Message: "record identity changed"}
	}
	switch itemType {
	case domainbinding.RecordTypeAAAA:
		if addr, err := netip.ParseAddr(strings.TrimSpace(item.Content)); err != nil || !addr.Is6() || addr.Is4In6() {
			return domainbinding.RecordObservation{}, &Error{Kind: ErrorMalformed, Message: "record contains invalid IPv6"}
		}
	case domainbinding.RecordTypeCNAME:
		if _, err := domainbinding.NormalizeTargetFQDN(item.Content); err != nil {
			return domainbinding.RecordObservation{}, &Error{Kind: ErrorMalformed, Message: "record contains invalid CNAME target"}
		}
	}
	return observation(item), nil
}

func (client *Client) Apply(ctx context.Context, request domainbinding.ApplyRequest) (domainbinding.RecordObservation, error) {
	recordType := request.EffectiveRecordType()
	var desiredContent string
	switch recordType {
	case domainbinding.RecordTypeCNAME:
		normalizedTarget, err := domainbinding.NormalizeTargetFQDN(request.EffectiveContent())
		if err != nil || normalizedTarget == normalizeDNSName(request.FQDN) {
			return domainbinding.RecordObservation{}, &Error{Kind: ErrorMalformed, Message: "invalid desired CNAME target"}
		}
		desiredContent = normalizedTarget
	default:
		desired, err := netip.ParseAddr(strings.TrimSpace(request.EffectiveContent()))
		if err != nil || !desired.Is6() || desired.Is4In6() {
			return domainbinding.RecordObservation{}, &Error{Kind: ErrorMalformed, Message: "invalid desired IPv6"}
		}
		desiredContent = desired.String()
	}
	if err := client.validateZone(ctx); err != nil {
		return domainbinding.RecordObservation{}, err
	}
	var applied record
	if request.ProviderRecordID == "" {
		existing, listErr := client.listRecords(ctx, request.FQDN)
		if listErr != nil {
			return domainbinding.RecordObservation{}, listErr
		}
		deletedExisting := false
		if len(existing) > 0 {
			if request.ReplaceExistingType && len(existing) == 1 && isManagedRecordType(existing[0].Type) && !strings.EqualFold(existing[0].Type, string(recordType)) {
				if err := client.deleteRecord(ctx, existing[0].ID); err != nil {
					return domainbinding.RecordObservation{}, err
				}
				deletedExisting = true
			} else {
				return domainbinding.RecordObservation{}, &Error{Kind: ErrorRecordConflict, Message: "record appeared before create"}
			}
		}
		payload := map[string]any{"type": string(recordType), "name": request.FQDN, "content": desiredContent, "ttl": normalizedTTL(request.TTL), "proxied": request.Proxied}
		if err := client.call(ctx, http.MethodPost, "/zones/"+url.PathEscape(client.zoneID)+"/dns_records", payload, &applied); err != nil {
			return domainbinding.RecordObservation{RecordDeleted: deletedExisting}, err
		}
	} else {
		existing, listErr := client.listRecords(ctx, request.FQDN)
		if listErr != nil {
			return domainbinding.RecordObservation{}, listErr
		}
		if len(existing) != 1 || existing[0].ID != request.ProviderRecordID {
			return domainbinding.RecordObservation{}, &Error{Kind: ErrorRecordIdentity, Message: "record identity changed before update"}
		}
		if strings.EqualFold(existing[0].Type, string(recordType)) {
			patchPayload := map[string]any{"content": desiredContent}
			if recordType == domainbinding.RecordTypeCNAME {
				patchPayload["proxied"] = request.Proxied
				if request.TTL > 0 {
					patchPayload["ttl"] = normalizedTTL(request.TTL)
				}
			}
			if err := client.call(ctx, http.MethodPatch, "/zones/"+url.PathEscape(client.zoneID)+"/dns_records/"+url.PathEscape(request.ProviderRecordID), patchPayload, &applied); err != nil {
				return domainbinding.RecordObservation{}, err
			}
		} else if request.ReplaceExistingType && isManagedRecordType(existing[0].Type) {
			if err := client.deleteRecord(ctx, existing[0].ID); err != nil {
				return domainbinding.RecordObservation{}, err
			}
			payload := map[string]any{"type": string(recordType), "name": request.FQDN, "content": desiredContent, "ttl": normalizedTTL(request.TTL), "proxied": request.Proxied}
			if err := client.call(ctx, http.MethodPost, "/zones/"+url.PathEscape(client.zoneID)+"/dns_records", payload, &applied); err != nil {
				return domainbinding.RecordObservation{RecordDeleted: true}, err
			}
		} else {
			return domainbinding.RecordObservation{}, &Error{Kind: ErrorRecordIdentity, Message: "record identity changed before update"}
		}
	}
	if applied.ID == "" {
		return domainbinding.RecordObservation{}, &Error{Kind: ErrorMalformed, Message: "missing record id"}
	}
	if !applied.Proxied && client.verificationDelay > 0 {
		timer := time.NewTimer(client.verificationDelay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return observation(applied), ctx.Err()
		case <-timer.C:
		}
	}
	var reread record
	if err := client.call(ctx, http.MethodGet, "/zones/"+url.PathEscape(client.zoneID)+"/dns_records/"+url.PathEscape(applied.ID), nil, &reread); err != nil {
		return observation(applied), err
	}
	if !strings.EqualFold(reread.Type, string(recordType)) || !recordContentMatches(recordType, reread.Content, desiredContent) || reread.TTL != applied.TTL || reread.Proxied != applied.Proxied {
		return observation(reread), &Error{Kind: ErrorRecordIdentity, Message: "record changed after apply"}
	}
	if reread.Proxied {
		return observation(reread), nil
	}
	switch recordType {
	case domainbinding.RecordTypeCNAME:
		cnameVerifier, ok := client.dnsVerifier.(CNAMEVerifier)
		if !ok {
			return observation(reread), nil
		}
		targets, err := cnameVerifier.LookupCNAME(ctx, request.FQDN)
		if err != nil {
			return observation(reread), &Error{Kind: ErrorDNSNotConverged, Retryable: true, Message: "authoritative DNS query failed"}
		}
		if len(targets) == 0 || normalizeDNSName(targets[0]) != desiredContent {
			return observation(reread), &Error{Kind: ErrorDNSNotConverged, Retryable: true, Message: "authoritative DNS does not match desired CNAME"}
		}
	default:
		addresses, err := client.dnsVerifier.LookupAAAA(ctx, request.FQDN)
		if err != nil {
			return observation(reread), &Error{Kind: ErrorDNSNotConverged, Retryable: true, Message: "authoritative DNS query failed"}
		}
		if len(addresses) != 1 || addresses[0] != desiredContent {
			return observation(reread), &Error{Kind: ErrorDNSNotConverged, Retryable: true, Message: "authoritative DNS does not match desired IPv6"}
		}
	}
	return observation(reread), nil
}

func isManagedRecordType(value string) bool {
	return strings.EqualFold(strings.TrimSpace(value), string(domainbinding.RecordTypeAAAA)) ||
		strings.EqualFold(strings.TrimSpace(value), string(domainbinding.RecordTypeCNAME))
}

func normalizeDNSName(value string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(value)), ".")
}

func recordContentMatches(recordType domainbinding.RecordType, actual, desired string) bool {
	if recordType == domainbinding.RecordTypeCNAME {
		return normalizeDNSName(actual) == normalizeDNSName(desired)
	}
	return strings.TrimSpace(actual) == strings.TrimSpace(desired)
}

func normalizedTTL(value int) int {
	if value <= 0 {
		return 120
	}
	return value
}
func observation(item record) domainbinding.RecordObservation {
	recordType := domainbinding.RecordType(strings.ToUpper(strings.TrimSpace(item.Type)))
	content := strings.TrimSpace(item.Content)
	ipv6 := ""
	if recordType == domainbinding.RecordTypeCNAME {
		content = normalizeDNSName(content)
	} else {
		recordType = domainbinding.RecordTypeAAAA
		ipv6 = content
	}
	return domainbinding.RecordObservation{
		Exists:     true,
		RecordID:   item.ID,
		RecordType: recordType,
		IPv6:       ipv6,
		Content:    content,
		TTL:        item.TTL,
		Proxied:    item.Proxied,
		Comment:    item.Comment,
	}
}

func (client *Client) deleteRecord(ctx context.Context, recordID string) error {
	return client.call(ctx, http.MethodDelete, "/zones/"+url.PathEscape(client.zoneID)+"/dns_records/"+url.PathEscape(recordID), nil, nil)
}

func (client *Client) validateZone(ctx context.Context) error {
	var item zone
	if err := client.call(ctx, http.MethodGet, "/zones/"+url.PathEscape(client.zoneID), nil, &item); err != nil {
		return err
	}
	if item.Name != client.managedSuffix || item.Status != "active" || item.Paused {
		return &Error{Kind: ErrorZone, Message: "configured zone is not the active managed suffix"}
	}
	return nil
}

func (client *Client) listRecords(ctx context.Context, fqdn string) ([]record, error) {
	query := url.Values{"name": []string{fqdn}}
	var records []record
	err := client.call(ctx, http.MethodGet, "/zones/"+url.PathEscape(client.zoneID)+"/dns_records?"+query.Encode(), nil, &records)
	return records, err
}

func (client *Client) call(ctx context.Context, method, path string, payload any, result any) error {
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, client.baseURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+client.token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.httpClient.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return &Error{Kind: ErrorTimeout, Retryable: true, Message: "request timed out"}
		}
		return &Error{Kind: ErrorUpstream, Retryable: true, Message: "request failed"}
	}
	defer resp.Body.Close()
	decoder := json.NewDecoder(io.LimitReader(resp.Body, 2<<20))
	var envelope response[json.RawMessage]
	if err := decoder.Decode(&envelope); err != nil {
		return &Error{Kind: ErrorMalformed, Status: resp.StatusCode, Message: "invalid JSON response"}
	}
	if !envelope.Success || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return classify(resp.StatusCode, envelope.Errors)
	}
	if result != nil && len(envelope.Result) > 0 && string(envelope.Result) != "null" {
		if err := json.Unmarshal(envelope.Result, result); err != nil {
			return &Error{Kind: ErrorMalformed, Status: resp.StatusCode, Message: "invalid result payload"}
		}
	}
	return nil
}

func classify(status int, apiErrors []apiError) error {
	code := 0
	message := "request rejected"
	if len(apiErrors) > 0 {
		code = apiErrors[0].Code
		message = apiErrors[0].Message
	}
	kind := ErrorUpstream
	retryable := status == http.StatusTooManyRequests || status >= 500
	switch status {
	case http.StatusUnauthorized:
		kind = ErrorAuthentication
		retryable = false
	case http.StatusForbidden:
		kind = ErrorPermission
		retryable = false
	case http.StatusNotFound:
		kind = ErrorRecordIdentity
		retryable = false
	case http.StatusTooManyRequests:
		kind = ErrorRateLimited
		retryable = true
	}
	return &Error{Kind: kind, Retryable: retryable, Status: status, Code: code, Message: message}
}

var defaultDoHEndpoints = []string{
	"https://cloudflare-dns.com/dns-query",
	"https://dns.alidns.com/resolve",
}

type dohVerifier struct {
	httpClient *http.Client
	endpoints  []string
}

type dohResponse struct {
	Status int         `json:"Status"`
	Answer []dohAnswer `json:"Answer"`
}

type dohAnswer struct {
	Name string `json:"name"`
	Type int    `json:"type"`
	TTL  int    `json:"TTL"`
	Data string `json:"data"`
}

func newDoHVerifier(httpClient *http.Client, endpoints []string) dohVerifier {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	selected := make([]string, 0, len(endpoints))
	for _, endpoint := range endpoints {
		if trimmed := strings.TrimSpace(endpoint); trimmed != "" {
			selected = append(selected, trimmed)
		}
	}
	if len(selected) == 0 {
		selected = append([]string{}, defaultDoHEndpoints...)
	}
	return dohVerifier{httpClient: httpClient, endpoints: selected}
}

func (verifier dohVerifier) LookupAAAA(ctx context.Context, fqdn string) ([]string, error) {
	answers, err := verifier.query(ctx, fqdn, "AAAA", 28)
	if err != nil {
		return nil, err
	}
	result := make([]string, 0, len(answers))
	for _, data := range answers {
		addr, err := netip.ParseAddr(strings.TrimSpace(data))
		if err != nil || !addr.Is6() || addr.Is4In6() {
			continue
		}
		result = append(result, addr.String())
	}
	return result, nil
}

func (verifier dohVerifier) LookupCNAME(ctx context.Context, fqdn string) ([]string, error) {
	answers, err := verifier.query(ctx, fqdn, "CNAME", 5)
	if err != nil {
		return nil, err
	}
	result := make([]string, 0, len(answers))
	for _, data := range answers {
		if normalized := normalizeDNSName(data); normalized != "" {
			result = append(result, normalized)
		}
	}
	return result, nil
}

func (verifier dohVerifier) query(ctx context.Context, fqdn, qtype string, rrType int) ([]string, error) {
	var lastErr error
	for _, endpoint := range verifier.endpoints {
		parsed, err := url.Parse(endpoint)
		if err != nil {
			lastErr = err
			continue
		}
		params := parsed.Query()
		params.Set("name", normalizeDNSName(fqdn))
		params.Set("type", qtype)
		parsed.RawQuery = params.Encode()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("Accept", "application/dns-json")
		resp, err := verifier.httpClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		var payload dohResponse
		decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("doh endpoint %s returned status %d", endpoint, resp.StatusCode)
			continue
		}
		if decodeErr != nil {
			lastErr = decodeErr
			continue
		}
		if payload.Status != 0 {
			lastErr = fmt.Errorf("doh status %d", payload.Status)
			continue
		}
		values := make([]string, 0, len(payload.Answer))
		for _, answer := range payload.Answer {
			if answer.Type == rrType && strings.TrimSpace(answer.Data) != "" {
				values = append(values, answer.Data)
			}
		}
		return values, nil
	}
	if lastErr == nil {
		lastErr = errors.New("no doh endpoints configured")
	}
	return nil, lastErr
}
