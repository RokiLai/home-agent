package router

import (
	"context"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"homeagent/internal/domainbinding"
)

const (
	testToken = "local-test-token-32-characters-long"
	testName  = "mac.rokilai.online"
)

type fakeProvider struct {
	observation domainbinding.RecordObservation
	apply       func(domainbinding.ApplyRequest) (domainbinding.RecordObservation, error)
}

func (f fakeProvider) Observe(context.Context, domainbinding.ObserveRequest) (domainbinding.RecordObservation, error) {
	return f.observation, nil
}

func (f fakeProvider) Apply(_ context.Context, req domainbinding.ApplyRequest) (domainbinding.RecordObservation, error) {
	return f.apply(req)
}

func startClient(t *testing.T, provider fakeProvider) (*Client, string) {
	t.Helper()
	handler, err := NewHandler(testToken, []string{testName}, provider)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(caPath, cert, 0600); err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(server.URL, testToken, caPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.http.CloseIdleConnections)
	return client, caPath
}

func TestRouterProviderTLSObserveAndApply(t *testing.T) {
	observation := domainbinding.RecordObservation{
		Exists: true, RecordID: "record-1", RecordType: domainbinding.RecordTypeAAAA,
		Content: "2001:db8::1", TTL: 120,
	}
	client, _ := startClient(t, fakeProvider{
		observation: observation,
		apply: func(req domainbinding.ApplyRequest) (domainbinding.RecordObservation, error) {
			if req.FQDN != testName || req.ProviderRecordID != "record-1" || req.DesiredIPv6 != "2001:db8::2" ||
				req.TTL != 120 || !req.Proxied || !req.ReplaceExistingType {
				t.Errorf("unexpected apply request: %+v", req)
			}
			got := observation
			got.Content = req.DesiredIPv6
			got.Proxied = req.Proxied
			return got, nil
		},
	})
	ctx := context.Background()
	got, err := client.Observe(ctx, domainbinding.ObserveRequest{FQDN: testName})
	if err != nil || got != observation {
		t.Fatalf("observe = %+v, %v", got, err)
	}
	got, err = client.Apply(ctx, domainbinding.ApplyRequest{
		FQDN: testName, RecordType: domainbinding.RecordTypeAAAA, ProviderRecordID: "record-1",
		DesiredIPv6: "2001:db8::2", TTL: 120, Proxied: true, ReplaceExistingType: true,
	})
	if err != nil || got.Content != "2001:db8::2" || !got.Proxied {
		t.Fatalf("apply = %+v, %v", got, err)
	}
}

func TestRouterProviderPreservesPartialMutation(t *testing.T) {
	client, _ := startClient(t, fakeProvider{
		apply: func(domainbinding.ApplyRequest) (domainbinding.RecordObservation, error) {
			return domainbinding.RecordObservation{RecordDeleted: true}, &providerError{Kind: "upstream", Retryable: true}
		},
	})
	result, err := client.Apply(context.Background(), domainbinding.ApplyRequest{FQDN: testName})
	assertCategory(t, err, "upstream", true)
	if !result.RecordDeleted {
		t.Fatal("record deletion was lost in transport")
	}
}

