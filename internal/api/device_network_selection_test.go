package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"homeagent/internal/device"
	"homeagent/internal/devicestate"
	"homeagent/internal/health"
	"homeagent/internal/networkaddr"
	"homeagent/internal/prefixstate"
	"homeagent/internal/registry"
)

func TestDeviceNetworkSelection(t *testing.T) {
	for _, tc := range []struct {
		name, old, want      string
		addresses            []networkaddr.ReportedIPv6Address
		router, stale, empty bool
	}{
		{name: "replace obsolete address", old: "240e:1::1", want: "240e:2::2", addresses: []networkaddr.ReportedIPv6Address{{Address: "240e:2::2"}}},
		{name: "retain valid address", old: "240e:2::2", want: "240e:2::2", addresses: []networkaddr.ReportedIPv6Address{{Address: "240e:2::1"}, {Address: "240e:2::2"}}},
		{name: "empty candidates", old: "240e:1::1"},
		{name: "reject temporary", old: "240e:1::1", addresses: []networkaddr.ReportedIPv6Address{{Address: "240e:2::2", Temporary: true}}},
		{name: "no prefix intersection", router: true, old: "240e:1::1", addresses: []networkaddr.ReportedIPv6Address{{Address: "240e:3::3"}}},
		{name: "reject deprecated", old: "240e:1::1", addresses: []networkaddr.ReportedIPv6Address{{Address: "240e:2::2", Deprecated: true}}},
		{name: "active prefix", router: true, old: "240e:1::1", want: "240e:2::2", addresses: []networkaddr.ReportedIPv6Address{{Address: "240e:2::2"}, {Address: "240e:1::2"}}},
		{name: "stale prefix", router: true, stale: true, old: "240e:1::1", addresses: []networkaddr.ReportedIPv6Address{{Address: "240e:2::2"}}},
		{name: "empty prefix", router: true, empty: true, old: "240e:1::1", addresses: []networkaddr.ReportedIPv6Address{{Address: "240e:2::2"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOMEAGENT_DDNS_ROUTER_ID", "")
			now := time.Now().UTC()
			states := devicestate.NewService(nil)
			if err := states.Save(devicestate.DeviceIPv6State{DeviceID: "d", NetworkID: "home", Revision: 1, DesiredAddress: tc.old}); err != nil {
				t.Fatal(err)
			}
			prefixes := prefixstate.NewMemoryStore()
			if tc.router {
				seen := now
				if tc.stale {
					seen = now.Add(-time.Hour)
				}
				p := []prefixstate.ReportedIPv6Prefix{{Prefix: "240e:2::/64"}}
				if tc.empty {
					p = nil
				}
				if err := prefixes.Save(prefixstate.RouterPrefixState{NetworkID: "home", RouterDeviceID: "r", LastSeenAt: seen, Prefixes: p}); err != nil {
					t.Fatal(err)
				}
			}
			s := &Server{DeviceStateService: states, PrefixStateService: prefixstate.NewService(prefixes)}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.SetPathValue("id", "d"); s.putDeviceNetworkState(w, r) }))
			defer server.Close()
			body, _ := json.Marshal(map[string]any{"network_id": "home", "revision": 2, "observed_at": now, "ipv6_addresses": tc.addresses})
			req, _ := http.NewRequest(http.MethodPut, server.URL, bytes.NewReader(body))
			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Fatalf("status %d", resp.StatusCode)
			}
			state, err := states.Get("d")
			if err != nil {
				t.Fatal(err)
			}
			if state.DesiredAddress != tc.want {
				t.Fatalf("desired=%q want=%q", state.DesiredAddress, tc.want)
			}
			// Rejected old snapshots must not replace either candidates or the selected address.
			body, _ = json.Marshal(map[string]any{"network_id": "home", "revision": 1, "observed_at": now, "ipv6_addresses": []networkaddr.ReportedIPv6Address{{Address: "240e:9::9"}}})
			req, _ = http.NewRequest(http.MethodPut, server.URL, bytes.NewReader(body))
			resp2, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp2.Body.Close()
			if resp2.StatusCode != 409 {
				t.Fatalf("old revision status %d", resp2.StatusCode)
			}
			after, _ := states.Get("d")
			if after.Revision != 2 || after.DesiredAddress != tc.want {
				t.Fatalf("rejected report changed state: %+v", after)
			}
		})
	}
}

