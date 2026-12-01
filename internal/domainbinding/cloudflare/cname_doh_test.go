package cloudflare

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"homeagent/internal/domainbinding"
)

type fakeCNAMEVerifier struct {
	aaaa  []string
	cname []string
	err   error
}

func (v fakeCNAMEVerifier) LookupAAAA(context.Context, string) ([]string, error) {
	return v.aaaa, v.err
}

func (v fakeCNAMEVerifier) LookupCNAME(context.Context, string) ([]string, error) {
	return v.cname, v.err
}

func TestClientApplyCNAMEReplacesExistingAAAA(t *testing.T) {
	deleted := false
	created := false
	var createPayload map[string]any

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/zones/zone":
			w.Write(fixture(t, "zone-success.json"))
		case r.Method == http.MethodGet && r.URL.Path == "/zones/zone/dns_records":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"result": []map[string]any{{
					"id":      "old-aaaa-1",
					"type":    "AAAA",
					"name":    "vibeone.rokilai.online",
					"content": "2409:8a55::1",
					"ttl":     120,
					"proxied": false,
				}},
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/zones/zone/dns_records/old-aaaa-1":
			deleted = true
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": map[string]any{"id": "old-aaaa-1"}})
		case r.Method == http.MethodPost && r.URL.Path == "/zones/zone/dns_records":
			created = true
			if err := json.NewDecoder(r.Body).Decode(&createPayload); err != nil {
				t.Fatal(err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"result": map[string]any{
					"id":      "new-cname-1",
					"type":    "CNAME",
					"name":    "vibeone.rokilai.online",
					"content": "rokilai.online",
					"ttl":     120,
					"proxied": false,
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/zones/zone/dns_records/new-cname-1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"result": map[string]any{
					"id":      "new-cname-1",
					"type":    "CNAME",
					"name":    "vibeone.rokilai.online",
					"content": "rokilai.online",
					"ttl":     120,
					"proxied": false,
				},
			})
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	client, err := New(Config{
		APIToken:          "token",
		ZoneID:            "zone",
		ManagedSuffix:     "rokilai.online",
		BaseURL:           server.URL,
		HTTPClient:        server.Client(),
		DNSVerifier:       fakeCNAMEVerifier{cname: []string{"rokilai.online"}},
		VerificationDelay: time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	obs, err := client.Apply(context.Background(), domainbinding.ApplyRequest{
		FQDN:                "vibeone.rokilai.online",
		RecordType:          domainbinding.RecordTypeCNAME,
		ProviderRecordID:    "old-aaaa-1",
		DesiredContent:      "rokilai.online",
		TTL:                 120,
		Proxied:             false,
		ReplaceExistingType: true,
	})
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if !deleted || !created {
		t.Fatalf("expected delete+create replacement, deleted=%v created=%v", deleted, created)
	}
	if createPayload["type"] != "CNAME" || createPayload["content"] != "rokilai.online" {
		t.Fatalf("unexpected create payload: %+v", createPayload)
	}
	if obs.RecordID != "new-cname-1" || obs.RecordType != domainbinding.RecordTypeCNAME || obs.Content != "rokilai.online" {
		t.Fatalf("unexpected observation: %+v", obs)
	}
}

func TestClientObserveRejectsUnsupportedConflictType(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/zones/zone":
			w.Write(fixture(t, "zone-success.json"))
		case r.Method == http.MethodGet && r.URL.Path == "/zones/zone/dns_records":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"result": []map[string]any{{
					"id":      "mx-1",
					"type":    "MX",
					"name":    "mail.rokilai.online",
					"content": "mx.example.com",
				}},
			})
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()

	client, err := New(Config{
		APIToken:      "token",
		ZoneID:        "zone",
		ManagedSuffix: "rokilai.online",
		BaseURL:       server.URL,
		HTTPClient:    server.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Observe(context.Background(), domainbinding.ObserveRequest{
		FQDN:                "mail.rokilai.online",
		RecordType:          domainbinding.RecordTypeCNAME,
		AllowAnyManagedType: true,
	})
	var providerErr *Error
	if !errors.As(err, &providerErr) || providerErr.Kind != ErrorRecordConflict {
		t.Fatalf("expected ErrorRecordConflict, got %v", err)
	}
}

func TestDoHVerifierLookupAndFallback(t *testing.T) {
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer primary.Close()

	secondary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "application/dns-json" {
			t.Fatalf("missing Accept header: %q", r.Header.Get("Accept"))
		}
		switch r.URL.Query().Get("type") {
		case "AAAA":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Status": 0,
				"Answer": []map[string]any{
					{"name": "rokilai.online.", "type": 28, "TTL": 120, "data": "2409:8a55:0001::0001"},
				},
			})
		case "CNAME":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Status": 0,
				"Answer": []map[string]any{
					{"name": "vibeone.rokilai.online.", "type": 5, "TTL": 120, "data": "ROKILAI.ONLINE."},
				},
			})
		default:
			t.Fatalf("unexpected query type %q", r.URL.Query().Get("type"))
		}
	}))
	defer secondary.Close()

	verifier := newDoHVerifier(secondary.Client(), []string{primary.URL, secondary.URL})

	aaaa, err := verifier.LookupAAAA(context.Background(), "rokilai.online")
	if err != nil {
		t.Fatalf("LookupAAAA failed: %v", err)
	}
	if len(aaaa) != 1 || aaaa[0] != "2409:8a55:1::1" {
		t.Fatalf("LookupAAAA = %v, want [2409:8a55:1::1]", aaaa)
	}

	cname, err := verifier.LookupCNAME(context.Background(), "vibeone.rokilai.online")
	if err != nil {
		t.Fatalf("LookupCNAME failed: %v", err)
	}
	if len(cname) != 1 || cname[0] != "rokilai.online" {
		t.Fatalf("LookupCNAME = %v, want [rokilai.online]", cname)
	}
}