func TestRouterProviderRejectsUntrustedOrDisallowedRequests(t *testing.T) {
	client, caPath := startClient(t, fakeProvider{})
	ctx := context.Background()
	if _, err := NewHandler(testToken, []string{domainbinding.ManagedSuffix}, fakeProvider{}); err == nil {
		t.Fatal("root domain accepted in allowlist")
	}
	for _, name := range []string{domainbinding.ManagedSuffix, "hg.rokilai.online", "mac.rokilai.online.example"} {
		_, err := client.Apply(ctx, domainbinding.ApplyRequest{FQDN: name})
		assertCategory(t, err, "permission", false)
	}
	badToken, err := NewClient(client.endpoint, strings.Repeat("x", 32), caPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(badToken.http.CloseIdleConnections)
	_, err = badToken.Observe(ctx, domainbinding.ObserveRequest{FQDN: testName})
	assertCategory(t, err, "permission", false)

	for _, endpoint := range []string{"http://localhost", "https://user:secret@localhost", "https://localhost/other"} {
		if _, err := NewClient(endpoint, testToken, ""); err == nil {
			t.Errorf("untrusted endpoint accepted: %q", endpoint)
		}
	}
	req, err := http.NewRequest(http.MethodPost, client.endpoint+"/v1/observe", strings.NewReader(`{"FQDN":"mac.rokilai.online"}{}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testToken)
	res, err := client.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("trailing JSON status = %d", res.StatusCode)
	}
}

func TestRouterProviderSerializesWritesAndPreservesErrorClassification(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	client, _ := startClient(t, fakeProvider{
		apply: func(domainbinding.ApplyRequest) (domainbinding.RecordObservation, error) {
			close(entered)
			<-release
			return domainbinding.RecordObservation{}, &providerError{Kind: "record_identity"}
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := client.Apply(ctx, domainbinding.ApplyRequest{FQDN: testName})
		result <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("first apply did not reach the provider")
	}
	_, err := client.Apply(ctx, domainbinding.ApplyRequest{FQDN: testName})
	assertCategory(t, err, "rate_limited", true)
	once.Do(func() { close(release) })
	assertCategory(t, <-result, "record_identity", false)
}

func assertCategory(t *testing.T, err error, kind string, retry bool) {
	t.Helper()
	var classified domainbinding.ClassifiedError
	if !errors.As(err, &classified) || classified.Category() != kind || classified.CanRetry() != retry {
		t.Fatalf("error = %v, want %s (retryable = %v)", err, kind, retry)
	}
}

func TestRouterAuthorizesNewNamespaceAndExactLegacyEntries(t *testing.T) {
	provider := fakeProvider{
		apply: func(domainbinding.ApplyRequest) (domainbinding.RecordObservation, error) {
			return domainbinding.RecordObservation{}, nil
		},
	}
	handler, err := NewHandler(testToken, []string{"*.Mac.Rokilai.Online.", "mbp.rokilai.online"}, provider)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		want int
	}{
		{"App.Mac.Rokilai.Online.", http.StatusOK},
		{"mbp.rokilai.online", http.StatusOK},
		{"mac.rokilai.online", http.StatusForbidden},
		{"app.rokilai.online", http.StatusForbidden},
		{"app.fake-mac.rokilai.online", http.StatusForbidden},
		{"nested.app.mac.rokilai.online", http.StatusForbidden},
		{"app.mac.rokilai.online.example", http.StatusForbidden},
		{"*.mac.rokilai.online", http.StatusForbidden},
	} {
		for _, path := range []string{"/v1/observe", "/v1/apply"} {
			t.Run(tt.name+path, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"FQDN":"`+tt.name+`"}`))
				req.Header.Set("Authorization", "Bearer "+testToken)
				resp := httptest.NewRecorder()
				handler.ServeHTTP(resp, req)
				if resp.Code != tt.want {
					t.Fatalf("status = %d, want %d: %s", resp.Code, tt.want, resp.Body)
				}
			})
		}
	}
	wildcardHandler, err := NewHandler(testToken, []string{"*.rokilai.online"}, provider)
	if err != nil {
		t.Fatalf("expected *.rokilai.online allowlist to be accepted: %v", err)
	}
	for _, tt := range []struct {
		name string
		want int
	}{
		{"vps-hk.rokilai.online", http.StatusOK},
		{"app.mac.rokilai.online", http.StatusOK},
		{"rokilai.online", http.StatusForbidden},
		{"*.rokilai.online", http.StatusForbidden},
		{"vps-hk.other.example", http.StatusForbidden},
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/observe", strings.NewReader(`{"FQDN":"`+tt.name+`"}`))
		req.Header.Set("Authorization", "Bearer "+testToken)
		resp := httptest.NewRecorder()
		wildcardHandler.ServeHTTP(resp, req)
		if resp.Code != tt.want {
			t.Fatalf("wildcard allowlist %q status = %d, want %d: %s", tt.name, resp.Code, tt.want, resp.Body)
		}
	}
}