func TestDeviceSelectionConfiguredRouterMissingAndNetworkIsolation(t *testing.T) {
	t.Setenv("HOMEAGENT_DDNS_ROUTER_ID", "r")
	t.Setenv("HOMEAGENT_DDNS_NETWORK_ID", "home")
	s := &Server{PrefixStateService: prefixstate.NewService(nil)}
	for _, tc := range []struct{ network, want string }{{"home", ""}, {"other", "240e:2::2"}} {
		st := devicestate.DeviceIPv6State{NetworkID: tc.network, DesiredAddress: "240e:1::1", ReportedAddresses: []networkaddr.ReportedIPv6Address{{Address: "240e:2::2"}}}
		if err := s.selectDeviceDesiredAddress(&st); err != nil {
			t.Fatal(err)
		}
		if st.DesiredAddress != tc.want {
			t.Fatalf("network=%s desired=%s", tc.network, st.DesiredAddress)
		}
	}
}

func TestDeviceSelectionConcurrentReportsAndRestart(t *testing.T) {
	t.Setenv("HOMEAGENT_DDNS_ROUTER_ID", "")
	path := filepath.Join(t.TempDir(), "network.json")
	repository, err := devicestate.OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	svc := devicestate.NewService(repository)
	s := &Server{DeviceStateService: svc, PrefixStateService: prefixstate.NewService(nil)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.SetPathValue("id", "d"); s.putDeviceNetworkState(w, r) }))
	defer server.Close()
	var wg sync.WaitGroup
	for revision := 1; revision <= 20; revision++ {
		wg.Add(1)
		go func(revision int) {
			defer wg.Done()
			body, _ := json.Marshal(map[string]any{"network_id": "home", "revision": revision, "observed_at": time.Now().UTC(), "ipv6_addresses": []networkaddr.ReportedIPv6Address{{Address: fmt.Sprintf("240e:2::%x", revision)}}})
			req, _ := http.NewRequest(http.MethodPut, server.URL, bytes.NewReader(body))
			resp, err := server.Client().Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
			if resp.StatusCode != 200 && resp.StatusCode != 409 {
				t.Errorf("status %d", resp.StatusCode)
			}
		}(revision)
	}
	wg.Wait()
	reopened, err := devicestate.OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	st, err := reopened.Get("d")
	if err != nil {
		t.Fatal(err)
	}
	if st.Revision != 20 || st.DesiredAddress != "240e:2::14" {
		t.Fatalf("recovered %+v", st)
	}
	// A heartbeat with unchanged candidates repairs a legacy desired address.
	st.DesiredAddress = "240e:1::1"
	if err := reopened.Save(*st); err != nil {
		t.Fatal(err)
	}
	s.DeviceStateService = devicestate.NewService(reopened)
	body, _ := json.Marshal(map[string]any{"network_id": "home", "revision": 21, "observed_at": time.Now().UTC(), "ipv6_addresses": st.ReportedAddresses})
	req, _ := http.NewRequest(http.MethodPut, server.URL, bytes.NewReader(body))
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	after, _ := reopened.Get("d")
	if after.DesiredAddress != "240e:2::14" {
		t.Fatalf("heartbeat did not recover: %+v", after)
	}
}

func TestRouterUpdateClearsDesiredAddressWithoutTouchingOtherNetwork(t *testing.T) {
	states := devicestate.NewService(nil)
	for _, id := range []string{"home", "other"} {
		if err := states.Save(devicestate.DeviceIPv6State{DeviceID: id, NetworkID: id, Revision: 4, DesiredAddress: "240e:2::2", ReportedAddresses: []networkaddr.ReportedIPv6Address{{Address: "240e:2::2"}}}); err != nil {
			t.Fatal(err)
		}
	}
	s := &Server{DeviceStateService: states, PrefixStateService: prefixstate.NewService(nil)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.SetPathValue("id", "r"); s.putRouterPrefixes(w, r) }))
	defer server.Close()
	body, _ := json.Marshal(map[string]any{"network_id": "home", "revision": 1, "observed_at": time.Now().UTC(), "prefixes": []prefixstate.ReportedIPv6Prefix{}})
	req, _ := http.NewRequest(http.MethodPut, server.URL, bytes.NewReader(body))
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	home, _ := states.Get("home")
	other, _ := states.Get("other")
	if home.DesiredAddress != "" || home.Revision != 4 || other.DesiredAddress != "240e:2::2" {
		t.Fatalf("home=%+v other=%+v", home, other)
	}
}

