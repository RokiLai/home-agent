package registry

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"homeagent/internal/auth"
	"homeagent/internal/device"
)

func TestRegistry_OwnerAndGrants(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices_grants.json")
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}

	// 1. 设置 DefaultOwnerID，新建设备自动绑定
	r.SetDefaultOwnerID("usr_owner_default")
	d1, err := r.Save(sample("dev1", "AAAA"))
	if err != nil {
		t.Fatal(err)
	}
	if d1.OwnerUserID != "usr_owner_default" {
		t.Fatalf("Expected OwnerUserID 'usr_owner_default', got %q", d1.OwnerUserID)
	}

	// 2. 为设备所有者添加 Grant 必须失败 (ErrGrantToOwner)
	if _, err := r.SetGrant("dev1", "usr_owner_default", device.GrantLevelOperate, "admin"); err != device.ErrGrantToOwner {
		t.Fatalf("Expected ErrGrantToOwner, got: %v", err)
	}

	// 3. 为用户 Bob 添加 operate 级别授权
	g1, err := r.SetGrant("dev1", "usr_bob", device.GrantLevelOperate, "usr_owner_default")
	if err != nil {
		t.Fatalf("SetGrant failed: %v", err)
	}
	if g1.Level != device.GrantLevelOperate || g1.UserID != "usr_bob" {
		t.Fatalf("Unexpected grant data: %+v", g1)
	}

	// 4. 重载验证持久化
	r2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	grants := r2.ListGrants("dev1")
	if len(grants) != 1 || grants[0].Level != device.GrantLevelOperate {
		t.Fatalf("Expected 1 operate grant after reload, got: %+v", grants)
	}

	// 5. 验证 DeviceScopeResolver 接口实现
	// a. Bob 可见但非 Owner
	visible, exists := r2.IsDeviceVisible("usr_bob", "dev1")
	if !visible || !exists {
		t.Fatalf("Bob should see dev1: visible=%v, exists=%v", visible, exists)
	}
	if r2.IsDeviceOwner("usr_bob", "dev1") {
		t.Fatal("Bob is not device owner")
	}
	// b. Bob 有 operate 权限，但无 manage 权限
	if !r2.HasDevicePermission("usr_bob", "dev1", auth.PermDevicesShutdown) {
		t.Fatal("Bob should have shutdown permission")
	}
	if r2.HasDevicePermission("usr_bob", "dev1", auth.PermDevicesUpdate) {
		t.Fatal("Bob should NOT have update permission with operate grant")
	}

	// 6. 所有权转移：将 dev1 转移给 Bob，并为原 Owner 保留 read 权限
	retainRead := device.GrantLevelRead
	if err := r2.TransferOwnership("dev1", "usr_bob", "usr_owner_default", &retainRead); err != nil {
		t.Fatalf("TransferOwnership failed: %v", err)
	}

	dev1After, _ := r2.Get("dev1")
	if dev1After.OwnerUserID != "usr_bob" {
		t.Fatalf("Expected new owner 'usr_bob', got %q", dev1After.OwnerUserID)
	}
	if !r2.IsDeviceOwner("usr_bob", "dev1") {
		t.Fatal("Bob should now be device owner")
	}
	// 原 Owner 变为 read 授权
	if r2.IsDeviceOwner("usr_owner_default", "dev1") {
		t.Fatal("Old owner should no longer be owner")
	}
	if !r2.HasDevicePermission("usr_owner_default", "dev1", auth.PermDevicesRead) {
		t.Fatal("Old owner should have read permission")
	}
	if r2.HasDevicePermission("usr_owner_default", "dev1", auth.PermDevicesShutdown) {
		t.Fatal("Old owner should NOT have shutdown permission after downgrade to read")
	}

	// 7. 级联物理删除用户 Bob 名下的所有设备
	deletedIDs, err := r2.DeleteDevicesByOwner("usr_bob")
	if err != nil {
		t.Fatalf("DeleteDevicesByOwner failed: %v", err)
	}
	if len(deletedIDs) != 1 || deletedIDs[0] != "dev1" {
		t.Fatalf("Expected deleted ['dev1'], got: %v", deletedIDs)
	}
	if _, err := r2.Get("dev1"); !errors.Is(err, ErrNotFound) {
		t.Fatal("dev1 should be purged after DeleteDevicesByOwner")
	}
	if len(r2.ListGrants("dev1")) != 0 {
		t.Fatal("Grants for dev1 should be purged")
	}
}

