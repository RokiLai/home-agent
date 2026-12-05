package auth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func init() {
	SetBcryptCostForTest(bcrypt.MinCost)
}

func TestDefaultBcryptCostProductionContract(t *testing.T) {
	if DefaultBcryptCost != 12 {
		t.Fatalf("DefaultBcryptCost must be 12 for production security, got %d", DefaultBcryptCost)
	}
	// 验证以生产标准代价 12 生成的哈希能够被 CheckPassword 成功识别并匹配
	pass := "ProdContractPass123!"
	bytes, err := bcrypt.GenerateFromPassword([]byte(pass), DefaultBcryptCost)
	if err != nil {
		t.Fatalf("GenerateFromPassword with DefaultBcryptCost failed: %v", err)
	}
	if !CheckPassword(string(bytes), pass) {
		t.Fatal("CheckPassword failed on hash generated with DefaultBcryptCost")
	}
	if CheckPassword(string(bytes), "WrongPass!") {
		t.Fatal("CheckPassword matched incorrect password on DefaultBcryptCost hash")
	}
}

type mockAuthorizer struct {
	tokens map[string]string // token -> deviceID
}

func (m *mockAuthorizer) AuthorizeDevice(rawToken, deviceID string) error {
	expectedID, ok := m.tokens[rawToken]
	if !ok {
		return ErrDeviceNotFound
	}
	if expectedID != deviceID {
		return ErrDeviceMismatch
	}
	return nil
}

func TestHashAndCompare(t *testing.T) {
	token := "my-secret-token"
	h1 := HashToken(token)
	h2 := HashToken(token)
	if h1 != h2 {
		t.Fatalf("hashes should be deterministic: %s != %s", h1, h2)
	}
	if !SecureCompareHash(h1, h2) {
		t.Fatal("SecureCompareHash should return true")
	}

	pass := "StrongAdminPass123!"
	pHash, err := HashPassword(pass)
	if err != nil {
		t.Fatalf("HashPassword failed: %v", err)
	}
	if !CheckPassword(pHash, pass) {
		t.Fatal("CheckPassword should return true for correct password")
	}
	if CheckPassword(pHash, "wrongpass") {
		t.Fatal("CheckPassword should return false for incorrect password")
	}
}

func TestSessionManager(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "auth_test.json")

	sm, err := NewSessionManager(storePath)
	if err != nil {
		t.Fatalf("NewSessionManager: %v", err)
	}

	// 1. Initial Bootstrap
	created, err := sm.InitAdminBootstrap("admin", "first-password")
	if err != nil || !created {
		t.Fatalf("InitAdminBootstrap expected true: %v", err)
	}

	// 2. Second Bootstrap must not overwrite
	created2, err := sm.InitAdminBootstrap("admin", "second-password")
	if err != nil || created2 {
		t.Fatalf("Second bootstrap must not overwrite existing password")
	}
	if err := sm.AuthenticateAdmin("admin", "first-password"); err != nil {
		t.Fatalf("Original password must still work: %v", err)
	}
	if err := sm.AuthenticateAdmin("admin", "second-password"); err == nil {
		t.Fatal("New password from second bootstrap should have been ignored")
	}

	// 3. Create Session (Remember Me = true)
	rawToken, sess, err := sm.CreateSession("admin", "admin", true)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if sess.Username != "admin" || !sess.RememberMe {
		t.Fatalf("Unexpected session data: %+v", sess)
	}

	// 4. Validate Session
	validated, err := sm.ValidateSession(rawToken)
	if err != nil || validated.Username != "admin" {
		t.Fatalf("ValidateSession: %v", err)
	}

	// 5. Reload from persistence
	sm2, err := NewSessionManager(storePath)
	if err != nil {
		t.Fatalf("Reload SessionManager: %v", err)
	}
	validated2, err := sm2.ValidateSession(rawToken)
	if err != nil || validated2.Username != "admin" {
		t.Fatalf("ValidateSession after reload: %v", err)
	}

	// 6. Revoke Session
	if err := sm2.RevokeSession(rawToken); err != nil {
		t.Fatalf("RevokeSession: %v", err)
	}
	if _, err := sm2.ValidateSession(rawToken); err == nil {
		t.Fatal("Revoked session must not validate")
	}
}