type failingSelectionPrefixes struct{}

func (failingSelectionPrefixes) GetByNetwork(string) (*prefixstate.RouterPrefixState, error) {
	return nil, errors.New("storage unavailable")
}
func (failingSelectionPrefixes) Save(prefixstate.RouterPrefixState) error {
	return errors.New("storage unavailable")
}
func (failingSelectionPrefixes) List() ([]prefixstate.RouterPrefixState, error) {
	return nil, errors.New("storage unavailable")
}
func TestDeviceSelectionPrefixReadFailureDoesNotFallback(t *testing.T) {
	s := &Server{PrefixStateService: prefixstate.NewService(failingSelectionPrefixes{})}
	st := devicestate.DeviceIPv6State{NetworkID: "home", ReportedAddresses: []networkaddr.ReportedIPv6Address{{Address: "240e:2::2"}}}
	if err := s.selectDeviceDesiredAddress(&st); err == nil {
		t.Fatal("storage failure accepted")
	}
	if st.DesiredAddress != "" {
		t.Fatal("storage failure selected unverified address")
	}
}

func TestConcurrentRouterAndDeviceReportsKeepLatestRevision(t *testing.T) {
	t.Setenv("HOMEAGENT_DDNS_ROUTER_ID", "r")
	t.Setenv("HOMEAGENT_DDNS_NETWORK_ID", "home")
	states := devicestate.NewService(nil)
	s := &Server{DeviceStateService: states, PrefixStateService: prefixstate.NewService(nil)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/prefixes" {
			r.SetPathValue("id", "r")
			s.putRouterPrefixes(w, r)
		} else {
			r.SetPathValue("id", "d")
			s.putDeviceNetworkState(w, r)
		}
	}))
	defer server.Close()
	var wg sync.WaitGroup
	for revision := 1; revision <= 10; revision++ {
		for _, prefix := range []bool{false, true} {
			wg.Add(1)
			go func(revision int, prefix bool) {
				defer wg.Done()
				path := "/device"
				payload := map[string]any{"network_id": "home", "revision": revision, "observed_at": time.Now().UTC()}
				if prefix {
					path = "/prefixes"
					payload["prefixes"] = []prefixstate.ReportedIPv6Prefix{{Prefix: "240e:2::/64"}}
				} else {
					payload["ipv6_addresses"] = []networkaddr.ReportedIPv6Address{{Address: fmt.Sprintf("240e:2::%x", revision)}}
				}
				body, _ := json.Marshal(payload)
				req, _ := http.NewRequest(http.MethodPut, server.URL+path, bytes.NewReader(body))
				resp, err := server.Client().Do(req)
				if err != nil {
					t.Error(err)
					return
				}
				resp.Body.Close()
				if resp.StatusCode != 200 && resp.StatusCode != 409 {
					t.Errorf("status %d", resp.StatusCode)
				}
			}(revision, prefix)
		}
	}
	wg.Wait()
	state, err := states.Get("d")
	if err != nil {
		t.Fatal(err)
	}
	if state.Revision != 10 || state.DesiredAddress != "240e:2::a" {
		t.Fatalf("final %+v", state)
	}
}

