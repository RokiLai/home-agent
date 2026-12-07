package router

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"homeagent/internal/domainbinding"
)

const maxMessageSize = 16 * 1024

type response struct {
	Record *domainbinding.RecordObservation `json:"record"`
	Error  *providerError                   `json:"error,omitempty"`
}

type providerError struct {
	Kind      string `json:"kind"`
	Retryable bool   `json:"retryable"`
}

func (e *providerError) Error() string    { return "router DNS provider: " + e.Kind }
func (e *providerError) Category() string { return e.Kind }
func (e *providerError) CanRetry() bool   { return e.Retryable }

type Client struct {
	endpoint string
	token    string
	http     *http.Client
}

func NewClient(endpoint, token, caFile string) (*Client, error) {
	address, err := url.Parse(endpoint)
	if err != nil || address.Scheme != "https" || address.Hostname() == "" || address.User != nil ||
		address.RawQuery != "" || address.Fragment != "" || (address.Path != "" && address.Path != "/") {
		return nil, errors.New("router DNS endpoint must be an HTTPS origin")
	}
	if !validToken(token) {
		return nil, errors.New("invalid router DNS authentication token")
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, errors.New("cannot read router DNS CA certificate")
		}
		tlsConfig.RootCAs = x509.NewCertPool()
		if !tlsConfig.RootCAs.AppendCertsFromPEM(pem) {
			return nil, errors.New("invalid router DNS CA certificate")
		}
	}
	return &Client{
		endpoint: strings.TrimSuffix(address.String(), "/"),
		token:    token,
		http: &http.Client{
			Transport:     &http.Transport{TLSClientConfig: tlsConfig},
			Timeout:       95 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func validToken(token string) bool {
	return len(token) >= 32 && !strings.ContainsAny(token, " \t\r\n")
}

func (c *Client) Observe(ctx context.Context, req domainbinding.ObserveRequest) (domainbinding.RecordObservation, error) {
	return c.call(ctx, "/v1/observe", req)
}

func (c *Client) Apply(ctx context.Context, req domainbinding.ApplyRequest) (domainbinding.RecordObservation, error) {
	return c.call(ctx, "/v1/apply", req)
}

func (c *Client) call(ctx context.Context, path string, payload any) (domainbinding.RecordObservation, error) {
	var result domainbinding.RecordObservation
	body, err := json.Marshal(payload)
	if err != nil {
		return result, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+path, bytes.NewReader(body))
	if err != nil {
		return result, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return result, &providerError{Kind: "router_unreachable", Retryable: true}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		switch res.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return result, &providerError{Kind: "permission"}
		case http.StatusTooManyRequests:
			return result, &providerError{Kind: "rate_limited", Retryable: true}
		}
		return result, &providerError{Kind: "router_request_failed", Retryable: res.StatusCode >= 500}
	}
	var envelope *response
	decoder := json.NewDecoder(io.LimitReader(res.Body, maxMessageSize))
	if decoder.Decode(&envelope) != nil || envelope == nil || envelope.Record == nil || decoder.Decode(new(any)) != io.EOF {
		return result, &providerError{Kind: "malformed_response", Retryable: true}
	}
	if envelope.Error != nil {
		return *envelope.Record, envelope.Error
	}
	return *envelope.Record, nil
}
