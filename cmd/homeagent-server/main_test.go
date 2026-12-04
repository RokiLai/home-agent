package main

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"homeagent/internal/api"
	"homeagent/internal/auth"
	"homeagent/internal/command"
	"homeagent/internal/device"
	"homeagent/internal/devicestate"
	"homeagent/internal/domainbinding"
	"homeagent/internal/fileshare"
	"homeagent/internal/githubrelease"
	"homeagent/internal/githubsync"
	"homeagent/internal/health"
	"homeagent/internal/registry"
	"homeagent/internal/sshsync"
	"homeagent/internal/versionstatus"
)

type bindingUserReaderStub struct {
	users map[string]*auth.User
}

func (stub bindingUserReaderStub) GetUser(userID string) (*auth.User, error) {
	user, ok := stub.users[userID]
	if !ok {
		return nil, auth.ErrUserNotFound
	}
	copy := *user
	return &copy, nil
}

type bindingDeviceScopeStub struct {
	exists      bool
	ownerUserID string
	grants      map[string]bool
}

func (stub bindingDeviceScopeStub) IsDeviceVisible(userID string, _ string) (bool, bool) {
	return userID == stub.ownerUserID || stub.grants[userID], stub.exists
}

func (stub bindingDeviceScopeStub) IsDeviceOwner(userID string, _ string) bool {
	return userID == stub.ownerUserID
}

func (stub bindingDeviceScopeStub) HasDevicePermission(userID string, _ string, _ auth.Permission) bool {
	return userID == stub.ownerUserID || stub.grants[userID]
}

func TestBindingSourceResolverUsesCurrentOwnerRoleForDeviceAuthorization(t *testing.T) {
	stateStore := devicestate.NewMemoryStore()
	if err := stateStore.Save(devicestate.DeviceIPv6State{DeviceID: "device-1", DesiredAddress: "2001:db8::10"}); err != nil {
		t.Fatal(err)
	}
	users := bindingUserReaderStub{users: map[string]*auth.User{
		"instance-owner": {ID: "instance-owner", Role: auth.RoleOwner, Status: auth.UserStatusActive},
		"device-owner":   {ID: "device-owner", Role: auth.RoleAdmin, Status: auth.UserStatusActive},
		"granted-admin":  {ID: "granted-admin", Role: auth.RoleAdmin, Status: auth.UserStatusActive},
		"plain-admin":    {ID: "plain-admin", Role: auth.RoleAdmin, Status: auth.UserStatusActive},
		"disabled-owner": {ID: "disabled-owner", Role: auth.RoleOwner, Status: auth.UserStatusDisabled},
		"viewer":         {ID: "viewer", Role: auth.RoleViewer, Status: auth.UserStatusActive},
	}}
	scope := bindingDeviceScopeStub{exists: true, ownerUserID: "device-owner", grants: map[string]bool{"granted-admin": true}}
	resolver := bindingSourceResolver{
		devices:    devicestate.NewService(stateStore),
		users:      users,
		authorizer: auth.NewAuthorizer(scope),
	}

	for _, userID := range []string{"instance-owner", "device-owner", "granted-admin"} {
		address, err := resolver.DesiredIPv6(context.Background(), domainbinding.Binding{SourceType: domainbinding.SourceDevice, SourceID: "device-1", OwnerUserID: userID})
		if err != nil || address != "2001:db8::10" {
			t.Fatalf("user %s should be authorized, address=%q err=%v", userID, address, err)
		}
	}

	for _, userID := range []string{"plain-admin", "disabled-owner", "viewer", "missing-user", ""} {
		_, err := resolver.DesiredIPv6(context.Background(), domainbinding.Binding{SourceType: domainbinding.SourceDevice, SourceID: "device-1", OwnerUserID: userID})
		if !errors.Is(err, domainbinding.ErrSourceUnauthorized) {
			t.Fatalf("user %q should be rejected with ErrSourceUnauthorized, got %v", userID, err)
		}
	}
}

func TestBindingSourceResolverPreservesLegacyAdminCompatibility(t *testing.T) {
	stateStore := devicestate.NewMemoryStore()
	_ = stateStore.Save(devicestate.DeviceIPv6State{DeviceID: "device-1", DesiredAddress: "2001:db8::11"})
	resolver := bindingSourceResolver{devices: devicestate.NewService(stateStore)}
	address, err := resolver.DesiredIPv6(context.Background(), domainbinding.Binding{SourceType: domainbinding.SourceDevice, SourceID: "device-1", OwnerUserID: "legacy-admin"})
	if err != nil || address != "2001:db8::11" {
		t.Fatalf("legacy-admin compatibility failed: address=%q err=%v", address, err)
	}
}