func TestDeviceSelectionIgnoreRouterPrefixBypassesHomePrefixesAndSurvivesRouterUpdates(t *testing.T) {
	t.Setenv("HOMEAGENT_DDNS_ROUTER_ID", "router-1")
	t.Setenv("HOMEAGENT_DDNS_NETWORK_ID", "home")

	now := time.Now().UTC()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []device.Device{
		{ID: "vps-hk", Hostname: "vps-hk", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA", DDNSIgnoreRouterPrefix: true},
		{ID: "lan-1", Hostname: "lan-1", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 BBBB"},
	} {
		if _, err := reg.Save(d); err != nil {
			t.Fatal(err)
		}
	}

	states := devicestate.NewService(nil)
	_, _, err = states.UpdateReportedAddresses("vps-hk", "home", 1, now, []networkaddr.ReportedIPv6Address{{Address: "2a12:bec0:168:166::"}})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = states.UpdateReportedAddresses("lan-1", "home", 1, now, []networkaddr.ReportedIPv6Address{{Address: "240e:2::10"}})
	if err != nil {
		t.Fatal(err)
	}

	prefStore := prefixstate.NewMemoryStore()
	for _, ps := range []prefixstate.RouterPrefixState{
		{NetworkID: "home", RouterDeviceID: "router-1", LastSeenAt: now, Prefixes: []prefixstate.ReportedIPv6Prefix{{Prefix: "240e:2::/64"}}},
		{NetworkID: "home", RouterDeviceID: "router-1", LastSeenAt: now.Add(-time.Hour), Prefixes: []prefixstate.ReportedIPv6Prefix{{Prefix: "240e:2::/64"}}},
		{NetworkID: "home", RouterDeviceID: "router-1", LastSeenAt: now, Prefixes: nil},
	} {
		if err := prefStore.Save(ps); err != nil {
			t.Fatal(err)
		}
		s := &Server{Registry: reg, DeviceStateService: states, PrefixStateService: prefixstate.NewService(prefStore)}
		vpsState, _ := states.Get("vps-hk")
		if err := s.selectDeviceDesiredAddress(vpsState); err != nil {
			t.Fatal(err)
		}
		if vpsState.DesiredAddress != "2a12:bec0:168:166::" {
			t.Fatalf("vps-hk desired = %q, want 2a12:bec0:168:166::", vpsState.DesiredAddress)
		}
	}

	s := &Server{Registry: reg, DeviceStateService: states, PrefixStateService: prefixstate.NewService(prefStore)}
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.SetPathValue("id", "router-1")
		s.putRouterPrefixes(w, r)
	}))
	defer routerSrv.Close()
	body, _ := json.Marshal(map[string]any{
		"network_id":  "home",
		"revision":    2,
		"observed_at": now,
		"prefixes":    []prefixstate.ReportedIPv6Prefix{{Prefix: "240e:9::/64"}},
	})
	req, _ := http.NewRequest(http.MethodPut, routerSrv.URL, bytes.NewReader(body))
	resp, err := routerSrv.Client().Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("putRouterPrefixes status=%v err=%v", resp, err)
	}
	_ = resp.Body.Close()
	vpsAfter, _ := states.Get("vps-hk")
	lanAfter, _ := states.Get("lan-1")
	if vpsAfter.DesiredAddress != "2a12:bec0:168:166::" || lanAfter.DesiredAddress != "" {
		t.Fatalf("unexpected after router update: vps=%q lan=%q", vpsAfter.DesiredAddress, lanAfter.DesiredAddress)
	}
}

