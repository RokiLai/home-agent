package sshsync

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"homeagent/internal/acl"
	"homeagent/internal/device"
	"homeagent/internal/registry"
)

func TestThreeDeviceAllowAllManagedBlocks(t *testing.T) {
	all := []device.Device{{ID: "a", PublicKey: "ssh-ed25519 QUFBQQ=="}, {ID: "b", PublicKey: "ssh-ed25519 QkJCQg=="}, {ID: "c", PublicKey: "ssh-ed25519 Q0NDQw=="}}
	policy := acl.Policy{DefaultAllow: true, Devices: map[string][]string{}}
	var expectedHash string
	for _, target := range all {
		keys := []Key{{DeviceID: "homeagent-admin", PublicKey: "ssh-ed25519 QURNSU4="}}
		for _, allowed := range policy.Resolve(target.ID, all) {
			keys = append(keys, Key{DeviceID: allowed.ID, PublicKey: allowed.PublicKey})
		}
		got, err := UpdateManagedBlock([]byte("ssh-ed25519 PERSONAL user\n"), keys)
		if err != nil {
			t.Fatal(err)
		}
		text := string(got)
		if !strings.Contains(text, "PERSONAL user") || !strings.Contains(text, "QURNSU4= homeagent-admin") {
			t.Fatalf("target %s: %s", target.ID, text)
		}
		if !strings.Contains(text, target.PublicKey+" "+target.ID) {
			t.Fatalf("target %s missing its own key", target.ID)
		}
		for _, allowed := range policy.Resolve(target.ID, all) {
			if !strings.Contains(text, allowed.PublicKey+" "+allowed.ID) {
				t.Fatalf("target %s missing %s", target.ID, allowed.ID)
			}
		}
		hash := ComputeKeySetHash(keys)
		if expectedHash == "" {
			expectedHash = hash
		} else if hash != expectedHash {
			t.Fatalf("target %s hash %s differs from %s", target.ID, hash, expectedHash)
		}
	}
}

func TestOfflineDeviceFailsSafely(t *testing.T) {
	r, err := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Save(device.Device{ID: "offline", Hostname: "offline", OS: "linux", Arch: "amd64", SSHUser: "user", SSHPort: 22, PublicKey: "ssh-ed25519 AAAA"})
	if err != nil {
		t.Fatal(err)
	}
	c := &Controller{Registry: r, ACLPath: filepath.Join(t.TempDir(), "acl.yaml")}
	result := c.SyncDevice(context.Background(), "offline")
	if result.Error == "" || !strings.Contains(result.Error, "no reachable SSH address") {
		t.Fatalf("unexpected result %#v", result)
	}
}

func TestKnownHostName(t *testing.T) {
	if got := knownHostName("192.168.1.2", 22); got != "192.168.1.2" {
		t.Fatal(got)
	}
	if got := knownHostName("2001:db8::1", 2222); got != "[2001:db8::1]:2222" {
		t.Fatal(got)
	}
}

func TestSSHPathOptionQuotesSpacesAndSpecialCharacters(t *testing.T) {
	got, err := sshPathOption("UserKnownHostsFile", `/Users/example/Library/Application Support/HomeAgent/ssh/known"hosts`)
	if err != nil {
		t.Fatal(err)
	}
	want := `UserKnownHostsFile="/Users/example/Library/Application Support/HomeAgent/ssh/known\"hosts"`
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if _, err := sshPathOption("UserKnownHostsFile", "bad\npath"); err == nil {
		t.Fatal("expected newline path to be rejected")
	}
}

func TestSyncDeviceRejectsDangerousSSHUser(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "ssh-invoked")
	sshScript := filepath.Join(binDir, "ssh")
	if err := os.WriteFile(sshScript, []byte("#!/bin/sh\ntouch \""+marker+"\"\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	regPath := filepath.Join(dir, "devices.json")
	dirtyJSON := `{"devices":[{"id":"dirty-dev","hostname":"dirty","os":"linux","arch":"amd64","ssh_user":"-oProxyCommand=id","ssh_port":22,"public_key":"ssh-ed25519 AAAA","addresses":["198.51.100.10"]}],"grants":[]}`
	if err := os.WriteFile(regPath, []byte(dirtyJSON), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := registry.Open(regPath)
	if err != nil {
		t.Fatal(err)
	}
	c := &Controller{Registry: r, ACLPath: filepath.Join(dir, "acl.yaml"), KnownHosts: filepath.Join(dir, "known_hosts")}
	result := c.SyncDevice(context.Background(), "dirty-dev")
	if result.Error == "" || !strings.Contains(result.Error, "invalid ssh_user") {
		t.Fatalf("expected invalid ssh_user error, got %#v", result)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("ssh binary must never be executed for invalid ssh_user")
	}
}