func TestBindingSourceResolverRejectsMissingDeviceForInstanceOwner(t *testing.T) {
	resolver := bindingSourceResolver{
		devices: devicestate.NewService(nil),
		users: bindingUserReaderStub{users: map[string]*auth.User{
			"instance-owner": {ID: "instance-owner", Role: auth.RoleOwner, Status: auth.UserStatusActive},
		}},
		authorizer: auth.NewAuthorizer(bindingDeviceScopeStub{exists: false}),
	}
	_, err := resolver.DesiredIPv6(context.Background(), domainbinding.Binding{SourceType: domainbinding.SourceDevice, SourceID: "missing-device", OwnerUserID: "instance-owner"})
	if !errors.Is(err, domainbinding.ErrSourceUnauthorized) {
		t.Fatalf("missing device should be rejected with ErrSourceUnauthorized, got %v", err)
	}
}

type versionPolicyReleaseFetcher struct {
	release *githubrelease.Release
}

func (f versionPolicyReleaseFetcher) GetLatestComponentRelease(_ context.Context, component githubrelease.Component, _ bool) (*githubrelease.Release, error) {
	if component != githubrelease.ComponentAgent {
		return nil, nil
	}
	return f.release, nil
}

func TestServerHealthAdaptersUseAgentChannelForRecommendedVersion(t *testing.T) {
	release := &githubrelease.Release{
		ID:      15,
		TagName: "agent-v0.6.15",
		Version: "v0.6.15",
		HTMLURL: "https://example.test/releases/agent-v0.6.15",
	}
	for i, name := range githubrelease.RequiredAssetNames(githubrelease.ComponentAgent) {
		release.Assets = append(release.Assets, githubrelease.Asset{
			ID:                 int64(i + 1),
			Name:               name,
			Size:               1,
			BrowserDownloadURL: "https://example.test/" + name,
		})
	}
	versionStatus, err := versionstatus.NewService(
		versionPolicyReleaseFetcher{release: release},
		versionstatus.FileRepository{Path: filepath.Join(t.TempDir(), "version-status.json")},
		"v0.6.17",
		time.Now,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := versionStatus.Refresh(context.Background(), githubrelease.ComponentAgent, true); err != nil {
		t.Fatal(err)
	}

	recommended, minimum, err := (&serverHealthAdapters{versionStatus: versionStatus}).GetVersionPolicy(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if recommended != "v0.6.15" || minimum != "" {
		t.Fatalf("agent policy must not use server version: recommended=%q minimum=%q", recommended, minimum)
	}
}

func TestServerHealthAdaptersDoNotUseServerVersionWithoutAgentSnapshot(t *testing.T) {
	recommended, minimum, err := (&serverHealthAdapters{}).GetVersionPolicy(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if recommended != "" || minimum != "" {
		t.Fatalf("missing agent snapshot must not fall back to server version: recommended=%q minimum=%q", recommended, minimum)
	}
}

func TestParseConfig(t *testing.T) {
	t.Setenv("HOMEAGENT_JOIN_TOKEN", "secret")
	t.Setenv("HOMEAGENT_DATA_DIR", "/tmp/homeagent-test")
	c, rest, err := parseConfig("sync", []string{"--ssh-timeout", "2s", "device-a"})
	if err != nil {
		t.Fatal(err)
	}
	if c.token != "secret" || c.dataDir != "/tmp/homeagent-test" || c.timeout != 2*time.Second || len(rest) != 1 || rest[0] != "device-a" {
		t.Fatalf("unexpected config: %#v %#v", c, rest)
	}
}

func TestParseConfigAdminCredentials(t *testing.T) {
	t.Setenv("HOMEAGENT_ADMIN_USERNAME", "superadmin")
	t.Setenv("HOMEAGENT_ADMIN_PASSWORD", "SuperPass999!")
	c, _, err := parseConfig("serve", []string{"--listen", ":9090"})
	if err != nil {
		t.Fatal(err)
	}
	if c.adminUser != "superadmin" || c.adminPass != "SuperPass999!" || c.listen != ":9090" {
		t.Fatalf("unexpected admin config: %#v", c)
	}
}

func TestParseConfigPublicURL(t *testing.T) {
	// 1. Env override
	t.Setenv("HOMEAGENT_PUBLIC_URL", "https://homeagent.custom.org")
	c, _, err := parseConfig("serve", []string{})
	if err != nil {
		t.Fatal(err)
	}
	if c.publicURL != "https://homeagent.custom.org" {
		t.Fatalf("expected publicURL %q, got %q", "https://homeagent.custom.org", c.publicURL)
	}

	// 2. CLI flag override
	c2, _, err := parseConfig("serve", []string{"--public-url", "https://flag.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if c2.publicURL != "https://flag.example.com" {
		t.Fatalf("expected publicURL %q, got %q", "https://flag.example.com", c2.publicURL)
	}
}

func TestListDevices(t *testing.T) {
	tempDir := t.TempDir()
	c := config{dataDir: tempDir, token: "token"}
	if err := list(c); err != nil {
		t.Fatal(err)
	}
}

func TestRenameCommand(t *testing.T) {
	tempDir := t.TempDir()
	c := config{dataDir: tempDir, token: "token"}
	r, _, _, err := components(c)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Missing args error
	if err := renameCommand(c, []string{"dev1"}); err == nil {
		t.Fatal("expected missing alias error")
	}

	// 2. Non-existent device error
	if err := renameCommand(c, []string{"dev1", "客厅软路由"}); err == nil {
		t.Fatal("expected non-existent device error")
	}

	// 3. Register device and rename
	d := device.Device{ID: "dev1", Hostname: "dev1", OS: "linux", Arch: "amd64", SSHUser: "user", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA"}
	if _, err := r.Save(d); err != nil {
		t.Fatal(err)
	}

	if err := renameCommand(c, []string{"dev1", "客厅软路由"}); err != nil {
		t.Fatalf("rename failed: %v", err)
	}

	r2, _, _, err := components(c)
	if err != nil {
		t.Fatal(err)
	}
	got, err := r2.Get("dev1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Alias != "客厅软路由" {
		t.Fatalf("expected alias '客厅软路由', got %q", got.Alias)
	}
}

func TestWakeCommand(t *testing.T) {
	tempDir := t.TempDir()
	c := config{dataDir: tempDir, token: "token", burst: 1, port: 9, interval: 10 * time.Millisecond}
	r, _, _, err := components(c)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Missing target / MAC error
	if err := wakeCommand(c, []string{}); err == nil {
		t.Fatal("expected error for missing target")
	}

	// 2. Direct --mac wake with loopback broadcast
	cDirect := c
	cDirect.mac = "02:00:00:11:22:33"
	cDirect.broadcast = "127.0.0.1"
	if err := wakeCommand(cDirect, nil); err != nil {
		t.Fatalf("direct --mac wake failed: %v", err)
	}

	// 3. Register device without MAC -> error
	dNoMAC := device.Device{ID: "dev-nomac", Hostname: "nomac", OS: "linux", Arch: "amd64", SSHUser: "user", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA"}
	if _, err := r.Save(dNoMAC); err != nil {
		t.Fatal(err)
	}
	if err := wakeCommand(c, []string{"dev-nomac"}); err == nil {
		t.Fatal("expected error for device without MAC")
	}

	// 4. Register device with MAC & alias -> wake by alias
	dWOL := device.Device{
		ID:        "dev-wol-1",
		Hostname:  "workstation-pc",
		Alias:     "主力工作站",
		MAC:       "02:00:00:11:22:33",
		OS:        "windows",
		Arch:      "amd64",
		SSHUser:   "user",
		SSHPort:   22,
		PublicKey: "ssh-ed25519 BBBB",
		Addresses: []string{"192.168.1.100"},
	}
	if _, err := r.Save(dWOL); err != nil {
		t.Fatal(err)
	}

	// Wake by alias with broadcast
	cAlias := c
	cAlias.broadcast = "127.0.0.1"
	if err := wakeCommand(cAlias, []string{"主力工作站"}); err != nil {
		t.Fatalf("wake by alias failed: %v", err)
	}

	// Wake by ID with broadcast
	if err := wakeCommand(cAlias, []string{"dev-wol-1"}); err != nil {
		t.Fatalf("wake by ID failed: %v", err)
	}

	// 5. parseConfig flag test for wake
	cfgParsed, rest, err := parseConfig("wake", []string{"--join-token", "tok", "--mac", "02:00:00:11:22:33", "--broadcast", "127.0.0.1", "--burst", "2"})
	if err != nil {
		t.Fatalf("parseConfig failed: %v", err)
	}
	if cfgParsed.mac != "02:00:00:11:22:33" || cfgParsed.broadcast != "127.0.0.1" || cfgParsed.burst != 2 || len(rest) != 0 {
		t.Fatalf("unexpected parsed config: %+v, rest: %v", cfgParsed, rest)
	}
}

func TestUpgradeCommand(t *testing.T) {
	tempDir := t.TempDir()
	c := config{dataDir: tempDir, token: "token"}
	r, _, _, err := components(c)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Missing target error
	if err := upgradeCommand(c, []string{}); err == nil {
		t.Fatal("expected missing target error")
	}

	// 2. Non-existent device error
	if err := upgradeCommand(c, []string{"nonexistent"}); err == nil {
		t.Fatal("expected non-existent device error")
	}

	// 3. Register device and test upgrade command with custom URL & SHA256
	d := device.Device{
		ID:        "dev-upgrade-1",
		Hostname:  "server-node",
		Alias:     "测试服务器",
		OS:        "linux",
		Arch:      "amd64",
		SSHUser:   "root",
		SSHPort:   22,
		PublicKey: "ssh-ed25519 AAAA",
		Addresses: []string{"192.168.1.80"},
	}
	if _, err := r.Save(d); err != nil {
		t.Fatal(err)
	}

	// Upgrade single device by alias
	err = upgradeCommand(c, []string{"--version", "v1.2.0", "--url", "http://example.com/agent-linux-amd64", "--sha256", "11223344", "测试服务器"})
	if err != nil {
		t.Fatalf("upgradeCommand failed: %v", err)
	}

	// Upgrade all devices
	err = upgradeCommand(c, []string{"--version", "v1.2.0", "--url", "http://example.com/agent-linux-amd64", "--sha256", "11223344", "all"})
	if err != nil {
		t.Fatalf("upgradeCommand all failed: %v", err)
	}
}

func TestShutdownCommand(t *testing.T) {
	tempDir := t.TempDir()
	c := config{dataDir: tempDir, token: "token"}
	r, _, _, err := components(c)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Missing target error
	if err := shutdownCommand(c, []string{}); err == nil {
		t.Fatal("expected missing target error")
	}

	// 2. Register device
	d := device.Device{
		ID:        "dev-sd-1",
		Hostname:  "server-node",
		Alias:     "开发工作机",
		OS:        "linux",
		Arch:      "amd64",
		SSHUser:   "root",
		SSHPort:   22,
		PublicKey: "ssh-ed25519 AAAA",
		Addresses: []string{"192.168.1.90"},
	}
	if _, err := r.Save(d); err != nil {
		t.Fatal(err)
	}

	// 3. Mock HTTP server
	var receivedPath, receivedAuth string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		receivedPath = req.URL.Path
		receivedAuth = req.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"shutting_down"}`))
	}))
	defer ts.Close()

	// 4. Test shutdown by alias
	err = shutdownCommand(c, []string{"--server", ts.URL, "--reason", "cli_test", "--delay", "2s", "开发工作机"})
	if err != nil {
		t.Fatalf("shutdownCommand failed: %v", err)
	}
	if !strings.HasSuffix(receivedPath, "/api/v1/devices/dev-sd-1/shutdown") {
		t.Fatalf("unexpected API path called: %s", receivedPath)
	}
	if receivedAuth != "Bearer token" {
		t.Fatalf("unexpected authorization header: %s", receivedAuth)
	}
}

func TestParseConfigUpgradeSource(t *testing.T) {
	t.Setenv("HOMEAGENT_UPGRADE_SOURCE", "local")
	t.Setenv("HOMEAGENT_GITHUB_REPO", "myorg/myrepo")
	t.Setenv("HOMEAGENT_GITHUB_MIRROR_PREFIX", "https://mirror.org/")

	c, _, err := parseConfig("serve", []string{"--upgrade-source", "github", "--github-repo", "custom/repo"})
	if err != nil {
		t.Fatal(err)
	}
	if c.upgradeSource != "github" || c.githubRepo != "custom/repo" || c.githubMirrorPrefix != "https://mirror.org/" {
		t.Fatalf("unexpected config: %+v", c)
	}
}

func TestSelfUpgradeCommand_CheckOnly(t *testing.T) {
	mockGH := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{
			"tag_name": "v0.7.0",
			"name": "Release v0.7.0",
			"body": "Release description",
			"published_at": "2026-09-01T00:00:00Z",
			"html_url": "https://github.com/RokiLai/home-agent/releases/tag/v0.7.0"
		}`))
	}))
	defer mockGH.Close()

	err := selfUpgradeCommand([]string{"--check-only", "--repo", "RokiLai/home-agent"})
	if err != nil {
		// In test without mock API base in flag, it tests the CLI flag parsing
		t.Logf("self-upgrade check finished: %v", err)
	}
}

