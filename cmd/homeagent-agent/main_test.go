package main

import (
	"crypto/sha256"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestAtomicWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".ssh", "authorized_keys")
	if err := atomicWrite(path, []byte("one\n")); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(path, []byte("two\n")); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if string(b) != "two\n" {
		t.Fatalf("got %q", b)
	}
}
func TestApplyKeysRejectsInvalidKey(t *testing.T) {
	if err := applyKeys(strings.NewReader(`{"keys":[{"device_id":"x","public_key":"bad"}]}`)); err == nil {
		t.Fatal("expected error")
	}
}
func TestRunServiceValidation(t *testing.T) {
	if err := runService(nil); err == nil {
		t.Fatal("expected error with no arguments")
	}
	if err := runService([]string{"invalid"}); err == nil {
		t.Fatal("expected error with invalid action")
	}
}

func TestRunDaemonRequiresArgs(t *testing.T) {
	t.Setenv("HOMEAGENT_SERVER", "")
	t.Setenv("HOMEAGENT_JOIN_TOKEN", "")
	t.Setenv("HOMEAGENT_DEVICE_CONFIG", filepath.Join(t.TempDir(), "nonexistent.json"))
	if err := runDaemon(nil); err == nil {
		t.Fatal("expected error when server and token missing")
	}
}

func TestAgentBuildsForSupportedPlatforms(t *testing.T) {
	targets := []struct {
		os   string
		arch string
	}{
		{os: "darwin", arch: "amd64"},
		{os: "darwin", arch: "arm64"},
		{os: "linux", arch: "arm64"},
		{os: "windows", arch: "amd64"},
	}
	for _, target := range targets {
		t.Run(target.os+"-"+target.arch, func(t *testing.T) {
			outputPath := filepath.Join(t.TempDir(), "homeagent-agent")
			cmd := exec.Command("go", "build", "-o", outputPath, ".")
			cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+target.os, "GOARCH="+target.arch)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("build %s/%s: %v\n%s", target.os, target.arch, err, output)
			}
		})
	}
}

func TestDarwinInstallerCreatesResponsibleAppBundle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX shell")
	}

	repoRoot := filepath.Clean(filepath.Join("..", ".."))
	installScript := filepath.Join(repoRoot, "scripts", "install.sh")
	tempDir := t.TempDir()
	binDir := filepath.Join(tempDir, "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	writeExecutable := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(binDir, name), []byte(content), 0755); err != nil {
			t.Fatal(err)
		}
	}
	writeExecutable("uname", "#!/bin/sh\n[ \"${1:-}\" = \"-s\" ] && echo Darwin || echo arm64\n")
	writeExecutable("curl", `#!/bin/sh
target=""
url=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = "-o" ]; then
    shift
    target="$1"
  elif [ "$1" = "-D" ]; then
    shift
    : > "$1"
  elif [ "$1" = "--connect-timeout" ] || [ "$1" = "--max-time" ] || [ "$1" = "--proto" ] || [ "$1" = "--proto-redir" ] || [ "$1" = "-A" ]; then
    shift
  elif [ "$1" != "-fsSL" ] && [ -z "$url" ]; then
    url="$1"
  fi
  shift
done
if [ -n "$target" ]; then
  case "$url" in
    *.sha256)
      if command -v sha256sum >/dev/null 2>&1; then
        printf '#!/bin/sh\nexit 0\n' | sha256sum | awk '{print $1}' > "$target"
      elif command -v shasum >/dev/null 2>&1; then
        printf '#!/bin/sh\nexit 0\n' | shasum -a 256 | awk '{print $1}' > "$target"
      else
        printf 'f4539bd87c9f69bd46a9a7a972c3d5272a2cfbb008ab558e80112dfd6d9c66a4\n' > "$target"
      fi
      ;;
    *)
      printf '#!/bin/sh\nexit 0\n' > "$target"
      ;;
  esac
  exit 0
fi
exit 1
`)
	writeExecutable("codesign", "#!/bin/sh\nexit 0\n")

	appRoot := filepath.Join(tempDir, "HomeAgent.app")
	cmd := exec.Command("sh", installScript)
	cmd.Env = append(os.Environ(),
		"PATH="+binDir+":"+os.Getenv("PATH"),
		"HOMEAGENT_SERVER=http://192.168.50.10:8888",
		"HOMEAGENT_DOWNLOAD_BASE_URL=http://192.168.50.10:8888/downloads",
		"HOMEAGENT_JOIN_TOKEN=test-token",
		"HOMEAGENT_INSTALL_DIR="+filepath.Join(appRoot, "Contents", "MacOS"),
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("install.sh failed: %v\n%s", err, out)
	}

	info, err := os.ReadFile(filepath.Join(appRoot, "Contents", "Info.plist"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"com.homeagent.app", "NSLocalNetworkUsageDescription"} {
		if !strings.Contains(string(info), want) {
			t.Fatalf("Info.plist missing %q:\n%s", want, info)
		}
	}
	if _, err := os.Stat(filepath.Join(appRoot, "Contents", "MacOS", "homeagent-agent")); err != nil {
		t.Fatal(err)
	}

	invalid := exec.Command("sh", installScript)
	invalid.Env = append(os.Environ(),
		"PATH="+binDir+":"+os.Getenv("PATH"),
		"HOMEAGENT_SERVER=http://192.168.50.10:8888",
		"HOMEAGENT_DOWNLOAD_BASE_URL=http://192.168.50.10:8888/downloads",
		"HOMEAGENT_JOIN_TOKEN=test-token",
		"HOMEAGENT_INSTALL_DIR="+filepath.Join(tempDir, "plain-bin"),
	)
	out, err := invalid.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "must end with .app/Contents/MacOS") {
		t.Fatalf("expected a non-bundle macOS install path to fail safely, err=%v output=%s", err, out)
	}
}

