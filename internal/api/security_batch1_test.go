package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"homeagent/internal/auth"
	"homeagent/internal/device"
	"homeagent/internal/devicestate"
	"homeagent/internal/networkaddr"
	"homeagent/internal/servernetwork"
)

type staticServerIPv6Provider struct {
	addrs []networkaddr.ReportedIPv6Address
}

func (p *staticServerIPv6Provider) GetAddresses(_ context.Context, _ string) ([]networkaddr.ReportedIPv6Address, error) {
	return p.addrs, nil
}

func TestSecurityBatch1_RegisterAuthAndFieldScrubbing(t *testing.T) {
	s, sm, _, r, _ := setupTestServerWithAuth(t)
	h := s.Handler()

	ownerUser, _ := sm.GetUserByUsername("admin")
	adminUser, _ := sm.CreateUser("sec-admin", "Password123!", auth.RoleAdmin, ownerUser.ID)
	viewerUser, _ := sm.CreateUser("sec-viewer", "Password123!", auth.RoleViewer, ownerUser.ID)

	ownerCookie := sessionCookieFor(t, sm, "admin", "AdminPass123!")
	adminCookie := sessionCookieFor(t, sm, adminUser.Username, "Password123!")
	viewerCookie := sessionCookieFor(t, sm, viewerUser.Username, "Password123!")

	payload := `{
		"id":"rogue-dev",
		"hostname":"rogue",
		"os":"linux",
		"arch":"amd64",
		"ssh_user":"root",
		"ssh_port":22,
		"public_key":"ssh-ed25519 AAAA",
		"device_token_hash":"attacker_chosen_hash",
		"github_sync_enabled":true,
		"sync_status":"synced",
		"applied_version":99,
		"applied_hash":"evil_hash"
	}`

	// 1. Unauthenticated must fail 401
	reqUnauth := httptest.NewRequest(http.MethodPost, "/api/v1/devices/register", strings.NewReader(payload))
	wUnauth := httptest.NewRecorder()
	h.ServeHTTP(wUnauth, reqUnauth)
	if wUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated register=%d, want 401", wUnauth.Code)
	}

	// 1b. Legacy global HOMEAGENT_JOIN_TOKEN bearer must fail 401 when SessionManager is active
	reqLegacyBearer := httptest.NewRequest(http.MethodPost, "/api/v1/devices/register", strings.NewReader(payload))
	reqLegacyBearer.Header.Set("Authorization", "Bearer "+s.Token)
	wLegacyBearer := httptest.NewRecorder()
	h.ServeHTTP(wLegacyBearer, reqLegacyBearer)
	if wLegacyBearer.Code != http.StatusUnauthorized {
		t.Fatalf("legacy bearer register=%d, want 401: %s", wLegacyBearer.Code, wLegacyBearer.Body.String())
	}

	// 2. Viewer and Admin must fail 403
	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
	}{
		{"viewer", viewerCookie},
		{"admin", adminCookie},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/devices/register", strings.NewReader(payload))
		req.AddCookie(tc.cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s register=%d, want 403: %s", tc.name, w.Code, w.Body.String())
		}
	}

	// 3. Owner succeeds 200 and server scrubs sensitive/managed fields
	reqOwner := httptest.NewRequest(http.MethodPost, "/api/v1/devices/register", strings.NewReader(payload))
	reqOwner.AddCookie(ownerCookie)
	wOwner := httptest.NewRecorder()
	h.ServeHTTP(wOwner, reqOwner)
	if wOwner.Code != http.StatusOK {
		t.Fatalf("owner register=%d: %s", wOwner.Code, wOwner.Body.String())
	}
	saved, err := r.Get("rogue-dev")
	if err != nil {
		t.Fatal(err)
	}
	if saved.DeviceTokenHash != "" || saved.GitHubSyncEnabled || saved.SyncStatus != "" || saved.AppliedVersion != 0 || saved.AppliedHash != "" {
		t.Fatalf("register did not scrub managed fields: %+v", saved)
	}
}