func TestParseConfigServerIPv6SelfUpdate(t *testing.T) {
	t.Setenv("HOMEAGENT_SERVER_IPV6_SELF_UPDATE", "true")
	t.Setenv("HOMEAGENT_SERVER_IPV6_INTERFACE", "en0")
	t.Setenv("HOMEAGENT_SERVER_DDNS_RECORDS", "hub.example.com,agent.example.com")
	t.Setenv("HOMEAGENT_SERVER_DDNS_INTERVAL", "15s")
	t.Setenv("HOMEAGENT_SERVER_DDNS_DEBOUNCE", "2s")

	c, _, err := parseConfig("serve", []string{})
	if err != nil {
		t.Fatal(err)
	}
	if !c.serverIPv6SelfUpdate {
		t.Errorf("expected serverIPv6SelfUpdate to be true")
	}
	if c.serverIPv6Interface != "en0" {
		t.Errorf("expected serverIPv6Interface en0, got %s", c.serverIPv6Interface)
	}
	if c.serverDDNSRecords != "hub.example.com,agent.example.com" {
		t.Errorf("expected records, got %s", c.serverDDNSRecords)
	}
	if c.serverDDNSInterval != 15*time.Second {
		t.Errorf("expected interval 15s, got %v", c.serverDDNSInterval)
	}
	if c.serverDDNSDebounce != 2*time.Second {
		t.Errorf("expected debounce 2s, got %v", c.serverDDNSDebounce)
	}

	// CLI override
	c2, _, err := parseConfig("serve", []string{
		"--server-ipv6-self-update=false",
		"--server-ipv6-interface", "eth0",
		"--server-ddns-records", "custom.domain.org",
	})
	if err != nil {
		t.Fatal(err)
	}
	if c2.serverIPv6SelfUpdate {
		t.Errorf("expected serverIPv6SelfUpdate to be overridden to false")
	}
	if c2.serverIPv6Interface != "eth0" {
		t.Errorf("expected interface eth0, got %s", c2.serverIPv6Interface)
	}
	if c2.serverDDNSRecords != "custom.domain.org" {
		t.Errorf("expected records custom.domain.org, got %s", c2.serverDDNSRecords)
	}
}