func TestEnrollmentManager_AtomicConsume(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "enrollment_test.json")

	em, err := NewEnrollmentManager(storePath)
	if err != nil {
		t.Fatalf("NewEnrollmentManager: %v", err)
	}

	rawToken, tokenInfo, err := em.CreateClaimToken(15*time.Minute, 1, "test-device")
	if err != nil {
		t.Fatalf("CreateClaimToken: %v", err)
	}
	if tokenInfo.RemainingUses != 1 {
		t.Fatalf("Expected RemainingUses=1, got %d", tokenInfo.RemainingUses)
	}

	// 并发双花测试：20 个并发请求抢占同一个 max_uses=1 的 Claim Token
	concurrency := 20
	var wg sync.WaitGroup
	var successCount int32
	var failCount int32

	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := em.ConsumeClaimToken(rawToken)
			if err == nil {
				atomic.AddInt32(&successCount, 1)
			} else {
				atomic.AddInt32(&failCount, 1)
			}
		}()
	}
	wg.Wait()

	if successCount != 1 {
		t.Fatalf("Expected exactly 1 successful claim, got %d", successCount)
	}
	if failCount != int32(concurrency-1) {
		t.Fatalf("Expected %d failed claims, got %d", concurrency-1, failCount)
	}

	// 再次消费必定失败
	if _, err := em.ConsumeClaimToken(rawToken); err == nil {
		t.Fatal("Consuming consumed token must return error")
	}
}

func TestEnrollmentManager_TTL(t *testing.T) {
	em, _ := NewEnrollmentManager("")
	rawToken, _, err := em.CreateClaimToken(10*time.Millisecond, 2, "short-lived")
	if err != nil {
		t.Fatalf("CreateClaimToken: %v", err)
	}

	time.Sleep(20 * time.Millisecond)
	if _, err := em.ConsumeClaimToken(rawToken); err == nil {
		t.Fatal("Expired token must fail to consume")
	}
}

func TestRateLimiter(t *testing.T) {
	rl := NewRateLimiter(3, 100*time.Millisecond)
	ip := "192.168.1.100"

	// 2 failures -> not locked
	rl.RecordFailure(ip)
	rl.RecordFailure(ip)
	if locked, _ := rl.IsLocked(ip); locked {
		t.Fatal("Should not be locked after 2 failures")
	}

	// 3rd failure -> locked
	locked, dur := rl.RecordFailure(ip)
	if !locked || dur <= 0 {
		t.Fatal("Should be locked on 3rd failure")
	}
	if isLocked, _ := rl.IsLocked(ip); !isLocked {
		t.Fatal("IsLocked should return true")
	}

	// Wait for unlock
	time.Sleep(120 * time.Millisecond)
	if isLocked, _ := rl.IsLocked(ip); isLocked {
		t.Fatal("Should be unlocked after duration")
	}

	// Record success resets
	rl.RecordFailure(ip)
	rl.RecordSuccess(ip)
	rl.RecordFailure(ip)
	if isLocked, _ := rl.IsLocked(ip); isLocked {
		t.Fatal("Failures count should have been reset by success")
	}
}

func TestRequireAdminMiddleware(t *testing.T) {
	sm, _ := NewSessionManager("")
	_, _ = sm.InitAdminBootstrap("admin", "secret")
	rawToken, _, _ := sm.CreateSession("admin", "admin", false)

	handler := RequireAdmin(sm)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess := GetSessionFromContext(r.Context())
		if sess == nil || sess.Username != "admin" {
			t.Fatal("Session missing in context")
		}
		w.WriteHeader(http.StatusOK)
	}))

	// 1. 无 Cookie -> 401
	req1 := httptest.NewRequest("GET", "/api/v1/devices", nil)
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusUnauthorized {
		t.Fatalf("Expected 401, got %d", rec1.Code)
	}

	// 2. 带有效 Cookie -> 200
	req2 := httptest.NewRequest("GET", "/api/v1/devices", nil)
	req2.AddCookie(&http.Cookie{Name: SessionCookieName, Value: rawToken})
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d", rec2.Code)
	}

	// 3. 作废后 -> 401
	_ = sm.RevokeSession(rawToken)
	req3 := httptest.NewRequest("GET", "/api/v1/devices", nil)
	req3.AddCookie(&http.Cookie{Name: SessionCookieName, Value: rawToken})
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusUnauthorized {
		t.Fatalf("Expected 401 after revocation, got %d", rec3.Code)
	}
}

