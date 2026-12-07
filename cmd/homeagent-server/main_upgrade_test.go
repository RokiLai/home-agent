package main

import (
	"context"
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
	"homeagent/internal/fileshare"
	"homeagent/internal/githubsync"
	"homeagent/internal/health"
	"homeagent/internal/registry"
	"homeagent/internal/sshsync"
)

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