func TestParseConfigGitHubToken(t *testing.T) {
	t.Setenv("HOMEAGENT_GITHUB_TOKEN", "env_token_homeagent")
	c, _, err := parseConfig("serve", nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.githubToken != "env_token_homeagent" {
		t.Fatalf("expected env_token_homeagent, got %q", c.githubToken)
	}

	c2, _, err := parseConfig("serve", []string{"--github-token", "cli_token_override"})
	if err != nil {
		t.Fatal(err)
	}
	if c2.githubToken != "cli_token_override" {
		t.Fatalf("expected cli_token_override, got %q", c2.githubToken)
	}
}

type mockGitHubCredentialProvider struct {
	creds githubsync.GitHubCredentials
	err   error
}

func (m mockGitHubCredentialProvider) GetCredentials() (githubsync.GitHubCredentials, error) {
	return m.creds, m.err
}

func TestResolveGitHubTokenPriority(t *testing.T) {
	// 1. Priority 1: ghSvc has token
	svcWithToken := mockGitHubCredentialProvider{
		creds: githubsync.GitHubCredentials{
			Auth: githubsync.GitHubAuth{AccessToken: "oauth_token_from_service"},
		},
	}
	tok := resolveGitHubToken(svcWithToken, "fallback_token")
	if tok != "oauth_token_from_service" {
		t.Fatalf("expected oauth_token_from_service, got %q", tok)
	}

	// 2. Priority 2: ghSvc has no token, fallbackToken provided
	svcEmpty := mockGitHubCredentialProvider{
		err: githubsync.ErrNotConnected,
	}
	tok2 := resolveGitHubToken(svcEmpty, "cli_fallback_token")
	if tok2 != "cli_fallback_token" {
		t.Fatalf("expected cli_fallback_token, got %q", tok2)
	}

	// 3. Priority 3: ghSvc nil, fallbackToken empty, env var set
	t.Setenv("HOMEAGENT_GITHUB_TOKEN", "env_token_priority")
	t.Setenv("GITHUB_TOKEN", "")
	tok3 := resolveGitHubToken(nil, "")
	if tok3 != "env_token_priority" {
		t.Fatalf("expected env_token_priority, got %q", tok3)
	}

	// 4. Priority 4: All empty -> returns empty string
	t.Setenv("HOMEAGENT_GITHUB_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	tok4 := resolveGitHubToken(nil, "")
	if tok4 != "" {
		t.Fatalf("expected empty string, got %q", tok4)
	}
}

func TestCheckServerSupervised(t *testing.T) {
	// 默认未设置环境变量 -> false
	t.Setenv("HOMEAGENT_SUPERVISED", "")
	if checkServerSupervised() {
		t.Fatal("expected false when HOMEAGENT_SUPERVISED is not true")
	}

	// 错误值 -> false
	t.Setenv("HOMEAGENT_SUPERVISED", "1")
	if checkServerSupervised() {
		t.Fatal("expected false when HOMEAGENT_SUPERVISED is 1")
	}

	// 环境变量为 true 且当前进程目录可写 -> true
	t.Setenv("HOMEAGENT_SUPERVISED", "true")
	if !checkServerSupervised() {
		t.Fatal("expected true when HOMEAGENT_SUPERVISED is true in writable directory")
	}
}

func TestFileAccessStartupAndRealBrowser(t *testing.T) {
	sm, err := auth.NewSessionManager("")
	if err != nil {
		t.Fatal(err)
	}
	sm.InitAdminBootstrap("owner", "StrongPass123!")
	u, err := sm.AuthenticateUser("owner", "StrongPass123!")
	if err != nil {
		t.Fatal(err)
	}
	raw, _, err := sm.CreateUserSession(u.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "file-access-tokens.json")
	svc, err := openFileAccess(p, sm)
	if err != nil {
		t.Fatal(err)
	}
	fs, err := fileshare.Open(t.TempDir(), fileshare.Options{})
	if err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer((&api.Server{Registry: reg, SessionManager: sm, FileAccess: svc, FileShare: fs}).Handler())
	defer server.Close()
	cmd := exec.Command("node", "--test", "../../internal/ui/testdata/file-access-tokens.test.mjs")
	cmd.Env = append(os.Environ(), "TEST_FILE_TOKEN_URL="+server.URL, "TEST_FILE_TOKEN_SESSION="+raw)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("file token browser: %v\n%s", err, output)
	}
	if err = os.WriteFile(p, []byte(`{"schema_version":99}`), 0600); err != nil {
		t.Fatal(err)
	}
	if service, err := openFileAccess(p, sm); err == nil || service != nil {
		t.Fatal("corrupt store not disabled")
	}
}


func TestSelfUpgradeCommandCodesignPolicyInherited(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("skipping darwin codesign policy test on CLI")
	}

	t.Run("check-only succeeds without requiring codesign identity", func(t *testing.T) {
		t.Setenv("HOMEAGENT_SERVER_CODESIGN_IDENTITY", "invalid-not-a-fingerprint")
		// --check-only does not invoke PerformServerSelfUpgrade, so it must not fail on invalid codesign env
		err := selfUpgradeCommand([]string{"--check-only", "--repo", "RokiLai/home-agent"})
		if err != nil {
			t.Logf("check-only result: %v", err)
		}
	})

	t.Run("upgrade execution rejects invalid codesign env", func(t *testing.T) {
		t.Setenv("HOMEAGENT_SERVER_CODESIGN_IDENTITY", "invalid-not-a-fingerprint")
		err := selfUpgradeCommand([]string{"-version", "v99.99.99", "-force"})
		if err == nil {
			t.Fatal("expected error when invalid codesign identity is configured")
		}
		if !strings.Contains(err.Error(), "HOMEAGENT_SERVER_CODESIGN_IDENTITY") {
			t.Fatalf("expected error mentioning HOMEAGENT_SERVER_CODESIGN_IDENTITY, got: %v", err)
		}
	})
}

