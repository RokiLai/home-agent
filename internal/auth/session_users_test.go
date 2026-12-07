package auth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestExtractClientIPTrustsProxyOnlyFromLoopback(t *testing.T) {
	// 1. Direct non-loopback RemoteAddr must ignore spoofed XFF and X-Real-IP.
	reqDirect := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	reqDirect.RemoteAddr = "198.51.100.42:54321"
	reqDirect.Header.Set("X-Forwarded-For", "203.0.113.9")
	reqDirect.Header.Set("X-Real-IP", "203.0.113.10")
	if got := ExtractClientIP(reqDirect); got != "198.51.100.42" {
		t.Fatalf("ExtractClientIP on public RemoteAddr = %q, want 198.51.100.42", got)
	}

	// 2. Loopback proxy: picks right-most non-loopback XFF entry (resistant to spoofed left prefix).
	reqProxy := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	reqProxy.RemoteAddr = "127.0.0.1:43210"
	reqProxy.Header.Set("X-Forwarded-For", "192.0.2.1, 203.0.113.77, 127.0.0.1")
	if got := ExtractClientIP(reqProxy); got != "203.0.113.77" {
		t.Fatalf("ExtractClientIP on loopback XFF = %q, want 203.0.113.77", got)
	}

	// 3. IPv6 loopback proxy with X-Real-IP fallback.
	reqRealIP := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	reqRealIP.RemoteAddr = "[::1]:43210"
	reqRealIP.Header.Set("X-Real-IP", "2001:db8::9")
	if got := ExtractClientIP(reqRealIP); got != "2001:db8::9" {
		t.Fatalf("ExtractClientIP on ::1 X-Real-IP = %q, want 2001:db8::9", got)
	}

	// 4. Loopback proxy with invalid header falls back to loopback RemoteAddr.
	reqInvalidHdr := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	reqInvalidHdr.RemoteAddr = "127.0.0.1:43210"
	reqInvalidHdr.Header.Set("X-Forwarded-For", "not-an-ip")
	reqInvalidHdr.Header.Set("X-Real-IP", "also-bad")
	if got := ExtractClientIP(reqInvalidHdr); got != "127.0.0.1" {
		t.Fatalf("ExtractClientIP with invalid proxy headers = %q, want 127.0.0.1", got)
	}
}

type fakeUserBackend struct {
	mu      sync.Mutex
	users   map[string]*User
	failErr error
}

func newFakeUserBackend() *fakeUserBackend {
	return &fakeUserBackend{users: make(map[string]*User)}
}

func (f *fakeUserBackend) SaveUser(u *User) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failErr != nil {
		return f.failErr
	}
	cp := *u
	f.users[u.ID] = &cp
	return nil
}

func (f *fakeUserBackend) DeleteUser(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failErr != nil {
		return f.failErr
	}
	delete(f.users, id)
	return nil
}