func TestSSHPortOverrideSurvivesStaleFactsAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.json")
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	old := sample("ssh-port", "AAAA")
	if _, err = r.Save(old); err != nil {
		t.Fatal(err)
	}
	for _, port := range []int{1, 22, 65535, 2222} {
		got, err := r.UpdateDeviceWithSSHPort(old.ID, nil, nil, nil, &port)
		if err != nil || got.SSHPort != port || got.SSHPortReported != 22 {
			t.Fatalf("set: %+v %v", got, err)
		}
	}
	stale, _ := r.Get(old.ID)
	reported := 2022
	stale.SSHPort = reported
	got, err := r.SaveWithSSHPortReport(stale, &reported)
	if err != nil || got.SSHPort != 2222 || got.SSHPortReported != 2022 {
		t.Fatalf("facts: %+v %v", got, err)
	}
	zero := 0
	got, err = r.UpdateDeviceWithSSHPort(old.ID, nil, nil, nil, &zero)
	if err != nil || got.SSHPort != 2022 {
		t.Fatalf("restore: %+v %v", got, err)
	}
	// A request read before restore must not resurrect the prior override.
	got, err = r.SaveWithSSHPortReport(stale, nil)
	if err != nil || got.SSHPortOverride != 0 || got.SSHPort != 2022 {
		t.Fatalf("stale: %+v %v", got, err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got, _ = reopened.Get(old.ID)
	if got.SSHPort != 2022 || got.SSHPortReported != 2022 || got.SSHPortOverride != 0 {
		t.Fatalf("restart: %+v", got)
	}
	bad := -1
	alias := "must not persist"
	if _, err = r.UpdateDeviceWithSSHPort(old.ID, &alias, nil, nil, &bad); err == nil {
		t.Fatal("bad port accepted")
	}
	after, _ := r.Get(old.ID)
	if after.Alias != got.Alias || !after.UpdatedAt.Equal(got.UpdatedAt) {
		t.Fatal("partial invalid write")
	}
}

func TestSSHPortConcurrentSettingsAndFailureRollback(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "devices.json")
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	d := sample("parallel-port", "AAAA")
	if _, err = r.Save(d); err != nil {
		t.Fatal(err)
	}
	other := sample("other-port", "BBBB")
	if _, err = r.Save(other); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			value := 2200 + i
			if i%2 == 0 {
				if _, err := r.UpdateDeviceWithSSHPort(d.ID, nil, nil, nil, &value); err != nil {
					t.Error(err)
				}
			} else {
				if _, err := r.SaveWithSSHPortReport(d, &value); err != nil {
					t.Error(err)
				}
			}
		}(i)
	}
	close(start)
	wg.Wait()
	got, _ := r.Get(d.ID)
	if got.SSHPort != got.SSHPortOverride || got.SSHPortReported < 2200 || got.SSHPortReported > 2219 {
		t.Fatalf("concurrency: %+v", got)
	}
	second, _ := r.Get(other.ID)
	if second.SSHPort != 22 || second.SSHPortOverride != 0 {
		t.Fatal("cross-device write")
	}
	// Force a real filesystem persistence failure and verify all properties roll back.
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	port := 3333
	alias := "must rollback"
	if _, err = r.UpdateDeviceWithSSHPort(d.ID, &alias, nil, nil, &port); err == nil {
		t.Fatal("persistence failure hidden")
	}
	after, _ := r.Get(d.ID)
	if after.SSHPort != got.SSHPort || after.SSHPortReported != got.SSHPortReported || after.SSHPortOverride != got.SSHPortOverride || after.Alias != got.Alias || after.UpdatedAt != got.UpdatedAt {
		t.Fatal("rollback failed")
	}
}

func TestSSHPortLegacyRegistryMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.json")
	data := []byte(`{"devices":[{"id":"legacy-port","hostname":"host","ssh_user":"admin","ssh_port":2222,"public_key":"ssh-ed25519 AAAA"}]}`)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := r.Get("legacy-port")
	if err != nil || got.SSHPort != 2222 || got.SSHPortReported != 2222 || got.SSHPortOverride != 0 {
		t.Fatalf("legacy: %+v %v", got, err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := reopened.Get("legacy-port")
	if again.SSHPortReported != 2222 || again.SSHPortOverride != 0 {
		t.Fatal("legacy migration did not survive restart")
	}
}

func TestSSHPortLegacyOpenPreservesMigrationBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.json")
	source := []byte(`{"devices":[{"id":"legacy-port","hostname":"host","ssh_user":"admin","ssh_port":2222,"public_key":"ssh-ed25519 AAAA"}]}`)
	if err := os.WriteFile(path, source, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".control-plane.bak", source, 0600); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		r, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		got, err := r.Get("legacy-port")
		if err != nil || got.SSHPortReported != 2222 || got.SSHPort != 2222 || got.SSHPortOverride != 0 {
			t.Fatalf("normalization: %+v %v", got, err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		backup, err := os.ReadFile(path + ".control-plane.bak")
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != string(source) || string(backup) != string(source) {
			t.Fatal("opening legacy registry changed immutable migration source or backup")
		}
	}
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	port := 2200
	if _, err = r.UpdateDeviceWithSSHPort("legacy-port", nil, nil, nil, &port); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := reopened.Get("legacy-port")
	if got.SSHPortReported != 2222 || got.SSHPortOverride != 2200 || got.SSHPort != 2200 {
		t.Fatalf("normal business write failed to persist normalized ports: %+v", got)
	}
	backup, err := os.ReadFile(path + ".control-plane.bak")
	if err != nil || string(backup) != string(source) {
		t.Fatal("business write changed historical backup")
	}
}

func TestTokenIndexLifecycleAndCompatibility(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.json")
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	save := func(id, token string) {
		t.Helper()
		d := sample(id, "AAAA")
		if token != "" {
			d.DeviceTokenHash = auth.HashToken(token)
		}
		if _, err := r.Save(d); err != nil {
			t.Fatal(err)
		}
	}
	check := func(token, id string, want error) {
		t.Helper()
		if got := r.AuthorizeDevice(token, id); !errors.Is(got, want) {
			t.Fatalf("authorize %s: got %v want %v", id, got, want)
		}
	}
	save("a", "shared")
	save("b", "shared")
	save("c", "other")
	save("legacy", "")
	check("shared", "a", nil)
	check("shared", "c", auth.ErrDeviceMismatch)
	check("unknown", "c", auth.ErrUnauthorized)
	check("other", "missing", auth.ErrDeviceNotFound)
	check("", "a", auth.ErrDeviceNotFound)
	r.SetLegacyJoinToken(" legacy-token ")
	check("legacy-token", "legacy", nil)
	check("legacy-token", "a", auth.ErrUnauthorized)
	// Legacy targets retain the existing unauthorized response for another device's token.
	check("shared", "legacy", auth.ErrUnauthorized)
	r.SetLegacyJoinToken("")
	check("legacy-token", "legacy", auth.ErrUnauthorized)
	if err := r.Delete("a"); err != nil {
		t.Fatal(err)
	}
	check("shared", "c", auth.ErrDeviceMismatch)
	save("b", "rotated")
	check("shared", "c", auth.ErrUnauthorized)
	check("rotated", "b", nil)
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.AuthorizeDevice("rotated", "c"); !errors.Is(err, auth.ErrDeviceMismatch) {
		t.Fatal(err)
	}
	replacement := sample("replacement", "AAAA")
	replacement.DeviceTokenHash = auth.HashToken("replacement")
	r.ReplaceDevicesFromControlPlane([]device.Device{replacement})
	check("rotated", "replacement", auth.ErrUnauthorized)
	replacement.DeviceTokenHash = auth.HashToken("new")
	r.ApplyCommittedDevice(replacement)
	check("new", "replacement", nil)
	check("replacement", "replacement", auth.ErrUnauthorized)
	replacement.OwnerUserID = "owner"
	r.AttachControlPlane(nil, []device.Device{replacement}, nil)
	check("new", "replacement", nil)
	if _, err := r.DeleteDevicesByOwner("owner"); err != nil {
		t.Fatal(err)
	}
	save("target", "target")
	check("new", "target", auth.ErrUnauthorized)
}

func TestTokenIndexRollbackOnPersistenceFailure(t *testing.T) {
	dir := t.TempDir()
	r, err := Open(filepath.Join(dir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	d := sample("a", "AAAA")
	d.DeviceTokenHash = auth.HashToken("old")
	if _, err := r.Save(d); err != nil {
		t.Fatal(err)
	}
	target := sample("target", "AAAA")
	target.DeviceTokenHash = auth.HashToken("target")
	if _, err := r.Save(target); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	r.path = filepath.Join(blocker, "devices.json")
	d.DeviceTokenHash = auth.HashToken("new")
	if _, err := r.Save(d); err == nil {
		t.Fatal("save should fail")
	}
	if err := r.AuthorizeDevice("old", "a"); err != nil {
		t.Fatal(err)
	}
	if err := r.AuthorizeDevice("new", "target"); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("failed save left indexed token: %v", err)
	}
	if err := r.Delete("a"); err == nil {
		t.Fatal("delete should fail")
	}
	if err := r.AuthorizeDevice("old", "target"); !errors.Is(err, auth.ErrDeviceMismatch) {
		t.Fatalf("delete rollback lost token: %v", err)
	}
	d.ID = "new-device"
	if _, err := r.Save(d); err == nil {
		t.Fatal("create should fail")
	}
	if err := r.AuthorizeDevice("new", "target"); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("failed create left indexed token: %v", err)
	}
}