func TestSecurityBatch1_PasswordResetOwnerOnly(t *testing.T) {
	s, sm, _, _, _ := setupTestServerWithAuth(t)
	h := s.Handler()

	ownerUser, _ := sm.GetUserByUsername("admin")
	adminUser, _ := sm.CreateUser("sec-admin", "Password123!", auth.RoleAdmin, ownerUser.ID)
	viewerUser, _ := sm.CreateUser("sec-viewer", "Password123!", auth.RoleViewer, ownerUser.ID)

	ownerCookie := sessionCookieFor(t, sm, "admin", "AdminPass123!")
	adminCookie := sessionCookieFor(t, sm, adminUser.Username, "Password123!")
	viewerCookie := sessionCookieFor(t, sm, viewerUser.Username, "Password123!")

	// Viewer and Admin cannot reset Owner's password or even their own via admin reset endpoint
	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
		target string
	}{
		{"viewer->owner", viewerCookie, ownerUser.ID},
		{"viewer->self", viewerCookie, viewerUser.ID},
		{"admin->owner", adminCookie, ownerUser.ID},
		{"admin->self", adminCookie, adminUser.ID},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/users/"+tc.target+"/password-reset", strings.NewReader(`{"new_password":"HackedPassword123!"}`))
		req.AddCookie(tc.cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s password-reset=%d, want 403: %s", tc.name, w.Code, w.Body.String())
		}
	}

	// Owner password remains unchanged
	if _, err := sm.AuthenticateUser("admin", "AdminPass123!"); err != nil {
		t.Fatalf("owner password was altered: %v", err)
	}

	// Owner can reset Viewer's password
	reqOwner := httptest.NewRequest(http.MethodPost, "/api/v1/users/"+viewerUser.ID+"/password-reset", strings.NewReader(`{"new_password":"OwnerResetPass123!"}`))
	reqOwner.AddCookie(ownerCookie)
	wOwner := httptest.NewRecorder()
	h.ServeHTTP(wOwner, reqOwner)
	if wOwner.Code != http.StatusOK {
		t.Fatalf("owner password-reset=%d: %s", wOwner.Code, wOwner.Body.String())
	}
	if _, err := sm.AuthenticateUser(viewerUser.Username, "OwnerResetPass123!"); err != nil {
		t.Fatalf("viewer new password failed auth: %v", err)
	}
}

func TestSecurityBatch1_FactsRejectsArgumentInjectionSSHUser(t *testing.T) {
	s, _, _, r, _ := setupTestServerWithAuth(t)
	devTok := "dev_facts_token"
	d := sampleDevice("dev-facts", "owner")
	d.SSHUser = "Administrator"
	d.DeviceTokenHash = auth.HashToken(devTok)
	if _, err := r.Save(d); err != nil {
		t.Fatal(err)
	}
	h := s.Handler()

	// Malicious ssh_user option injection -> 400
	reqBad := httptest.NewRequest(http.MethodPut, "/api/v1/devices/dev-facts/facts", strings.NewReader(`{"hostname":"win","os":"windows","arch":"amd64","ssh_user":"-oProxyCommand=id","ssh_port":22}`))
	reqBad.Header.Set("Authorization", "Bearer "+devTok)
	wBad := httptest.NewRecorder()
	h.ServeHTTP(wBad, reqBad)
	if wBad.Code != http.StatusBadRequest {
		t.Fatalf("malicious ssh_user status=%d, want 400: %s", wBad.Code, wBad.Body.String())
	}
	got, _ := r.Get("dev-facts")
	if got.SSHUser != "Administrator" {
		t.Fatalf("ssh_user changed to %q", got.SSHUser)
	}

	// Trailing $ machine account still ignored with 200
	reqMachine := httptest.NewRequest(http.MethodPut, "/api/v1/devices/dev-facts/facts", strings.NewReader(`{"hostname":"win","os":"windows","arch":"amd64","ssh_user":"HOST$","ssh_port":22}`))
	reqMachine.Header.Set("Authorization", "Bearer "+devTok)
	wMachine := httptest.NewRecorder()
	h.ServeHTTP(wMachine, reqMachine)
	if wMachine.Code != http.StatusOK {
		t.Fatalf("machine account status=%d, want 200", wMachine.Code)
	}
	got2, _ := r.Get("dev-facts")
	if got2.SSHUser != "Administrator" {
		t.Fatalf("machine account overwrote ssh_user to %q", got2.SSHUser)
	}
}

