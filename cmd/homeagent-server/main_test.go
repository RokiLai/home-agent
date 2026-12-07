package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"homeagent/internal/auth"
	"homeagent/internal/device"
	"homeagent/internal/devicestate"
	"homeagent/internal/domainbinding"
	"homeagent/internal/githubrelease"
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