func TestSessionManagerUserBackendSyncAndRollback(t *testing.T) {
	authPath := filepath.Join(t.TempDir(), "auth.json")
	backend := newFakeUserBackend()
	sm, err := NewSessionManager(authPath)
	if err != nil {
		t.Fatal(err)
	}
	sm.SetUserBackend(backend)

	created, err := sm.InitAdminBootstrap("admin", "AdminPass123!")
	if err != nil || !created {
		t.Fatalf("InitAdminBootstrap: created=%v err=%v", created, err)
	}
	owner, _ := sm.GetUserByUsername("admin")
	if backend.users[owner.ID] == nil {
		t.Fatal("bootstrapped owner was not saved to user backend")
	}

	u, err := sm.CreateUser("bob", "Password123!", RoleAdmin, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if backend.users[u.ID] == nil || backend.users[u.ID].Role != RoleAdmin {
		t.Fatalf("created user missing from backend: %+v", backend.users[u.ID])
	}

	tok, _, err := sm.CreateUserSession(u.ID, false)
	if err != nil {
		t.Fatal(err)
	}

	// Backend failure must roll back / block state mutations & session revocation.
	backend.failErr = errors.New("mysql write failed")
	if err := sm.UpdateUserPassword(u.ID, "Password123!", "NewPass123!"); err == nil {
		t.Fatal("expected password update error when backend fails")
	}
	if _, err := sm.ValidateSession(tok); err != nil {
		t.Fatalf("session must stay valid after failed backend write: %v", err)
	}
	if err := sm.UpdateUserRole(u.ID, RoleViewer); err == nil {
		t.Fatal("expected role update error when backend fails")
	}
	if err := sm.DisableUser(u.ID); err == nil {
		t.Fatal("expected disable error when backend fails")
	}
	if err := sm.DeleteUser(u.ID); err == nil {
		t.Fatal("expected delete error when backend fails")
	}
	backend.failErr = nil

	// Successful mutations sync to backend.
	if err := sm.UpdateUserRole(u.ID, RoleViewer); err != nil {
		t.Fatal(err)
	}
	if backend.users[u.ID].Role != RoleViewer {
		t.Fatalf("backend role = %s, want viewer", backend.users[u.ID].Role)
	}
	if err := sm.ResetUserPassword(u.ID, "ResetPass123!"); err != nil {
		t.Fatal(err)
	}
	if !CheckPassword(backend.users[u.ID].PasswordHash, "ResetPass123!") {
		t.Fatal("backend password hash not updated after ResetUserPassword")
	}
	if err := sm.DisableUser(u.ID); err != nil {
		t.Fatal(err)
	}
	if backend.users[u.ID].Status != UserStatusDisabled {
		t.Fatalf("backend status = %s, want disabled", backend.users[u.ID].Status)
	}
	if err := sm.EnableUser(u.ID); err != nil {
		t.Fatal(err)
	}
	if backend.users[u.ID].Status != UserStatusActive {
		t.Fatalf("backend status = %s, want active", backend.users[u.ID].Status)
	}

	// Restart simulation with ReplaceUsers pruning deleted user from auth.json mirror.
	sm2, err := NewSessionManager(authPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := sm.DeleteUser(u.ID); err != nil {
		t.Fatal(err)
	}
	if backend.users[u.ID] != nil {
		t.Fatal("deleted user remained in backend")
	}
	ownerOnly := []*User{owner}
	if err := sm2.ReplaceUsers(ownerOnly); err != nil {
		t.Fatal(err)
	}
	if _, err := sm2.GetUser(u.ID); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("stale user not pruned by ReplaceUsers: %v", err)
	}
}

func TestSessionManagerExportUsersPreservesHashAndReturnsIndependentCopies(t *testing.T) {
	restore := SetBcryptCostForTest(4)
	defer restore()

	sm, err := NewSessionManager(filepath.Join(t.TempDir(), "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	created, err := sm.InitAdminBootstrap("owner", "OwnerPass123!")
	if err != nil || !created {
		t.Fatalf("InitAdminBootstrap created=%v err=%v", created, err)
	}
	u, err := sm.AuthenticateUser("owner", "OwnerPass123!")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := sm.CreateUserSession(u.ID, false); err != nil {
		t.Fatal(err)
	}

	listed := sm.ListUsers()
	if len(listed) != 1 || listed[0].PasswordHash != "" {
		t.Fatalf("ListUsers must strip PasswordHash, got %+v", listed)
	}

	exported := sm.ExportUsers()
	if len(exported) != 1 || exported[0].PasswordHash == "" {
		t.Fatalf("ExportUsers must preserve PasswordHash, got %+v", exported)
	}
	if !CheckPassword(exported[0].PasswordHash, "OwnerPass123!") {
		t.Fatal("exported PasswordHash does not validate original password")
	}

	// Mutating exported copy must not mutate internal state.
	exported[0].PasswordHash = "tampered"
	if exported[0].LastLoginAt == nil {
		t.Fatal("expected LastLoginAt to be populated after CreateUserSession")
	}
	*exported[0].LastLoginAt = time.Unix(0, 0).UTC()
	exportedAgain := sm.ExportUsers()
	if !CheckPassword(exportedAgain[0].PasswordHash, "OwnerPass123!") {
		t.Fatal("mutating ExportUsers copy affected SessionManager state")
	}
	if exportedAgain[0].LastLoginAt == nil || exportedAgain[0].LastLoginAt.Equal(time.Unix(0, 0).UTC()) {
		t.Fatalf("mutating ExportUsers LastLoginAt affected SessionManager state: %+v", exportedAgain[0].LastLoginAt)
	}
}

func TestLoadEnrollmentManagerReadOnlyDoesNotRewriteLegacyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "enrollment.json")
	raw := []byte(`{"tokens":{"expired-hash":{"id":"tok-old","token_hash":"expired-hash","expires_at":"2020-01-01T00:00:00Z","max_uses":1,"remaining_uses":1}}}`)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}

	em, err := LoadEnrollmentManagerReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(em.ExportActiveTokens()) != 0 {
		t.Fatalf("expected expired token cleaned in memory, got %d", len(em.ExportActiveTokens()))
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(raw) {
		t.Fatalf("LoadEnrollmentManagerReadOnly modified legacy file on disk: %q", after)
	}
}