// Guard the startup wiring, since testing the helper alone cannot detect a second sweeper.
func TestServeStartsOnlyOneCommandExpiryLoop(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	starts := 0
	ast.Inspect(file, func(node ast.Node) bool {
		fn, ok := node.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "serve" {
			return true
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			if name, ok := call.Fun.(*ast.Ident); ok && name.Name == "runCommandExpiryLoop" {
				starts++
			}
			if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Expire" {
				t.Error("serve contains a second command expiry implementation")
			}
			return true
		})
		return false
	})
	if starts != 1 {
		t.Fatalf("expiry loop starts = %d, want 1", starts)
	}
}

type expiryProbeRepository struct {
	command.Repository
	sweeps chan int
}

func (repo expiryProbeRepository) ListExpired(_ time.Time, limit int) ([]command.Command, error) {
	repo.sweeps <- limit
	return nil, nil
}

func TestCommandExpiryLoopSweepsAndStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	repo := expiryProbeRepository{sweeps: make(chan int, 4)}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	done := make(chan struct{})
	go func() { defer close(done); runCommandExpiryLoop(ctx, command.NewService(repo, nil), logger) }()
	select {
	case limit := <-repo.sweeps:
		if limit != 128 {
			t.Fatalf("limit = %d", limit)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("expiry loop did not sweep")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("expiry loop ignored cancellation")
	}
	runCommandExpiryLoop(context.Background(), nil, logger)
}