func TestSecurityBatch1_PatchDeviceGitHubSyncRequiresOwner(t *testing.T) {
	s, sm, _, r, _ := setupTestServerWithAuth(t)
	ownerUser, _ := sm.GetUserByUsername("admin")
	adminUser, _ := sm.CreateUser("gh-admin", "Password123!", auth.RoleAdmin, ownerUser.ID)
	ownerCookie := sessionCookieFor(t, sm, "admin", "AdminPass123!")
	adminCookie := sessionCookieFor(t, sm, adminUser.Username, "Password123!")

	d := sampleDevice("dev-gh-own", adminUser.ID)
	if _, err := r.Save(d); err != nil {
		t.Fatal(err)
	}
	h := s.Handler()

	// Admin toggling github_sync_enabled on own device -> 403
	reqBad := httptest.NewRequest(http.MethodPatch, "/api/v1/devices/dev-gh-own", strings.NewReader(`{"github_sync_enabled":true}`))
	reqBad.AddCookie(adminCookie)
	wBad := httptest.NewRecorder()
	h.ServeHTTP(wBad, reqBad)
	if wBad.Code != http.StatusForbidden {
		t.Fatalf("admin toggling github_sync_enabled=%d, want 403: %s", wBad.Code, wBad.Body.String())
	}
	got, _ := r.Get("dev-gh-own")
	if got.GitHubSyncEnabled {
		t.Fatal("github_sync_enabled should remain false")
	}

	// Admin updating alias on own device -> 200
	reqAlias := httptest.NewRequest(http.MethodPatch, "/api/v1/devices/dev-gh-own", strings.NewReader(`{"alias":"My Workstation"}`))
	reqAlias.AddCookie(adminCookie)
	wAlias := httptest.NewRecorder()
	h.ServeHTTP(wAlias, reqAlias)
	if wAlias.Code != http.StatusOK {
		t.Fatalf("admin updating alias=%d: %s", wAlias.Code, wAlias.Body.String())
	}

	// Owner toggling github_sync_enabled -> 200
	reqOwner := httptest.NewRequest(http.MethodPatch, "/api/v1/devices/dev-gh-own", strings.NewReader(`{"github_sync_enabled":true}`))
	reqOwner.AddCookie(ownerCookie)
	wOwner := httptest.NewRecorder()
	h.ServeHTTP(wOwner, reqOwner)
	if wOwner.Code != http.StatusOK {
		t.Fatalf("owner toggling github_sync_enabled=%d: %s", wOwner.Code, wOwner.Body.String())
	}
	got2, _ := r.Get("dev-gh-own")
	if !got2.GitHubSyncEnabled {
		t.Fatal("expected github_sync_enabled true after owner patch")
	}
}

