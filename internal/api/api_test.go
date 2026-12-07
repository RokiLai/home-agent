package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homeagent/internal/auth"
	"homeagent/internal/broker"
	"homeagent/internal/command"
	commandfile "homeagent/internal/command/file"
	"homeagent/internal/device"
	"homeagent/internal/devicestate"
	"homeagent/internal/prefixstate"
	"homeagent/internal/registry"
	"homeagent/internal/sshsync"

	"golang.org/x/crypto/bcrypt"
)

func init() {
	auth.SetBcryptCostForTest(bcrypt.MinCost)
}

func TestFinishDispatchPersistsSentDeliveryAfterLease(t *testing.T) {
	tempDir := t.TempDir()
	commandRepo, err := commandfile.Open(filepath.Join(tempDir, "commands.json"))
	if err != nil {
		t.Fatal(err)
	}
	deliveryRepo, err := commandfile.OpenDeliveryRepository(filepath.Join(tempDir, "deliveries.json"))
	if err != nil {
		t.Fatal(err)
	}
	commands := command.NewService(commandRepo, nil)
	devices, err := registry.Open(filepath.Join(tempDir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = devices.Save(device.Device{ID: "device-1", Hostname: "device-1", SSHUser: "user", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA", ControlProtocols: []int{1}}); err != nil {
		t.Fatal(err)
	}
	c, _, err := commands.Create(command.CreateRequest{
		Kind:          command.KindSSHKeys,
		DeviceID:      "device-1",
		RequestedBy:   command.Actor{Type: "admin", ID: "admin-1"},
		TimeoutPolicy: command.TimeoutPolicy{Accept: time.Minute, Finish: time.Minute},
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err = commands.StartDispatch(c.ID)
	if err != nil {
		t.Fatal(err)
	}

	s := &Server{Registry: devices, Commands: commands, DeliveryRepo: deliveryRepo}
	updated, err := s.finishDispatch(c, 1)
	if err != nil {
		t.Fatalf("finish dispatch: %v", err)
	}
	if updated.Status != command.StatusDispatched {
		t.Fatalf("command status = %q, want %q", updated.Status, command.StatusDispatched)
	}
	delivery, err := deliveryRepo.Get(string(c.ID) + ":1")
	if err != nil {
		t.Fatal(err)
	}
	if delivery.Status != command.DeliverySent || delivery.SentAt == nil {
		t.Fatalf("delivery = %+v, want sent delivery", delivery)
	}
}

func TestRegisterListDelete(t *testing.T) {
	r, _ := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	b := broker.New()
	s := &Server{Registry: r, Broker: b, Token: "secret", AdminPublicKey: "ssh-ed25519 ADMIN", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	h := s.Handler()
	d := device.Device{ID: "a", Hostname: "a", OS: "linux", Arch: "amd64", SSHUser: "u", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA", Addresses: []string{"192.168.1.2"}}
	buf, _ := json.Marshal(d)
	req := httptest.NewRequest("POST", "/api/v1/devices/register", bytes.NewReader(buf))
	req.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("register status %d: %s", w.Code, w.Body.String())
	}
	req = httptest.NewRequest("GET", "/api/v1/devices", nil)
	req.Header.Set("Authorization", "Bearer wrong")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatalf("status %d", w.Code)
	}

	// GET /devices authorized - verify connected field is returned
	req = httptest.NewRequest("GET", "/api/v1/devices", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("GET /devices status %d: %s", w.Code, w.Body.String())
	}
	var devResp struct {
		ServerHash string `json:"server_hash"`
		Devices    []struct {
			ID        string `json:"id"`
			Connected bool   `json:"connected"`
		} `json:"devices"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &devResp); err != nil || len(devResp.Devices) != 1 {
		t.Fatalf("unexpected devResp: %v (err: %v)", devResp, err)
	}
	if devResp.Devices[0].Connected {
		t.Fatal("expected device not connected initially")
	}
	expectedServerHash := sshsync.ComputeKeySetHash([]sshsync.Key{
		{DeviceID: "homeagent-admin", PublicKey: "ssh-ed25519 ADMIN"},
		{DeviceID: "a", PublicKey: "ssh-ed25519 AAAA"},
	})
	if devResp.ServerHash != expectedServerHash {
		t.Fatalf("server_hash = %q, want %q", devResp.ServerHash, expectedServerHash)
	}

	// Subscribe device in broker -> verify connected becomes true
	_, unsubscribe := b.Subscribe("a")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if err := json.Unmarshal(w.Body.Bytes(), &devResp); err != nil || !devResp.Devices[0].Connected {
		t.Fatalf("expected device connected after subscribing, got %v", devResp)
	}
	unsubscribe()

	req = httptest.NewRequest("DELETE", "/api/v1/devices/a", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 204 {
		t.Fatalf("status %d", w.Code)
	}
}

func TestNetworkRevisionConflictResponseIsStructured(t *testing.T) {
	tests := []struct {
		name   string
		path   string
		body   func(uint64) string
		server func() *Server
	}{
		{
			name: "device network state",
			path: "/api/v1/devices/dev-1/network-state",
			body: func(rev uint64) string {
				return fmt.Sprintf(`{"network_id":"home","revision":%d,"observed_at":"2026-08-27T00:00:00Z","ipv6_addresses":[]}`, rev)
			},
			server: func() *Server { return &Server{Token: "secret", DeviceStateService: devicestate.NewService(nil)} },
		},
		{
			name: "router prefixes",
			path: "/api/v1/devices/router-1/network-prefixes",
			body: func(rev uint64) string {
				return fmt.Sprintf(`{"network_id":"home","revision":%d,"observed_at":"2026-08-27T00:00:00Z","prefixes":[]}`, rev)
			},
			server: func() *Server { return &Server{Token: "secret", PrefixStateService: prefixstate.NewService(nil)} },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := tt.server().Handler()
			for _, step := range []struct {
				revision uint64
				status   int
			}{{9, http.StatusOK}, {1, http.StatusConflict}} {
				req := httptest.NewRequest(http.MethodPut, tt.path, strings.NewReader(tt.body(step.revision)))
				req.Header.Set("Authorization", "Bearer secret")
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != step.status {
					t.Fatalf("revision %d status=%d body=%s", step.revision, rec.Code, rec.Body.String())
				}
				if step.status == http.StatusConflict {
					if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
						t.Fatalf("Content-Type=%q", got)
					}
					var body map[string]any
					if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
						t.Fatal(err)
					}
					if body["error"] != "revision_conflict" || body["current_revision"] != float64(9) || body["received_revision"] != float64(1) {
						t.Fatalf("body=%v", body)
					}
					if _, hasToken := body["token"]; hasToken {
						t.Fatal("response must not contain token")
					}
					if _, hasAuth := body["authorization"]; hasAuth {
						t.Fatal("response must not contain authorization")
					}
				}
			}
		})
	}
}

func TestNetworkRevisionContentMismatchResponse(t *testing.T) {
	tests := []struct {
		name   string
		path   string
		body1  string
		body2  string
		server func() *Server
	}{
		{
			name:  "device network state content mismatch",
			path:  "/api/v1/devices/dev-1/network-state",
			body1: `{"network_id":"home","revision":5,"observed_at":"2026-08-27T00:00:00Z","ipv6_addresses":[{"address":"2001:db8:1::1","interface":"eth0","temporary":false,"deprecated":false}]}`,
			body2: `{"network_id":"home","revision":5,"observed_at":"2026-08-27T00:00:00Z","ipv6_addresses":[{"address":"2001:db8:2::2","interface":"eth0","temporary":false,"deprecated":false}]}`,
			server: func() *Server {
				return &Server{Token: "secret", DeviceStateService: devicestate.NewService(nil)}
			},
		},
		{
			name:  "router prefixes content mismatch",
			path:  "/api/v1/devices/router-1/network-prefixes",
			body1: `{"network_id":"home","revision":5,"observed_at":"2026-08-27T00:00:00Z","prefixes":[{"prefix":"2001:db8:1::/64"}]}`,
			body2: `{"network_id":"home","revision":5,"observed_at":"2026-08-27T00:00:00Z","prefixes":[{"prefix":"2001:db8:2::/64"}]}`,
			server: func() *Server {
				return &Server{Token: "secret", PrefixStateService: prefixstate.NewService(nil)}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := tt.server().Handler()
			// Step 1: First request with revision 5
			req1 := httptest.NewRequest(http.MethodPut, tt.path, strings.NewReader(tt.body1))
			req1.Header.Set("Authorization", "Bearer secret")
			rec1 := httptest.NewRecorder()
			h.ServeHTTP(rec1, req1)
			if rec1.Code != http.StatusOK {
				t.Fatalf("first request failed: status=%d body=%s", rec1.Code, rec1.Body.String())
			}

			// Step 2: Second request with identical revision 5 but different payload
			req2 := httptest.NewRequest(http.MethodPut, tt.path, strings.NewReader(tt.body2))
			req2.Header.Set("Authorization", "Bearer secret")
			rec2 := httptest.NewRecorder()
			h.ServeHTTP(rec2, req2)
			if rec2.Code != http.StatusConflict {
				t.Fatalf("expected 409 conflict on content mismatch, got status=%d body=%s", rec2.Code, rec2.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(rec2.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body["error"] != "revision_content_mismatch" || body["current_revision"] != float64(5) || body["received_revision"] != float64(5) {
				t.Fatalf("unexpected content mismatch error body: %+v", body)
			}
		})
	}
}

func TestNetworkRevisionIdempotentSuccess(t *testing.T) {
	tests := []struct {
		name   string
		path   string
		body   string
		server func() (*Server, func() time.Time)
	}{
		{
			name: "device network state idempotent",
			path: "/api/v1/devices/dev-1/network-state",
			body: `{"network_id":"home","revision":7,"observed_at":"2026-08-27T00:00:00Z","ipv6_addresses":[{"address":"2001:db8:1::1","interface":"eth0","temporary":false,"deprecated":false}]}`,
			server: func() (*Server, func() time.Time) {
				svc := devicestate.NewService(nil)
				return &Server{Token: "secret", DeviceStateService: svc}, func() time.Time {
					st, _ := svc.Get("dev-1")
					if st == nil {
						return time.Time{}
					}
					return st.ObservedAt
				}
			},
		},
		{
			name: "router prefixes idempotent refreshes LastSeenAt",
			path: "/api/v1/devices/router-1/network-prefixes",
			body: `{"network_id":"home","revision":7,"observed_at":"2026-08-27T00:00:00Z","prefixes":[{"prefix":"2001:db8:1::/64"}]}`,
			server: func() (*Server, func() time.Time) {
				svc := prefixstate.NewService(nil)
				return &Server{Token: "secret", PrefixStateService: svc}, func() time.Time {
					st, _ := svc.GetByNetwork("home")
					if st == nil {
						return time.Time{}
					}
					return st.LastSeenAt
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, getLastSeen := tt.server()
			h := s.Handler()

			// First request
			req1 := httptest.NewRequest(http.MethodPut, tt.path, strings.NewReader(tt.body))
			req1.Header.Set("Authorization", "Bearer secret")
			rec1 := httptest.NewRecorder()
			h.ServeHTTP(rec1, req1)
			if rec1.Code != http.StatusOK {
				t.Fatalf("first request failed: status=%d body=%s", rec1.Code, rec1.Body.String())
			}
			var resp1 map[string]any
			_ = json.Unmarshal(rec1.Body.Bytes(), &resp1)
			if resp1["accepted_revision"] != float64(7) || resp1["changed"] != true {
				t.Fatalf("unexpected initial response: %+v", resp1)
			}
			seen1 := getLastSeen()

			time.Sleep(10 * time.Millisecond)

			// Idempotent second request: identical revision and payload
			req2 := httptest.NewRequest(http.MethodPut, tt.path, strings.NewReader(tt.body))
			req2.Header.Set("Authorization", "Bearer secret")
			rec2 := httptest.NewRecorder()
			h.ServeHTTP(rec2, req2)
			if rec2.Code != http.StatusOK {
				t.Fatalf("idempotent request failed: status=%d body=%s", rec2.Code, rec2.Body.String())
			}
			var resp2 map[string]any
			_ = json.Unmarshal(rec2.Body.Bytes(), &resp2)
			if resp2["accepted_revision"] != float64(7) || resp2["changed"] != false {
				t.Fatalf("idempotent response must have changed=false: %+v", resp2)
			}
			seen2 := getLastSeen()
			if strings.Contains(tt.name, "LastSeenAt") && !seen2.After(seen1) {
				t.Fatalf("LastSeenAt was not refreshed on idempotent call: seen1=%v seen2=%v", seen1, seen2)
			}
		})
	}
}

func TestPutDeviceFactsUpdatesDynamicFactsAndPreservesMACWhenMissing(t *testing.T) {
	r, err := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	original := device.Device{
		ID: "dev-facts", Hostname: "old-host", MAC: "02:00:00:00:00:01",
		AgentVersion: "v0.4.3", OS: "darwin", Arch: "arm64", SSHUser: "user",
		SSHPort: 22, PublicKey: "ssh-ed25519 AAAA", Addresses: []string{"192.168.1.10"},
	}
	if _, err := r.Save(original); err != nil {
		t.Fatal(err)
	}
	s := &Server{Registry: r, Token: "device-token", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	h := s.Handler()

	body := `{"hostname":"new-host","agent_version":"v0.4.4","os":"darwin","arch":"arm64","ssh_user":"user","ssh_port":22,"addresses":["192.168.1.42","100.100.1.1"]}`
	req := httptest.NewRequest(http.MethodPut, "/api/v1/devices/dev-facts/facts", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer device-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT facts status %d: %s", rec.Code, rec.Body.String())
	}

	got, err := r.Get("dev-facts")
	if err != nil {
		t.Fatal(err)
	}
	if got.Hostname != "new-host" || got.AgentVersion != "v0.4.4" {
		t.Fatalf("facts not updated: %+v", got)
	}
	if len(got.Addresses) != 1 || got.Addresses[0] != "192.168.1.42" {
		t.Fatalf("addresses not safely normalized: %v", got.Addresses)
	}
	if got.MAC != original.MAC {
		t.Fatalf("missing reported MAC must preserve existing MAC: got %q", got.MAC)
	}

	unauthorized := httptest.NewRequest(http.MethodPut, "/api/v1/devices/dev-facts/facts", strings.NewReader(body))
	unauthorizedRec := httptest.NewRecorder()
	h.ServeHTTP(unauthorizedRec, unauthorized)
	if unauthorizedRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized facts update status = %d, want 401", unauthorizedRec.Code)
	}
}