func TestRequireDeviceMiddleware_IDORProtection(t *testing.T) {
	mockAuth := &mockAuthorizer{
		tokens: map[string]string{
			"dev_token_A": "device-A",
			"dev_token_B": "device-B",
		},
	}

	handler := RequireDevice(mockAuth)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// 1. Device A 访问自身资源 -> 200 OK
	reqA := httptest.NewRequest("GET", "/api/v1/devices/device-A/events", nil)
	reqA.SetPathValue("id", "device-A")
	reqA.Header.Set("Authorization", "Bearer dev_token_A")
	recA := httptest.NewRecorder()
	handler.ServeHTTP(recA, reqA)
	if recA.Code != http.StatusOK {
		t.Fatalf("Expected 200 for Device A accessing Device A, got %d", recA.Code)
	}

	// 2. Device A 访问 Device B 资源 -> 403 Forbidden (IDOR 防护)
	reqCross := httptest.NewRequest("GET", "/api/v1/devices/device-B/events", nil)
	reqCross.SetPathValue("id", "device-B")
	reqCross.Header.Set("Authorization", "Bearer dev_token_A")
	recCross := httptest.NewRecorder()
	handler.ServeHTTP(recCross, reqCross)
	if recCross.Code != http.StatusForbidden {
		t.Fatalf("Expected 403 Forbidden for IDOR attempt, got %d", recCross.Code)
	}

	// 3. 无效 Token -> 401 Unauthorized
	reqInvalid := httptest.NewRequest("GET", "/api/v1/devices/device-A/events", nil)
	reqInvalid.SetPathValue("id", "device-A")
	reqInvalid.Header.Set("Authorization", "Bearer dev_token_invalid")
	recInvalid := httptest.NewRecorder()
	handler.ServeHTTP(recInvalid, reqInvalid)
	if recInvalid.Code != http.StatusUnauthorized {
		t.Fatalf("Expected 401 for invalid device token, got %d", recInvalid.Code)
	}
}

func TestUpdateAdminPassword(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "auth_update_pass.json")

	sm, err := NewSessionManager(storePath)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Initial admin
	_, err = sm.InitAdminBootstrap("admin", "OldPassword123")
	if err != nil {
		t.Fatal(err)
	}

	// 2. Fail with wrong old password
	if err := sm.UpdateAdminPassword("admin", "WrongOldPassword", "NewPassword123"); err == nil {
		t.Fatal("expected error on wrong old password")
	}

	// 3. Fail with short new password
	if err := sm.UpdateAdminPassword("admin", "OldPassword123", "123"); err == nil {
		t.Fatal("expected error on short new password")
	}

	// 4. Success
	if err := sm.UpdateAdminPassword("admin", "OldPassword123", "NewPassword123"); err != nil {
		t.Fatalf("UpdateAdminPassword failed: %v", err)
	}

	// 5. Verify old password no longer works
	if err := sm.AuthenticateAdmin("admin", "OldPassword123"); err == nil {
		t.Fatal("old password should no longer work")
	}

	// 6. Verify new password works
	if err := sm.AuthenticateAdmin("admin", "NewPassword123"); err != nil {
		t.Fatalf("new password should work: %v", err)
	}

	// 7. Verify persistence after reload
	sm2, err := NewSessionManager(storePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := sm2.AuthenticateAdmin("admin", "NewPassword123"); err != nil {
		t.Fatalf("reloaded session manager should accept new password: %v", err)
	}
}

func TestRequirePermissionMiddleware(t *testing.T) {
	sm, _ := NewSessionManager("")
	_, _ = sm.InitAdminBootstrap("boss", "BossPassword123")
	owner, _ := sm.GetUserByUsername("boss")
	adminUser, _ := sm.CreateUser("sub_admin", "AdminPass123", RoleAdmin, owner.ID)

	resolver := &mockDeviceScopeResolver{
		devices: map[string]bool{"dev-1": true, "dev-secret": true},
		owners:  map[string]string{"dev-1": adminUser.ID, "dev-secret": "other-user"},
		grants:  map[string]map[string]GrantType{},
	}
	authorizer := NewAuthorizer(resolver)

	handler := RequirePermission(sm, authorizer, PermDevicesShutdown, ResolveDeviceFromPath)(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			actor := GetActorFromContext(r.Context())
			if actor == nil || actor.UserID == "" {
				t.Fatal("Actor missing from context")
			}
			w.WriteHeader(http.StatusOK)
		}),
	)

	adminToken, _, _ := sm.CreateUserSession(adminUser.ID, false)

	// 1. 无 Token -> 401
	req1 := httptest.NewRequest("POST", "/api/v1/devices/dev-1/shutdown", nil)
	req1.SetPathValue("id", "dev-1")
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusUnauthorized {
		t.Fatalf("Expected 401 without token, got %d", rec1.Code)
	}

	// 2. Admin 操作自己拥有的 dev-1 -> 200 OK
	req2 := httptest.NewRequest("POST", "/api/v1/devices/dev-1/shutdown", nil)
	req2.SetPathValue("id", "dev-1")
	req2.AddCookie(&http.Cookie{Name: SessionCookieName, Value: adminToken})
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("Expected 200 for admin operating owned device, got %d", rec2.Code)
	}

	// 3. Admin 尝试操作 dev-secret（未授权）-> 404 Not Found (IDOR 保护)
	req3 := httptest.NewRequest("POST", "/api/v1/devices/dev-secret/shutdown", nil)
	req3.SetPathValue("id", "dev-secret")
	req3.AddCookie(&http.Cookie{Name: SessionCookieName, Value: adminToken})
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusNotFound {
		t.Fatalf("Expected 404 for IDOR attempt on dev-secret, got %d", rec3.Code)
	}
}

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
