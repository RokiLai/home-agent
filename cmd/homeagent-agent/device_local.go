package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"homeagent/internal/daemon"
	"homeagent/internal/device"
	"homeagent/internal/sshsync"
	"homeagent/internal/version"
	"homeagent/internal/wol"
)

func localDevice(sshUser string, port int) (device.Device, string, error) {
	host, err := os.Hostname()
	if err != nil {
		return device.Device{}, "", err
	}
	current, err := user.Current()
	if err != nil {
		return device.Device{}, "", err
	}
	if port <= 0 {
		port = 22
	}
	if sshUser == "" {
		sshUser = current.Username
		if i := strings.LastIndexAny(sshUser, "\\/"); i >= 0 {
			sshUser = sshUser[i+1:]
		}
		if isMachineOrServiceAccount(sshUser) {
			sshUser = ""
		}
	}
	machineID, err := readMachineID()
	if err != nil {
		return device.Device{}, "", err
	}
	home := current.HomeDir
	if value, err := os.UserHomeDir(); err == nil {
		home = value
	}
	addrs := localAddresses()
	mac := localMAC(addrs)
	return device.Device{
		ID:           device.GenerateID(host, machineID),
		Hostname:     host,
		OS:           runtime.GOOS,
		Arch:         runtime.GOARCH,
		SSHUser:      sshUser,
		SSHPort:      port,
		Addresses:    addrs,
		MAC:          mac,
		AgentVersion: version.GetAgent(),
	}, filepath.Join(home, ".ssh", "id_ed25519"), nil
}

// readMachineID 跨 Linux、macOS 和 Windows 平台提取持久稳定的硬件 Machine UUID。
func readMachineID() (string, error) {

	if runtime.GOOS == "linux" {
		b, err := os.ReadFile("/etc/machine-id")
		if err == nil && len(bytes.TrimSpace(b)) > 0 {
			return string(bytes.TrimSpace(b)), nil
		}
		b, err = os.ReadFile("/var/lib/dbus/machine-id")
		if err == nil && len(bytes.TrimSpace(b)) > 0 {
			return string(bytes.TrimSpace(b)), nil
		}
		// OpenWrt / router fallback: try MAC address
		if b, err := os.ReadFile("/sys/class/net/eth0/address"); err == nil && len(bytes.TrimSpace(b)) > 0 {
			return strings.TrimSpace(string(b)), nil
		}
		// Persistent file fallback
		statePath := "/etc/homeagent_machine_id"
		if b, err := os.ReadFile(statePath); err == nil && len(bytes.TrimSpace(b)) > 0 {
			return strings.TrimSpace(string(b)), nil
		}
		// Generate and persist
		genID := fmt.Sprintf("hw-%d", time.Now().UnixNano())
		_ = os.WriteFile(statePath, []byte(genID), 0600)
		return genID, nil
	}
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		cmd = exec.Command("ioreg", "-rd1", "-c", "IOPlatformExpertDevice")
	} else {
		cmd = exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "(Get-CimInstance Win32_ComputerSystemProduct).UUID")
	}
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("read machine ID: %w", err)
	}
	if runtime.GOOS == "darwin" {
		for _, line := range strings.Split(string(out), "\n") {
			if strings.Contains(line, "IOPlatformUUID") {
				parts := strings.Split(line, "\"")
				if len(parts) >= 4 {
					return parts[3], nil
				}
			}
		}
	}
	id := strings.TrimSpace(string(out))
	if id == "" {
		return "", errors.New("empty machine ID")
	}
	return id, nil
}

func isVirtualInterface(name string) bool {
	lower := strings.ToLower(name)
	if lower == "br-lan" {
		return false
	}
	prefixes := []string{
		"utun", "bridge", "docker", "veth", "tailscale", "wg", "tun", "tap",
		"virbr", "vmnet", "vboxnet", "vethernet", "br-", "cni0", "flannel",
	}
	for _, p := range prefixes {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	return false
}

func isWirelessOrBluetoothInterface(name string) bool {
	lower := strings.ToLower(name)
	prefixes := []string{"wlan", "wl", "wi-fi", "wifi", "bluetooth", "awdl", "llw"}
	for _, p := range prefixes {
		if strings.HasPrefix(lower, p) || strings.Contains(lower, p) {
			return true
		}
	}
	return false
}

func localMAC(validAddresses []string) string {
	type candidate struct {
		mac  string
		rank int
	}
	var candidates []candidate
	addrSet := map[string]bool{}
	for _, a := range validAddresses {
		addrSet[a] = true
	}

	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}

	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if isVirtualInterface(iface.Name) {
			continue
		}
		if len(iface.HardwareAddr) != 6 {
			continue
		}
		_, norm, err := wol.ParseAndValidateMAC(iface.HardwareAddr.String())
		if err != nil {
			continue
		}

		rank := 10
		lowerName := strings.ToLower(iface.Name)

		matchesIP := false
		addrs, _ := iface.Addrs()
		for _, a := range addrs {
			host, _, err := net.SplitHostPort(a.String())
			if err != nil {
				host = strings.Split(a.String(), "/")[0]
			}
			if addrSet[host] {
				matchesIP = true
				break
			}
		}

		isWired := strings.HasPrefix(lowerName, "eth") ||
			strings.HasPrefix(lowerName, "en") ||
			strings.HasPrefix(lowerName, "eno") ||
			strings.HasPrefix(lowerName, "enp") ||
			strings.Contains(lowerName, "ethernet") ||
			strings.Contains(lowerName, "以太网")

		isWireless := isWirelessOrBluetoothInterface(iface.Name)

		if isWired && matchesIP && !isWireless {
			rank = 1
		} else if isWired && !isWireless {
			rank = 2
		} else if matchesIP && !isWireless {
			rank = 3
		} else if !isWireless {
			rank = 4
		} else if matchesIP {
			rank = 5
		}

		candidates = append(candidates, candidate{mac: norm, rank: rank})
	}

	if len(candidates) == 0 {
		return ""
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		return candidates[i].rank < candidates[j].rank
	})

	return candidates[0].mac
}

