package cloudflare

import (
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
)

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
