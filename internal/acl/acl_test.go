package acl

import (
	"homeagent/internal/device"
	"os"
	"path/filepath"
	"testing"
)

func TestResolve(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acl.yaml")
	if err := os.WriteFile(path, []byte("default_policy: deny\ndevices:\n  b:\n    allow:\n      - a\n"), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	all := []device.Device{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	got := p.Resolve("b", all)
	if len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("got %#v", got)
	}
	if got := p.Resolve("c", all); len(got) != 1 || got[0].ID != "c" {
		t.Fatalf("deny got %#v", got)
	}
}

func TestAllowAllIncludesSelf(t *testing.T) {
	p := Policy{DefaultAllow: true, Devices: map[string][]string{}}
	got := p.Resolve("a", []device.Device{{ID: "a"}, {ID: "b"}})
	if len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("got %#v", got)
	}
}

func TestResolveScopedMultiTenantAndGrants(t *testing.T) {
	p := Policy{DefaultAllow: true, Devices: map[string][]string{}}
	all := []device.Device{
		{ID: "u1-a", OwnerUserID: "u1"},
		{ID: "u1-b", OwnerUserID: "u1"},
		{ID: "u2-read", OwnerUserID: "u2"},
		{ID: "u3-op", OwnerUserID: "u3"},
		{ID: "u4-mgr", OwnerUserID: "u4"},
		{ID: "legacy-1", OwnerUserID: ""},
		{ID: "legacy-2", OwnerUserID: ""},
	}
	grants := []device.DeviceGrant{
		{DeviceID: "u1-a", UserID: "u2", Level: device.GrantLevelRead},
		{DeviceID: "u1-a", UserID: "u3", Level: device.GrantLevelOperate},
		{DeviceID: "u1-a", UserID: "u4", Level: device.GrantLevelManage},
	}

	gotU1 := p.ResolveScoped("u1-a", all, grants)
	wantU1 := map[string]bool{"u1-a": true, "u1-b": true, "u3-op": true, "u4-mgr": true}
	if len(gotU1) != len(wantU1) {
		t.Fatalf("ResolveScoped(u1-a) len=%d, want %d: %+v", len(gotU1), len(wantU1), gotU1)
	}
	for _, d := range gotU1 {
		if !wantU1[d.ID] {
			t.Fatalf("unexpected device %q injected into u1-a", d.ID)
		}
	}

	// Cross-owner without operate/manage grant only receives same-owner devices (never u1/legacy).
	gotU2 := p.ResolveScoped("u2-read", all, grants)
	if len(gotU2) != 1 || gotU2[0].ID != "u2-read" {
		t.Fatalf("ResolveScoped(u2-read) = %+v, want only u2-read", gotU2)
	}

	// Legacy unowned devices mesh with legacy unowned devices without leaking owned keys.
	gotLegacy := p.ResolveScoped("legacy-1", all, grants)
	if len(gotLegacy) != 2 || gotLegacy[0].ID != "legacy-1" || gotLegacy[1].ID != "legacy-2" {
		t.Fatalf("ResolveScoped(legacy-1) = %+v, want [legacy-1, legacy-2]", gotLegacy)
	}

	// Explicit acl.yaml rule overrides tenant scoping.
	explicit := Policy{DefaultAllow: true, Devices: map[string][]string{"u1-a": {"u2-read"}}}
	gotExplicit := explicit.ResolveScoped("u1-a", all, grants)
	if len(gotExplicit) != 2 {
		t.Fatalf("explicit ResolveScoped = %+v, want [u1-a, u2-read]", gotExplicit)
	}
}