func localAddresses() []string {
	var values []string
	ifaces, _ := net.Interfaces()
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if isVirtualInterface(iface.Name) {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, a := range addrs {
			host, _, err := net.SplitHostPort(a.String())
			if err != nil {
				host = strings.Split(a.String(), "/")[0]
			}
			if ip := net.ParseIP(host); ip != nil && ip.To4() != nil {
				values = append(values, host)
			}
		}
	}
	values = append(values, stableIPv6Addresses()...)
	return device.FilterAndSortAddresses(values)
}

func ensureDeviceKey(path string) error {
	if _, err := os.Stat(path); err == nil {
		if _, err := os.Stat(path + ".pub"); err == nil {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	cmd := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-f", path, "-N", "")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("ssh-keygen: %w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

func installAdminKey(key string) error {
	path, err := authorizedKeysPath()
	if err != nil {
		return err
	}
	_, err = sshsync.ApplyManagedFile(path, []sshsync.Key{{DeviceID: "homeagent-admin", PublicKey: key}})
	return err
}

type applyKeysDryRunTarget struct {
	Path string           `json:"path"`
	Plan sshsync.SyncPlan `json:"plan"`
}

type applyKeysDryRunOutput struct {
	DryRun  bool                    `json:"dry_run"`
	Targets []applyKeysDryRunTarget `json:"targets"`
}

func runApplyKeys(args []string, r io.Reader, w io.Writer) error {
	fs := flag.NewFlagSet("apply-keys", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dryRun := fs.Bool("dry-run", false, "Preview authorized_keys changes without writing")
	targetFile := fs.String("file", "", "Optional target authorized_keys file path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	set, err := decodeKeySet(r)
	if err != nil {
		return err
	}
	primaryPath := strings.TrimSpace(*targetFile)
	dropbearPath := ""
	if primaryPath == "" {
		primaryPath, err = authorizedKeysPath()
		if err != nil {
			return err
		}
		dropbearPath = daemon.DefaultDropbearKeysPath()
	}
	if !*dryRun {
		return applyKeysToPaths(primaryPath, dropbearPath, set.Keys)
	}
	output, err := planKeysForPaths(primaryPath, dropbearPath, set.Keys)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(output)
}

func decodeKeySet(r io.Reader) (sshsync.KeySet, error) {
	var set sshsync.KeySet
	dec := json.NewDecoder(io.LimitReader(r, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&set); err != nil {
		return sshsync.KeySet{}, fmt.Errorf("decode keys: %w", err)
	}
	return set, nil
}

func planKeysForPaths(primaryPath, dropbearPath string, keys []sshsync.Key) (applyKeysDryRunOutput, error) {
	primaryPlan, err := sshsync.PlanManagedFile(primaryPath, keys)
	if err != nil {
		return applyKeysDryRunOutput{}, err
	}
	targets := []applyKeysDryRunTarget{{Path: primaryPath, Plan: primaryPlan}}
	if dropbearPath != "" && dropbearPath != primaryPath {
		dropbearPlan, err := sshsync.PlanManagedFile(dropbearPath, keys)
		if err != nil {
			return applyKeysDryRunOutput{}, fmt.Errorf("dropbear authorized_keys (%s): %w", dropbearPath, err)
		}
		targets = append(targets, applyKeysDryRunTarget{Path: dropbearPath, Plan: dropbearPlan})
	}
	return applyKeysDryRunOutput{DryRun: true, Targets: targets}, nil
}

func applyKeys(r io.Reader) error {
	set, err := decodeKeySet(r)
	if err != nil {
		return err
	}
	path, err := authorizedKeysPath()
	if err != nil {
		return err
	}
	return applyKeysToPaths(path, daemon.DefaultDropbearKeysPath(), set.Keys)
}

func applyKeysToPaths(primaryPath, dropbearPath string, keys []sshsync.Key) error {
	if _, err := sshsync.ApplyManagedFile(primaryPath, keys); err != nil {
		return err
	}
	if dropbearPath != "" && dropbearPath != primaryPath {
		if _, err := sshsync.ApplyManagedFile(dropbearPath, keys); err != nil {
			return fmt.Errorf("dropbear authorized_keys (%s): %w", dropbearPath, err)
		}
	}
	return nil
}

func authorizedKeysPath() (string, error) {
	return daemon.DefaultAuthorizedKeysPath()
}

func atomicWrite(path string, data []byte) error {
	return daemon.AtomicWrite(path, data)
}