func TestSecurityBatch1_NetworkStateAndIPv6Authorization(t *testing.T) {
	s, sm, _, r, _ := setupTestServerWithAuth(t)
	s.DeviceStateService = devicestate.NewService(nil)

	ownerUser, _ := sm.GetUserByUsername("admin")
	adminUser, _ := sm.CreateUser("net-admin", "Password123!", auth.RoleAdmin, ownerUser.ID)
	viewerUser, _ := sm.CreateUser("net-viewer", "Password123!", auth.RoleViewer, ownerUser.ID)
	ownerCookie := sessionCookieFor(t, sm, "admin", "AdminPass123!")
	adminCookie := sessionCookieFor(t, sm, adminUser.Username, "Password123!")
	viewerCookie := sessionCookieFor(t, sm, viewerUser.Username, "Password123!")

	tokOwnerDev := "dev_tok_owner"
	devOwner := sampleDevice("dev-net-owner", ownerUser.ID)
	devOwner.DeviceTokenHash = auth.HashToken(tokOwnerDev)
	devOther := sampleDevice("dev-net-other", ownerUser.ID)
	devOther.DeviceTokenHash = auth.HashToken("dev_tok_other")
	_, _ = r.Save(devOwner)
	_, _ = r.Save(devOther)

	_, _ = r.SetGrant(devOwner.ID, viewerUser.ID, device.GrantLevelRead, ownerUser.ID)
	_, _ = r.SetGrant(devOwner.ID, adminUser.ID, device.GrantLevelRead, ownerUser.ID)

	// Seed initial network state via device token
	h := s.Handler()
	initBody := `{"network_id":"home","revision":1,"ipv6_addresses":[{"address":"2001:db8:1::10"}]}`
	reqInit := httptest.NewRequest(http.MethodPut, "/api/v1/devices/"+devOwner.ID+"/network-state", strings.NewReader(initBody))
	reqInit.Header.Set("Authorization", "Bearer "+tokOwnerDev)
	wInit := httptest.NewRecorder()
	h.ServeHTTP(wInit, reqInit)
	if wInit.Code != http.StatusOK {
		t.Fatalf("device put network-state=%d: %s", wInit.Code, wInit.Body.String())
	}

	// Wrong device token -> 403
	reqWrongDev := httptest.NewRequest(http.MethodPut, "/api/v1/devices/"+devOther.ID+"/network-state", strings.NewReader(initBody))
	reqWrongDev.Header.Set("Authorization", "Bearer "+tokOwnerDev)
	wWrongDev := httptest.NewRecorder()
	h.ServeHTTP(wWrongDev, reqWrongDev)
	if wWrongDev.Code != http.StatusForbidden {
		t.Fatalf("cross-device token network-state=%d, want 403", wWrongDev.Code)
	}

	// Viewer with read grant: GET allowed (200), PUT denied (403)
	reqViewerGet := httptest.NewRequest(http.MethodGet, "/api/v1/devices/"+devOwner.ID+"/network-state", nil)
	reqViewerGet.AddCookie(viewerCookie)
	wViewerGet := httptest.NewRecorder()
	h.ServeHTTP(wViewerGet, reqViewerGet)
	if wViewerGet.Code != http.StatusOK {
		t.Fatalf("viewer get granted network-state=%d, want 200", wViewerGet.Code)
	}
	reqViewerPut := httptest.NewRequest(http.MethodPut, "/api/v1/devices/"+devOwner.ID+"/network-state", strings.NewReader(`{"network_id":"home","revision":2,"ipv6_addresses":[{"address":"2001:db8:1::99"}]}`))
	reqViewerPut.AddCookie(viewerCookie)
	wViewerPut := httptest.NewRecorder()
	h.ServeHTTP(wViewerPut, reqViewerPut)
	if wViewerPut.Code != http.StatusForbidden {
		t.Fatalf("viewer put network-state=%d, want 403", wViewerPut.Code)
	}

	// Admin with read grant on devOwner: PUT denied (403); ungranted devOther -> 404
	reqAdminPut := httptest.NewRequest(http.MethodPut, "/api/v1/devices/"+devOwner.ID+"/network-state", strings.NewReader(`{"network_id":"home","revision":2,"ipv6_addresses":[{"address":"2001:db8:1::99"}]}`))
	reqAdminPut.AddCookie(adminCookie)
	wAdminPut := httptest.NewRecorder()
	h.ServeHTTP(wAdminPut, reqAdminPut)
	if wAdminPut.Code != http.StatusForbidden {
		t.Fatalf("read-grant admin put network-state=%d, want 403", wAdminPut.Code)
	}

	for _, method := range []string{http.MethodGet, http.MethodPut} {
		path := "/api/v1/devices/" + devOther.ID + "/network-state"
		var body io.Reader
		if method == http.MethodPut {
			body = strings.NewReader(initBody)
		}
		req := httptest.NewRequest(method, path, body)
		req.AddCookie(adminCookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Fatalf("ungranted admin %s %s=%d, want 404", method, path, w.Code)
		}
	}
	reqAdminIPv6 := httptest.NewRequest(http.MethodGet, "/api/v1/devices/"+devOther.ID+"/ipv6", nil)
	reqAdminIPv6.RemoteAddr = "203.0.113.5:5000"
	reqAdminIPv6.AddCookie(adminCookie)
	wAdminIPv6 := httptest.NewRecorder()
	h.ServeHTTP(wAdminIPv6, reqAdminIPv6)
	if wAdminIPv6.Code != http.StatusNotFound {
		t.Fatalf("ungranted admin ipv6=%d, want 404", wAdminIPv6.Code)
	}

	// Owner PUT succeeds
	reqOwnerPut := httptest.NewRequest(http.MethodPut, "/api/v1/devices/"+devOwner.ID+"/network-state", strings.NewReader(`{"network_id":"home","revision":2,"ipv6_addresses":[{"address":"2001:db8:1::20"}]}`))
	reqOwnerPut.AddCookie(ownerCookie)
	wOwnerPut := httptest.NewRecorder()
	h.ServeHTTP(wOwnerPut, reqOwnerPut)
	if wOwnerPut.Code != http.StatusOK {
		t.Fatalf("owner put network-state=%d: %s", wOwnerPut.Code, wOwnerPut.Body.String())
	}
}