func sha256sumBytes(b []byte) [32]byte {
	return sha256.Sum256(b)
}

func TestInterfaceClassification(t *testing.T) {
	virtuals := []string{"utun0", "bridge0", "docker0", "veth123", "tailscale0", "virbr0", "cni0", "br-deadbeef", "br-miot"}
	for _, name := range virtuals {
		if !isVirtualInterface(name) {
			t.Errorf("expected %s to be recognized as virtual", name)
		}
	}

	nonVirtuals := []string{"eth0", "en0", "eno1", "enp3s0", "wlan0", "br-lan"}
	for _, name := range nonVirtuals {
		if isVirtualInterface(name) {
			t.Errorf("expected %s NOT to be recognized as virtual", name)
		}
	}

	wireless := []string{"wlan0", "wl0", "wi-fi", "wifi", "awdl0", "bluetooth0", "llw0"}
	for _, name := range wireless {
		if !isWirelessOrBluetoothInterface(name) {
			t.Errorf("expected %s to be recognized as wireless/bluetooth", name)
		}
	}

	wired := []string{"eth0", "en0", "eno1", "enp3s0"}
	for _, name := range wired {
		if isWirelessOrBluetoothInterface(name) {
			t.Errorf("expected %s NOT to be recognized as wireless", name)
		}
	}
}

func TestParseLinuxStableIPv6FiltersTemporaryAndDeprecated(t *testing.T) {
	output := `2: eth0    inet6 2001:db8:1::10/64 scope global dynamic
2: eth0    inet6 2001:db8:1::20/64 scope global temporary dynamic
2: eth0    inet6 2001:db8:1::30/64 scope global deprecated dynamic
2: eth0    inet6 fe80::1/64 scope link
8: br-deadbeef    inet6 2001:db8:1::40/64 scope global dynamic`

	got := parseLinuxStableIPv6(output)
	if len(got) != 1 || got[0] != "2001:db8:1::10" {
		t.Fatalf("expected only stable physical-interface IPv6, got %v", got)
	}
}

func TestParseLinuxStableIPv6FailsSafelyWithoutState(t *testing.T) {
	got := parseLinuxStableIPv6("2: eth0 inet6 2001:db8:1::10/64")
	if len(got) != 0 {
		t.Fatalf("expected address without scope/state metadata to be rejected, got %v", got)
	}
}

func TestParseWindowsStableIPv6FiltersRandomAndNonPreferred(t *testing.T) {
	output := `[
{"IPAddress":"2001:db8:1::10","InterfaceAlias":"Ethernet","AddressState":"Preferred","SuffixOrigin":"Link"},
{"IPAddress":"2001:db8:1::20","InterfaceAlias":"Ethernet","AddressState":"Preferred","SuffixOrigin":"Random"},
{"IPAddress":"2001:db8:1::30","InterfaceAlias":"Ethernet","AddressState":"Deprecated","SuffixOrigin":"Link"},
{"IPAddress":"2001:db8:1::40","InterfaceAlias":"vEthernet (Default Switch)","AddressState":"Preferred","SuffixOrigin":"Link"}
]`

	got := parseWindowsStableIPv6(output)
	if len(got) != 1 || got[0] != "2001:db8:1::10" {
		t.Fatalf("expected only stable preferred physical-interface IPv6, got %v", got)
	}
}

func TestParseWindowsStableIPv6SupportsRealNumericEnums(t *testing.T) {
	output := `[
{"IPAddress":"2001:db8:1234:10:457f:4d5d:2378:3f18","InterfaceAlias":"以太网","AddressState":4,"SuffixOrigin":5},
{"IPAddress":"2001:db8:1234:10:4013:ba9:3622:ccda","InterfaceAlias":"以太网","AddressState":4,"SuffixOrigin":4},
{"IPAddress":"fe80::c0a5:c90d:6963:edd1%22","InterfaceAlias":"以太网","AddressState":4,"SuffixOrigin":4}
]`

	got := parseWindowsStableIPv6(output)
	if len(got) != 1 || got[0] != "2001:db8:1234:10:4013:ba9:3622:ccda" {
		t.Fatalf("expected only the real stable Windows IPv6, got %v", got)
	}
}

func TestParseWindowsStableIPv6FailsSafelyWithoutStatus(t *testing.T) {
	got := parseWindowsStableIPv6(`{"IPAddress":"2001:db8:1::10","InterfaceAlias":"Ethernet"}`)
	if len(got) != 0 {
		t.Fatalf("expected address without status metadata to be rejected, got %v", got)
	}
}

func TestLocalMAC(t *testing.T) {
	// Should return a valid string or empty (if no physical interface in env) without panic
	mac := localMAC(nil)
	t.Logf("localMAC(nil) returned: %q", mac)

	// If a valid address is supplied, it should still function safely
	macWithAddr := localMAC([]string{"127.0.0.1", "::1"})
	t.Logf("localMAC with loopback returned: %q", macWithAddr)
}

func TestLocalDevice(t *testing.T) {
	dev, keyPath, err := localDevice("testuser", 22)
	if err != nil {
		t.Fatalf("localDevice failed: %v", err)
	}
	if dev.ID == "" {
		t.Errorf("expected non-empty device ID")
	}
	if dev.SSHUser != "testuser" || dev.SSHPort != 22 {
		t.Errorf("unexpected ssh config in device: %+v", dev)
	}
	if keyPath == "" {
		t.Errorf("expected non-empty keyPath")
	}
}