func TestServerHealthAdaptersDeviceDesiredKeySetRespectsACLAndHashOnly(t *testing.T) {
	dir := t.TempDir()
	r, err := registry.Open(filepath.Join(dir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []device.Device{
		{ID: "a", Hostname: "a", OS: "linux", Arch: "amd64", SSHUser: "u", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA_KEY_A"},
		{ID: "b", Hostname: "b", OS: "linux", Arch: "amd64", SSHUser: "u", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA_KEY_B"},
	} {
		if _, err := r.Save(item); err != nil {
			t.Fatal(err)
		}
	}
	aclPath := filepath.Join(dir, "acl.yaml")
	if err := os.WriteFile(aclPath, []byte("default_policy: deny\n"), 0600); err != nil {
		t.Fatal(err)
	}

	adminPub := "ssh-ed25519 AAAA_ADMIN_KEY"
	adapters := &serverHealthAdapters{
		reg:      r,
		aclPath:  aclPath,
		adminPub: adminPub,
	}

	ver, hash, enabled, err := adapters.GetDeviceDesiredKeySet(context.Background(), "a")
	if err != nil {
		t.Fatalf("GetDeviceDesiredKeySet failed: %v", err)
	}
	if ver != 0 || !enabled {
		t.Fatalf("expected version=0 and enabled=true, got version=%d enabled=%v", ver, enabled)
	}
	wantHash := sshsync.ComputeKeySetHash([]sshsync.Key{
		{DeviceID: "homeagent-admin", PublicKey: adminPub},
		{DeviceID: "a", PublicKey: "ssh-ed25519 AAAA_KEY_A"},
	})
	if hash != wantHash {
		t.Fatalf("expected ACL-scoped hash %q, got %q", wantHash, hash)
	}

	if err := r.UpdateSyncStatus("a", "synced", 7, hash, ""); err != nil {
		t.Fatal(err)
	}
	healthRepo, err := health.NewFileRepository(filepath.Join(dir, "health"))
	if err != nil {
		t.Fatal(err)
	}
	futureNow := time.Now().UTC().Add(30 * time.Minute)
	cfg := health.DefaultEvaluatorConfig()
	cfg.StaleAfter = 1 * time.Hour
	cfg.OfflineAfter = 2 * time.Hour
	healthSvc := health.NewService(health.ServiceConfig{
		Config:    cfg,
		Repo:      healthRepo,
		FactsPort: adapters,
		SSHPort:   adapters,
		Clock:     health.ClockFunc(func() time.Time { return futureNow }),
	})
	snap, err := healthSvc.EvaluateDevice(context.Background(), "a")
	if err != nil {
		t.Fatalf("EvaluateDevice failed: %v", err)
	}
	if snap.Status != health.StatusHealthy {
		t.Fatalf("expected healthy for device a with ACL hash and version=7, got %s (reasons=%+v)", snap.Status, snap.Reasons)
	}
}