func TestSecurityBatch1_LoopbackProxyHeadersRequireAuth(t *testing.T) {
	s, _, _, r, _ := setupTestServerWithAuth(t)
	s.DeviceStateService = devicestate.NewService(nil)
	s.ServerIPv6Collector = servernetwork.NewCollector("en0", &staticServerIPv6Provider{
		addrs: []networkaddr.ReportedIPv6Address{{Address: "240e:390:1::100", Interface: "en0"}},
	})

	d := sampleDevice("dev-loopback", "owner")
	_, _ = r.Save(d)
	st, _, err := s.DeviceStateService.UpdateReportedAddresses(d.ID, "home", 1, time.Now().UTC(), []networkaddr.ReportedIPv6Address{{Address: "2001:db8:1::100"}})
	if err != nil {
		t.Fatal(err)
	}
	st.DesiredAddress = "2001:db8:1::100"
	if err := s.DeviceStateService.Save(*st); err != nil {
		t.Fatal(err)
	}
	s.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	h := s.Handler()

	proxyHeaders := []struct {
		name  string
		value string
	}{
		{"X-Forwarded-For", "203.0.113.10"},
		{"X-Real-IP", "203.0.113.10"},
		{"Forwarded", "for=203.0.113.10"},
		{"CF-Connecting-IP", "203.0.113.10"},
	}

	for _, path := range []string{"/api/v1/server/ipv6", "/api/v1/devices/" + d.ID + "/ipv6"} {
		// Direct loopback without proxy headers -> 200
		reqDirect := httptest.NewRequest(http.MethodGet, path, nil)
		reqDirect.RemoteAddr = "127.0.0.1:43210"
		wDirect := httptest.NewRecorder()
		h.ServeHTTP(wDirect, reqDirect)
		if wDirect.Code != http.StatusOK {
			t.Fatalf("direct loopback %s=%d, want 200: %s", path, wDirect.Code, wDirect.Body.String())
		}

		// Loopback with proxy forwarding headers -> 401
		for _, hdr := range proxyHeaders {
			reqProxy := httptest.NewRequest(http.MethodGet, path, nil)
			reqProxy.RemoteAddr = "127.0.0.1:43210"
			reqProxy.Header.Set(hdr.name, hdr.value)
			wProxy := httptest.NewRecorder()
			h.ServeHTTP(wProxy, reqProxy)
			if wProxy.Code != http.StatusUnauthorized {
				t.Fatalf("proxied loopback %s (%s) = %d, want 401", path, hdr.name, wProxy.Code)
			}
		}
	}
}

func TestSecurityBatch1_EnrollmentTokenExactAndOwnershipRevoke(t *testing.T) {
	s, sm, em, _, _ := setupTestServerWithAuth(t)
	ownerUser, _ := sm.GetUserByUsername("admin")
	adminUser, _ := sm.CreateUser("tok-admin", "Password123!", auth.RoleAdmin, ownerUser.ID)
	adminCookie := sessionCookieFor(t, sm, adminUser.Username, "Password123!")

	_, ownerTok, err := em.CreateClaimTokenForOwner(10*time.Minute, 1, "owner-tok", ownerUser.ID, ownerUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, adminTok, err := em.CreateClaimTokenForOwner(10*time.Minute, 1, "admin-tok", adminUser.ID, adminUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()

	// 1. Admin trying prefix "claim_" -> 404, both tokens survive
	reqPrefix := httptest.NewRequest(http.MethodDelete, "/api/v1/enrollment-tokens/claim_", nil)
	reqPrefix.AddCookie(adminCookie)
	wPrefix := httptest.NewRecorder()
	h.ServeHTTP(wPrefix, reqPrefix)
	if wPrefix.Code != http.StatusNotFound {
		t.Fatalf("admin prefix delete=%d, want 404", wPrefix.Code)
	}
	if len(em.ListActiveTokens()) != 2 {
		t.Fatalf("prefix delete must not revoke any token, left=%d", len(em.ListActiveTokens()))
	}

	// 2. Admin trying Owner's exact token ID -> 404, Owner's token survives
	reqOther := httptest.NewRequest(http.MethodDelete, "/api/v1/enrollment-tokens/"+ownerTok.ID, nil)
	reqOther.AddCookie(adminCookie)
	wOther := httptest.NewRecorder()
	h.ServeHTTP(wOther, reqOther)
	if wOther.Code != http.StatusNotFound {
		t.Fatalf("admin deleting owner token=%d, want 404", wOther.Code)
	}
	if len(em.ListActiveTokens()) != 2 {
		t.Fatalf("owner token was revoked by admin")
	}

	// 3. Admin deleting own exact token ID -> 204, only admin's token removed
	reqOwn := httptest.NewRequest(http.MethodDelete, "/api/v1/enrollment-tokens/"+adminTok.ID, nil)
	reqOwn.AddCookie(adminCookie)
	wOwn := httptest.NewRecorder()
	h.ServeHTTP(wOwn, reqOwn)
	if wOwn.Code != http.StatusNoContent {
		t.Fatalf("admin deleting own token=%d, want 204", wOwn.Code)
	}
	remaining := em.ListActiveTokens()
	if len(remaining) != 1 || remaining[0].ID != ownerTok.ID {
		t.Fatalf("unexpected remaining tokens: %+v", remaining)
	}
}