func TestDeviceDDNSIgnoreRouterPrefixPATCHRecalculatesAndSurvivesFacts(t *testing.T) {
	t.Setenv("HOMEAGENT_DDNS_ROUTER_ID", "router-1")
	t.Setenv("HOMEAGENT_DDNS_NETWORK_ID", "home")

	now := time.Now().UTC()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Save(device.Device{ID: "vps-hk", Hostname: "vps-hk", OS: "linux", Arch: "amd64", SSHUser: "root", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA"}); err != nil {
		t.Fatal(err)
	}
	states := devicestate.NewService(nil)
	prefStore := prefixstate.NewMemoryStore()
	_ = prefStore.Save(prefixstate.RouterPrefixState{
		NetworkID:      "home",
		RouterDeviceID: "router-1",
		LastSeenAt:     now,
		Prefixes:       []prefixstate.ReportedIPv6Prefix{{Prefix: "240e:2::/64"}},
	})
	healthRepo, _ := health.NewFileRepository(filepath.Join(t.TempDir(), "health"))
	healthSvc := health.NewService(health.ServiceConfig{Config: health.DefaultEvaluatorConfig(), Repo: healthRepo})
	h := (&Server{
		Registry:           reg,
		DeviceStateService: states,
		PrefixStateService: prefixstate.NewService(prefStore),
		Health:             healthSvc,
		Token:              "test-token",
	}).Handler()

	// Initial report while in "home" with router prefix filtering active clears DesiredAddress.
	netBody, _ := json.Marshal(map[string]any{
		"network_id":     "home",
		"revision":       1,
		"observed_at":    now,
		"ipv6_addresses": []networkaddr.ReportedIPv6Address{{Address: "2a12:bec0:168:166::"}},
	})
	reqNet := httptest.NewRequest(http.MethodPut, "/api/v1/devices/vps-hk/network-state", bytes.NewReader(netBody))
	reqNet.Header.Set("Authorization", "Bearer test-token")
	recNet := httptest.NewRecorder()
	h.ServeHTTP(recNet, reqNet)
	if recNet.Code != http.StatusOK {
		t.Fatalf("network-state status %d: %s", recNet.Code, recNet.Body.String())
	}
	if st, _ := states.Get("vps-hk"); st.DesiredAddress != "" {
		t.Fatalf("expected empty desired before opt-out, got %q", st.DesiredAddress)
	}

	// Enabling ddns_ignore_router_prefix via PATCH immediately selects the reported public IPv6.
	reqEnable := httptest.NewRequest(http.MethodPatch, "/api/v1/devices/vps-hk", strings.NewReader(`{"ddns_ignore_router_prefix":true}`))
	reqEnable.Header.Set("Authorization", "Bearer test-token")
	recEnable := httptest.NewRecorder()
	h.ServeHTTP(recEnable, reqEnable)
	if recEnable.Code != http.StatusOK {
		t.Fatalf("patch enable status %d: %s", recEnable.Code, recEnable.Body.String())
	}
	var dto map[string]any
	if err := json.Unmarshal(recEnable.Body.Bytes(), &dto); err != nil || dto["ddns_ignore_router_prefix"] != true {
		t.Fatalf("unexpected patch dto: %s err=%v", recEnable.Body.String(), err)
	}
	if st, _ := states.Get("vps-hk"); st.DesiredAddress != "2a12:bec0:168:166::" {
		t.Fatalf("expected immediate desired recalculation, got %q", st.DesiredAddress)
	}

	// Agent facts report does not reset ddns_ignore_router_prefix.
	reqFacts := httptest.NewRequest(http.MethodPut, "/api/v1/devices/vps-hk/facts", strings.NewReader(`{"hostname":"vps-hk","os":"linux","arch":"amd64","ssh_user":"root","ssh_port":22,"addresses":["2a12:bec0:168:166::"]}`))
	reqFacts.Header.Set("Authorization", "Bearer test-token")
	recFacts := httptest.NewRecorder()
	h.ServeHTTP(recFacts, reqFacts)
	if recFacts.Code != http.StatusOK {
		t.Fatalf("facts status %d: %s", recFacts.Code, recFacts.Body.String())
	}
	if got, _ := reg.Get("vps-hk"); !got.DDNSIgnoreRouterPrefix {
		t.Fatal("putDeviceFacts reset ddns_ignore_router_prefix")
	}

	// Disabling ddns_ignore_router_prefix re-applies router prefix filtering immediately.
	reqDisable := httptest.NewRequest(http.MethodPatch, "/api/v1/devices/vps-hk", strings.NewReader(`{"ddns_ignore_router_prefix":false}`))
	reqDisable.Header.Set("Authorization", "Bearer test-token")
	recDisable := httptest.NewRecorder()
	h.ServeHTTP(recDisable, reqDisable)
	if recDisable.Code != http.StatusOK {
		t.Fatalf("patch disable status %d: %s", recDisable.Code, recDisable.Body.String())
	}
	if st, _ := states.Get("vps-hk"); st.DesiredAddress != "" {
		t.Fatalf("expected empty desired after re-enabling prefix filter, got %q", st.DesiredAddress)
	}
}
