package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"homeagent/internal/broker"
	"homeagent/internal/device"
	"homeagent/internal/registry"
)

func TestDeviceConnectInfoPriorityAndEndpoints(t *testing.T) {
	r, err := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	b := broker.New()
	s := &Server{
		Registry: r,
		Broker:   b,
		Token:    "secret",
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	dev := device.Device{
		ID:        "dev-nas-1",
		Hostname:  "nas-box",
		Alias:     "Home NAS",
		OS:        "linux",
		Arch:      "amd64",
		SSHUser:   "roki",
		SSHPort:   2222,
		MAC:       "aa:bb:cc:dd:ee:ff",
		PublicKey: "ssh-ed25519 QUFBQQ==",
		Addresses: []string{"192.168.1.50", "2409:8a00:1234::10", "fe80::1"},
	}
	if _, err := r.Save(dev); err != nil {
		t.Fatal(err)
	}

	h := s.Handler()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/devices/dev-nas-1/connect-info", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}

	var resp deviceConnectInfoResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.HostAlias != "Home-NAS" {
		t.Fatalf("HostAlias=%q want Home-NAS", resp.HostAlias)
	}
	if resp.Recommended.Kind != "ipv6" || resp.Recommended.Host != "2409:8a00:1234::10" {
		t.Fatalf("expected public ipv6 recommended, got %+v", resp.Recommended)
	}
	if resp.Recommended.Command != "ssh -p 2222 roki@2409:8a00:1234::10" {
		t.Fatalf("unexpected recommended command: %q", resp.Recommended.Command)
	}
	if len(resp.Endpoints) != 2 || resp.Endpoints[1].Kind != "ipv4" || resp.Endpoints[1].Host != "192.168.1.50" {
		t.Fatalf("expected ipv6 + ipv4 endpoints (link-local excluded), got %+v", resp.Endpoints)
	}
	if !resp.CanWake || resp.Online {
		t.Fatalf("expected can_wake=true online=false, got can_wake=%v online=%v", resp.CanWake, resp.Online)
	}
}

func TestExportSSHConfigUniqueAliasesAndOpenSSHParse(t *testing.T) {
	r, err := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{
		Registry: r,
		Broker:   broker.New(),
		Token:    "secret",
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	devices := []device.Device{
		{ID: "dev111", Hostname: "macbook", Alias: "work", OS: "darwin", Arch: "arm64", SSHUser: "alice", SSHPort: 22, PublicKey: "ssh-ed25519 QUFBQQ==", Addresses: []string{"192.168.1.10"}},
		{ID: "dev222", Hostname: "macbook", Alias: "work", OS: "linux", Arch: "amd64", SSHUser: "bob", SSHPort: 2200, PublicKey: "ssh-ed25519 QkJCQg==", Addresses: []string{"192.168.1.20"}},
	}
	for _, d := range devices {
		if _, err := r.Save(d); err != nil {
			t.Fatal(err)
		}
	}

	h := s.Handler()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/ssh-config", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}

	var resp exportSSHConfigResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.DeviceCount != 2 || len(resp.Hosts) != 2 {
		t.Fatalf("unexpected export response: %+v", resp)
	}
	if resp.Hosts[0].HostAlias == resp.Hosts[1].HostAlias {
		t.Fatalf("duplicate host aliases were not disambiguated: %+v", resp.Hosts)
	}
	if !strings.Contains(resp.Config, sshConfigBeginMarker) || !strings.Contains(resp.Config, sshConfigEndMarker) {
		t.Fatalf("missing markers in config:\n%s", resp.Config)
	}
	if strings.Contains(resp.Config, "IdentityFile") {
		t.Fatalf("exported config must not hardcode IdentityFile:\n%s", resp.Config)
	}

	// Verify text download format
	reqText := httptest.NewRequest(http.MethodGet, "/api/v1/ssh-config?format=text", nil)
	reqText.Header.Set("Authorization", "Bearer secret")
	wText := httptest.NewRecorder()
	h.ServeHTTP(wText, reqText)
	if wText.Code != http.StatusOK || !strings.HasPrefix(wText.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("unexpected text export: code=%d ct=%q", wText.Code, wText.Header().Get("Content-Type"))
	}

	// Validate generated config with real OpenSSH `ssh -G -F` if available on host.
	if sshBin, err := exec.LookPath("ssh"); err == nil {
		var dev2Alias string
		for _, host := range resp.Hosts {
			if host.DeviceID == "dev222" {
				dev2Alias = host.HostAlias
			}
		}
		if dev2Alias == "" {
			t.Fatalf("dev222 not found in hosts: %+v", resp.Hosts)
		}
		cfgPath := filepath.Join(t.TempDir(), "ssh_config")
		if err := os.WriteFile(cfgPath, []byte(resp.Config), 0600); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command(sshBin, "-G", "-F", cfgPath, dev2Alias).CombinedOutput()
		if err != nil {
			t.Fatalf("ssh -G failed: %v\n%s", err, out)
		}
		text := string(out)
		if !strings.Contains(text, "hostname 192.168.1.20") || !strings.Contains(text, "port 2200") || !strings.Contains(text, "user bob") {
			t.Fatalf("ssh -G parsed unexpected config:\n%s", text)
		}
	}
}

func TestDevicesListIncludesPreferredSSHTargetByPriority(t *testing.T) {
	r, err := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{
		Registry: r,
		Broker:   broker.New(),
		Token:    "secret",
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	_, err = r.Save(device.Device{
		ID:        "dev-priority",
		Hostname:  "vps-hk",
		OS:        "linux",
		Arch:      "amd64",
		SSHUser:   "roki",
		SSHPort:   2222,
		PublicKey: "ssh-ed25519 QUFBQQ==",
		Addresses: []string{"192.168.1.50", "2409:8a00:1234::10"},
	})
	if err != nil {
		t.Fatal(err)
	}

	h := s.Handler()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/devices", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}

	var resp struct {
		Devices []deviceDTO `json:"devices"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Devices) != 1 {
		t.Fatalf("expected 1 device, got %d", len(resp.Devices))
	}
	got := resp.Devices[0]
	if got.PreferredSSHKind != "ipv6" || got.PreferredSSHHost != "2409:8a00:1234::10" || got.PreferredSSHCommand != "ssh -p 2222 roki@2409:8a00:1234::10" {
		t.Fatalf("unexpected preferred ssh fields: kind=%q host=%q cmd=%q", got.PreferredSSHKind, got.PreferredSSHHost, got.PreferredSSHCommand)
	}
}
