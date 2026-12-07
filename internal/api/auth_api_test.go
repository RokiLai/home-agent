package api

import (
	"context"
	"encoding/json"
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
	"homeagent/internal/registry"
	"homeagent/internal/store"
	"homeagent/internal/store/filestore"
)

func setupTestServerWithAuth(t *testing.T) (*Server, *auth.SessionManager, *auth.EnrollmentManager, *registry.Registry, *broker.Broker) {
	dir := t.TempDir()
	r, err := registry.Open(filepath.Join(dir, "devices.json"))
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	b := broker.New()
	sm, err := auth.NewSessionManager(filepath.Join(dir, "auth.json"))
	if err != nil {
		t.Fatalf("open session manager: %v", err)
	}
	_, _ = sm.InitAdminBootstrap("admin", "AdminPass123!")

	em, err := auth.NewEnrollmentManager(filepath.Join(dir, "enrollment.json"))
	if err != nil {
		t.Fatalf("open enrollment manager: %v", err)
	}

	rl := auth.NewRateLimiter(5, 15*time.Minute)

	s := &Server{
		Registry:          r,
		Broker:            b,
		SessionManager:    sm,
		EnrollmentManager: em,
		AuditLogger:       auth.NewMemoryAuditLogger(500),
		RateLimiter:       rl,
		AdminPublicKey:    "ssh-ed25519 ADMIN_KEY",
		Token:             "legacy_secret_key",
		Log:               slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	return s, sm, em, r, b
}

func TestClaimInvalidRequestDoesNotConsumeClaimToken(t *testing.T) {
	server, _, enrollment, _, _ := setupTestServerWithAuth(t)
	rawToken, _, err := enrollment.CreateClaimTokenForOwner(time.Minute, 1, "retry", "owner", "owner")
	if err != nil {
		t.Fatal(err)
	}
	handler := server.Handler()
	badRequest := httptest.NewRequest(http.MethodPost, "/api/v1/devices/claim", strings.NewReader("{"))
	badRequest.Header.Set("Authorization", "Bearer "+rawToken)
	badResponse := httptest.NewRecorder()
	handler.ServeHTTP(badResponse, badRequest)
	if badResponse.Code != http.StatusBadRequest {
		t.Fatalf("invalid request status=%d body=%s", badResponse.Code, badResponse.Body.String())
	}
	validBody := `{"hostname":"host","os":"linux","arch":"amd64","ssh_user":"root","ssh_port":22,"public_key":"ssh-ed25519 AAAA"}`
	validRequest := httptest.NewRequest(http.MethodPost, "/api/v1/devices/claim", strings.NewReader(validBody))
	validRequest.Header.Set("Authorization", "Bearer "+rawToken)
	validResponse := httptest.NewRecorder()
	handler.ServeHTTP(validResponse, validRequest)
	if validResponse.Code != http.StatusOK {
		t.Fatalf("valid retry status=%d body=%s", validResponse.Code, validResponse.Body.String())
	}
}

func TestAdminAuthFlow_LoginMeLogout(t *testing.T) {
	s, _, _, _, _ := setupTestServerWithAuth(t)
	h := s.Handler()

	// 1. 错误密码登录 -> 401
	badLoginBody := `{"username":"admin","password":"wrongpassword"}`
	req := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(badLoginBody))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on wrong password, got %d", w.Code)
	}

	// 2. 正确密码登录 -> 200 OK 并下发 HttpOnly Cookie
	goodLoginBody := `{"username":"admin","password":"AdminPass123!","remember_me":true}`
	req = httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(goodLoginBody))
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 on correct login, got %d: %s", w.Code, w.Body.String())
	}

	// 验证 Cookie 设置
	cookies := w.Result().Cookies()
	var sessionCookie *http.Cookie
	for _, c := range cookies {
		if c.Name == auth.SessionCookieName {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil || sessionCookie.Value == "" {
		t.Fatal("expected homeagent_session cookie to be set")
	}
	if !sessionCookie.HttpOnly {
		t.Fatal("session cookie must have HttpOnly set")
	}

	// 3. 用户列表返回本次成功登录写入的最后登录时间。
	req = httptest.NewRequest("GET", "/api/v1/users", nil)
	req.AddCookie(sessionCookie)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /users expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var usersResponse struct {
		Users []auth.User `json:"users"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &usersResponse); err != nil {
		t.Fatalf("decode users response: %v", err)
	}
	if len(usersResponse.Users) != 1 || usersResponse.Users[0].LastLoginAt == nil {
		t.Fatalf("users response last_login_at = %+v, want non-null timestamp", usersResponse.Users)
	}

	// 4. 携带 Cookie 访问 /api/v1/auth/me -> 200 OK
	req = httptest.NewRequest("GET", "/api/v1/auth/me", nil)
	req.AddCookie(sessionCookie)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /auth/me expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var meResp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &meResp)
	if meResp["authenticated"] != true || meResp["username"] != "admin" {
		t.Fatalf("unexpected /auth/me payload: %v", meResp)
	}

	// 4. 访问管理员受保护接口 /api/v1/devices -> 200 OK
	req = httptest.NewRequest("GET", "/api/v1/devices", nil)
	req.AddCookie(sessionCookie)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /devices with session cookie expected 200, got %d", w.Code)
	}

	// 5. 无 Cookie 访问受保护接口 -> 401 Unauthorized
	req = httptest.NewRequest("GET", "/api/v1/devices", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("GET /devices without cookie expected 401, got %d", w.Code)
	}

	// 6. 调用 Logout -> 200 OK 并清除 Cookie
	req = httptest.NewRequest("POST", "/api/v1/auth/logout", nil)
	req.AddCookie(sessionCookie)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /auth/logout expected 200, got %d", w.Code)
	}

	// 7. 再次携带旧 Cookie 访问 -> 401 Unauthorized (服务端已 Revoke)
	req = httptest.NewRequest("GET", "/api/v1/devices", nil)
	req.AddCookie(sessionCookie)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("GET /devices with revoked cookie expected 401, got %d", w.Code)
	}
}

func TestEnrollmentTokensAndClaimFlow(t *testing.T) {
	s, sm, em, r, _ := setupTestServerWithAuth(t)
	h := s.Handler()

	rawSessionToken, _, _ := sm.CreateSession("admin", "admin", false)
	sessCookie := &http.Cookie{Name: auth.SessionCookieName, Value: rawSessionToken}

	// 1. 创建 Claim Token
	createReq := `{"ttl_seconds":600,"max_uses":1,"description":"Test MacBook Pro"}`
	req := httptest.NewRequest("POST", "/api/v1/enrollment-tokens", strings.NewReader(createReq))
	req.AddCookie(sessCookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201 on token creation, got %d: %s", w.Code, w.Body.String())
	}

	var tokenResp struct {
		Token         string `json:"token"`
		RemainingUses int    `json:"remaining_uses"`
		Description   string `json:"description"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &tokenResp); err != nil || tokenResp.Token == "" {
		t.Fatalf("invalid token response: %v", tokenResp)
	}
	claimToken := tokenResp.Token

	// 2. 列出活跃 Claim Tokens
	req = httptest.NewRequest("GET", "/api/v1/enrollment-tokens", nil)
	req.AddCookie(sessCookie)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 on list tokens, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "Test MacBook Pro") {
		t.Fatalf("expected active token in list: %s", w.Body.String())
	}

	// 3. 设备端使用 Claim Token 执行认领 (POST /api/v1/devices/claim)
	claimBody := `{
		"device": {
			"hostname": "macbook-pro",
			"os": "darwin",
			"arch": "arm64",
			"ssh_user": "exampleuser",
			"ssh_port": 22,
			"public_key": "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIClientPublicKey...",
			"mac": "3c:22:fb:11:22:33",
			"addresses": ["192.168.1.100"]
		}
	}`
	req = httptest.NewRequest("POST", "/api/v1/devices/claim", strings.NewReader(claimBody))
	req.Header.Set("Authorization", "Bearer "+claimToken)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 on claim, got %d: %s", w.Code, w.Body.String())
	}

	var claimResult struct {
		Success     bool   `json:"success"`
		DeviceID    string `json:"device_id"`
		DeviceToken string `json:"device_token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &claimResult); err != nil || !claimResult.Success {
		t.Fatalf("invalid claim result: %v", claimResult)
	}
	if claimResult.DeviceID == "" || claimResult.DeviceToken == "" {
		t.Fatalf("expected device_id and device_token returned, got %+v", claimResult)
	}

	// 4. 第二次使用同一个 Claim Token (max_uses=1) 认领 -> 401 Unauthorized
	req = httptest.NewRequest("POST", "/api/v1/devices/claim", strings.NewReader(claimBody))
	req.Header.Set("Authorization", "Bearer "+claimToken)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on reused claim token, got %d", w.Code)
	}

	// 5. 校验设备在服务端注册表中的存储：保存的是 SHA-256 哈希而不是明文
	savedDev, err := r.Get(claimResult.DeviceID)
	if err != nil {
		t.Fatalf("device not found in registry: %v", err)
	}
	if savedDev.DeviceTokenHash == "" || savedDev.DeviceTokenHash == claimResult.DeviceToken {
		t.Fatalf("expected device token hash stored, got: %s", savedDev.DeviceTokenHash)
	}
	if savedDev.DeviceTokenHash != auth.HashToken(claimResult.DeviceToken) {
		t.Fatalf("hash mismatch: expected %s, got %s", auth.HashToken(claimResult.DeviceToken), savedDev.DeviceTokenHash)
	}

	// 6. 设备使用分配的 DeviceToken 建立 SSE 订阅与发送 ACK
	req = httptest.NewRequest("POST", "/api/v1/devices/"+claimResult.DeviceID+"/ack", strings.NewReader(`{"status":"synced"}`))
	req.Header.Set("Authorization", "Bearer "+claimResult.DeviceToken)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 on device ack, got %d: %s", w.Code, w.Body.String())
	}

	// 7. 防越权 (IDOR) 验证：设备使用自身 Token 试图访问其他设备 ID 的资源 -> 403 Forbidden
	dev2 := savedDev
	dev2.ID = "other-device-2"
	dev2.DeviceTokenHash = auth.HashToken("other_token_222")
	_, _ = r.Save(dev2)

	reqCross2 := httptest.NewRequest("POST", "/api/v1/devices/other-device-2/ack", strings.NewReader(`{"status":"synced"}`))
	reqCross2.Header.Set("Authorization", "Bearer "+claimResult.DeviceToken)
	wCross2 := httptest.NewRecorder()
	h.ServeHTTP(wCross2, reqCross2)
	if wCross2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for cross-device IDOR attempt, got %d: %s", wCross2.Code, wCross2.Body.String())
	}

	// 8. 手动作废 Claim Token API
	rawToken2, tokenInfo2, _ := em.CreateClaimToken(10*time.Minute, 1, "Token to delete")
	reqDel := httptest.NewRequest("DELETE", "/api/v1/enrollment-tokens/"+tokenInfo2.ID, nil)
	reqDel.AddCookie(sessCookie)
	wDel := httptest.NewRecorder()
	h.ServeHTTP(wDel, reqDel)
	if wDel.Code != http.StatusNoContent {
		t.Fatalf("expected 204 on delete enrollment token, got %d", wDel.Code)
	}

	// 作废后无法认领
	reqClaim2 := httptest.NewRequest("POST", "/api/v1/devices/claim", strings.NewReader(claimBody))
	reqClaim2.Header.Set("Authorization", "Bearer "+rawToken2)
	wClaim2 := httptest.NewRecorder()
	h.ServeHTTP(wClaim2, reqClaim2)
	if wClaim2.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on revoked token claim, got %d", wClaim2.Code)
	}
}

func TestLegacyJoinTokenMigration(t *testing.T) {
	s, _, _, _, _ := setupTestServerWithAuth(t)
	h := s.Handler()

	// 1. 旧版 HOMEAGENT_JOIN_TOKEN 严禁访问 Admin API
	reqAdmin := httptest.NewRequest("GET", "/api/v1/devices", nil)
	reqAdmin.Header.Set("Authorization", "Bearer legacy_secret_key")
	wAdmin := httptest.NewRecorder()
	h.ServeHTTP(wAdmin, reqAdmin)
	if wAdmin.Code != http.StatusUnauthorized {
		t.Fatalf("legacy token must NOT have admin access, got %d", wAdmin.Code)
	}

	// 2. 旧版 HOMEAGENT_JOIN_TOKEN 允许用于 /devices/claim 换取独立 Device Token
	claimBody := `{
		"hostname": "legacy-device",
		"os": "linux",
		"arch": "amd64",
		"ssh_user": "ubuntu",
		"ssh_port": 22,
		"public_key": "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILegacyDeviceKey..."
	}`
	reqClaim := httptest.NewRequest("POST", "/api/v1/devices/claim", strings.NewReader(claimBody))
	reqClaim.Header.Set("Authorization", "Bearer legacy_secret_key")
	wClaim := httptest.NewRecorder()
	h.ServeHTTP(wClaim, reqClaim)
	if wClaim.Code != http.StatusOK {
		t.Fatalf("expected 200 for legacy claim migration, got %d: %s", wClaim.Code, wClaim.Body.String())
	}

	var res struct {
		Success     bool   `json:"success"`
		DeviceID    string `json:"device_id"`
		DeviceToken string `json:"device_token"`
	}
	_ = json.Unmarshal(wClaim.Body.Bytes(), &res)
	if !res.Success || res.DeviceID == "" || res.DeviceToken == "" {
		t.Fatalf("unexpected migration claim result: %+v", res)
	}

	// 3. 换取后的专属 Device Token 可以正常使用
	reqAck := httptest.NewRequest("POST", "/api/v1/devices/"+res.DeviceID+"/ack", strings.NewReader(`{}`))
	reqAck.Header.Set("Authorization", "Bearer "+res.DeviceToken)
	wAck := httptest.NewRecorder()
	h.ServeHTTP(wAck, reqAck)
	if wAck.Code != http.StatusOK {
		t.Fatalf("expected 200 on device ack with migrated token, got %d: %s", wAck.Code, wAck.Body.String())
	}
}

func TestLegacyJoinTokenMigrationWithControlPlane(t *testing.T) {
	dir := t.TempDir()
	cpRepo, err := filestore.OpenControlPlane(filepath.Join(dir, "control-plane.json"))
	if err != nil {
		t.Fatalf("open control plane repo: %v", err)
	}
	cp := store.NewControlPlaneService(cpRepo)

	s, _, _, r, _ := setupTestServerWithAuth(t)
	s.ControlPlane = cp
	r.AttachControlPlane(cp, nil, nil)
	h := s.Handler()

	claimBody := `{
		"hostname": "cp-legacy-device",
		"os": "linux",
		"arch": "amd64",
		"ssh_user": "ubuntu",
		"ssh_port": 22,
		"public_key": "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILegacyDeviceKeyCP"
	}`

	// Wrong bearer must still be rejected with 401 when ControlPlane is enabled.
	reqBad := httptest.NewRequest(http.MethodPost, "/api/v1/devices/claim", strings.NewReader(claimBody))
	reqBad.Header.Set("Authorization", "Bearer wrong_token")
	wBad := httptest.NewRecorder()
	h.ServeHTTP(wBad, reqBad)
	if wBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong token under ControlPlane, got %d: %s", wBad.Code, wBad.Body.String())
	}

	// Legacy HOMEAGENT_JOIN_TOKEN must still be rejected by Admin / legacy register APIs under ControlPlane.
	for _, target := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/v1/devices", ""},
		{http.MethodPost, "/api/v1/devices/register", `{"hostname":"x","os":"linux","arch":"amd64","ssh_user":"root","ssh_port":22,"public_key":"ssh-ed25519 AAAA"}`},
	} {
		req := httptest.NewRequest(target.method, target.path, strings.NewReader(target.body))
		req.Header.Set("Authorization", "Bearer legacy_secret_key")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s with legacy join token = %d, want 401", target.method, target.path, w.Code)
		}
	}

	// Legacy HOMEAGENT_JOIN_TOKEN migrates cleanly via POST /api/v1/devices/claim even when ControlPlane is active.
	reqClaim := httptest.NewRequest(http.MethodPost, "/api/v1/devices/claim", strings.NewReader(claimBody))
	reqClaim.Header.Set("Authorization", "Bearer legacy_secret_key")
	wClaim := httptest.NewRecorder()
	h.ServeHTTP(wClaim, reqClaim)
	if wClaim.Code != http.StatusOK {
		t.Fatalf("expected 200 for ControlPlane legacy claim migration, got %d: %s", wClaim.Code, wClaim.Body.String())
	}

	var res struct {
		Success        bool   `json:"success"`
		DeviceID       string `json:"device_id"`
		DeviceToken    string `json:"device_token"`
		AdminPublicKey string `json:"admin_public_key"`
	}
	if err := json.Unmarshal(wClaim.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if !res.Success || res.DeviceID == "" || res.DeviceToken == "" || res.AdminPublicKey != "ssh-ed25519 ADMIN_KEY" {
		t.Fatalf("unexpected ControlPlane migration claim result: %+v", res)
	}

	cpDevices, _, err := cp.RegistryState(context.Background())
	if err != nil || len(cpDevices) != 1 || cpDevices[0].ID != res.DeviceID {
		t.Fatalf("device not persisted in ControlPlane: %+v err=%v", cpDevices, err)
	}

	// Returned per-device token works on device endpoints.
	reqAck := httptest.NewRequest(http.MethodPost, "/api/v1/devices/"+res.DeviceID+"/ack", strings.NewReader(`{}`))
	reqAck.Header.Set("Authorization", "Bearer "+res.DeviceToken)
	wAck := httptest.NewRecorder()
	h.ServeHTTP(wAck, reqAck)
	if wAck.Code != http.StatusOK {
		t.Fatalf("expected 200 on device ack with migrated ControlPlane token, got %d: %s", wAck.Code, wAck.Body.String())
	}
}
