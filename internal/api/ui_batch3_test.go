package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"homeagent/internal/device"
	"homeagent/internal/registry"
)

func TestIndexRoutesServeCacheHeadersAndConditional304(t *testing.T) {
	reg, err := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{
		Registry: reg,
		Token:    "admin-token",
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	h := s.Handler()

	for _, path := range []string{"/", "/dashboard"} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("GET %s status=%d", path, w.Code)
			}
			etag := w.Header().Get("ETag")
			if etag == "" {
				t.Fatalf("GET %s missing ETag header", path)
			}
			if cc := w.Header().Get("Cache-Control"); cc != "no-cache" {
				t.Fatalf("GET %s Cache-Control=%q, want no-cache", path, cc)
			}
			if !strings.Contains(w.Body.String(), "HomeAgent") {
				t.Fatalf("GET %s unexpected HTML body", path)
			}

			// HEAD returns cache headers without body.
			headReq := httptest.NewRequest(http.MethodHead, path, nil)
			headW := httptest.NewRecorder()
			h.ServeHTTP(headW, headReq)
			if headW.Code != http.StatusOK || headW.Header().Get("ETag") != etag || headW.Header().Get("Cache-Control") != "no-cache" || headW.Body.Len() != 0 {
				t.Fatalf("HEAD %s unexpected: code=%d etag=%q cc=%q bodyLen=%d", path, headW.Code, headW.Header().Get("ETag"), headW.Header().Get("Cache-Control"), headW.Body.Len())
			}

			// Conditional If-None-Match returns 304.
			condReq := httptest.NewRequest(http.MethodGet, path, nil)
			condReq.Header.Set("If-None-Match", etag)
			condW := httptest.NewRecorder()
			h.ServeHTTP(condW, condReq)
			if condW.Code != http.StatusNotModified || condW.Body.Len() != 0 || condW.Header().Get("Cache-Control") != "no-cache" {
				t.Fatalf("conditional GET %s status=%d bodyLen=%d cc=%q", path, condW.Code, condW.Body.Len(), condW.Header().Get("Cache-Control"))
			}

			// Stale ETag returns fresh 200 OK.
			missReq := httptest.NewRequest(http.MethodGet, path, nil)
			missReq.Header.Set("If-None-Match", `"stale-etag"`)
			missW := httptest.NewRecorder()
			h.ServeHTTP(missW, missReq)
			if missW.Code != http.StatusOK || !strings.Contains(missW.Body.String(), "HomeAgent") {
				t.Fatalf("stale ETag GET %s status=%d", path, missW.Code)
			}
		})
	}
}

func TestDomainBindingsNilReturns503OnWriteEndpoints(t *testing.T) {
	reg, err := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Save(device.Device{
		ID: "dev-1", Hostname: "host-1", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA",
	}); err != nil {
		t.Fatal(err)
	}
	s := &Server{
		Registry:       reg,
		Token:          "admin-token",
		DomainBindings: nil,
		Log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	h := s.Handler()

	cases := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/v1/server/domain-bindings/preflight", `{"fqdn":"srv.example.com"}`},
		{http.MethodPost, "/api/v1/server/domain-bindings", `{"fqdn":"srv.example.com"}`},
		{http.MethodPost, "/api/v1/server/domain-bindings/b-1/enable", `{"expected_revision":1,"publisher_disabled_confirmed":true}`},
		{http.MethodPost, "/api/v1/server/domain-bindings/b-1/disable", `{"expected_revision":1}`},
		{http.MethodDelete, "/api/v1/server/domain-bindings/b-1", `{"expected_revision":1}`},
		{http.MethodPost, "/api/v1/devices/dev-1/domain-bindings/preflight", `{"fqdn":"dev.example.com"}`},
		{http.MethodPost, "/api/v1/devices/dev-1/domain-bindings", `{"fqdn":"dev.example.com"}`},
		{http.MethodPost, "/api/v1/devices/dev-1/domain-bindings/b-1/enable", `{"expected_revision":1,"publisher_disabled_confirmed":true}`},
		{http.MethodPost, "/api/v1/devices/dev-1/domain-bindings/b-1/disable", `{"expected_revision":1}`},
		{http.MethodDelete, "/api/v1/devices/dev-1/domain-bindings/b-1", `{"expected_revision":1}`},
	}

	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer admin-token")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "domain_bindings_unavailable") {
			t.Fatalf("%s %s = %d body=%s, want 503 domain_bindings_unavailable", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
}
