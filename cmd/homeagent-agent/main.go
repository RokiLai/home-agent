// Package main 实现 homeagent-agent 客户端命令行程序，支持主机接入注册（join）、
// 守护进程常驻（daemon）、系统服务注册（service）、硬件信息探测（info）及本地公钥部署（apply-keys）。
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"homeagent/internal/daemon"
	"homeagent/internal/version"
)

func main() {
	if runServiceIfWindows() {
		return
	}
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "claim":
		err = claim(os.Args[2:])
	case "join":
		err = join(os.Args[2:])
	case "daemon":
		err = runDaemon(os.Args[2:])
	case "service":
		err = runService(os.Args[2:])
	case "info":
		err = info()
	case "version", "-v", "--version":
		fmt.Printf("homeagent-agent %s (%s/%s)\n", version.GetAgent(), runtime.GOOS, runtime.GOARCH)
	case "apply-keys":
		err = runApplyKeys(os.Args[2:], os.Stdin, os.Stdout)
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "homeagent-agent:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: homeagent-agent <claim|daemon|service|info|version|apply-keys> [flags]")
	os.Exit(2)
}

// DeviceConfigFile 本地设备凭据持久化模型
type DeviceConfigFile struct {
	ServerURL   string   `json:"server_url"`
	ServerURLs  []string `json:"server_urls,omitempty"`
	DeviceID    string   `json:"device_id"`
	DeviceToken string   `json:"device_token"`
	SSHUser     string   `json:"ssh_user,omitempty"`
	SSHPort     int      `json:"ssh_port,omitempty"`
}

func isMachineOrServiceAccount(username string) bool {
	if strings.HasSuffix(username, "$") {
		return true
	}
	upper := strings.ToUpper(strings.TrimSpace(username))
	switch upper {
	case "SYSTEM", "LOCALSYSTEM", "LOCAL SYSTEM", "NETWORKSERVICE", "NETWORK SERVICE", "LOCALSERVICE", "LOCAL SERVICE":
		return true
	}
	return false
}

func splitAndNormalizeURLs(inputs ...string) []string {
	var result []string
	seen := make(map[string]bool)
	for _, input := range inputs {
		for _, raw := range strings.FieldsFunc(input, func(r rune) bool {
			return r == ',' || r == ' ' || r == ';'
		}) {
			u := strings.TrimSpace(raw)
			if u == "" {
				continue
			}
			if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
				u = "http://" + u
			}
			u = strings.TrimRight(u, "/")
			if !seen[u] {
				seen[u] = true
				result = append(result, u)
			}
		}
	}
	return result
}

func getDeviceConfigPath() string {
	if custom := os.Getenv("HOMEAGENT_DEVICE_CONFIG"); custom != "" {
		return custom
	}
	if runtime.GOOS == "windows" {
		progData := os.Getenv("ProgramData")
		if progData == "" {
			progData = `C:\ProgramData`
		}
		return filepath.Join(progData, "HomeAgent", "device.json")
	}
	if runtime.GOOS == "darwin" {
		if os.Geteuid() == 0 {
			return "/Library/Application Support/HomeAgent/device.json"
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "Library", "Application Support", "HomeAgent", "device.json")
	}
	// Linux / Other POSIX
	if os.Geteuid() == 0 {
		return "/var/lib/homeagent/device.json"
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "homeagent", "device.json")
}

func loadDeviceConfig(path string) (*DeviceConfigFile, error) {
	if path == "" {
		path = getDeviceConfigPath()
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg DeviceConfigFile
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, err
	}
	if len(cfg.ServerURLs) == 0 && cfg.ServerURL != "" {
		cfg.ServerURLs = splitAndNormalizeURLs(cfg.ServerURL)
	}
	if cfg.ServerURL == "" && len(cfg.ServerURLs) > 0 {
		cfg.ServerURL = cfg.ServerURLs[0]
	}
	return &cfg, nil
}

func saveDeviceConfig(path string, cfg DeviceConfigFile) error {
	if path == "" {
		path = getDeviceConfigPath()
	}
	if len(cfg.ServerURLs) == 0 && cfg.ServerURL != "" {
		cfg.ServerURLs = splitAndNormalizeURLs(cfg.ServerURL)
	}
	if cfg.ServerURL == "" && len(cfg.ServerURLs) > 0 {
		cfg.ServerURL = cfg.ServerURLs[0]
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	// 严格模式 0600 仅允许当前身份读写，并在 Windows 下收敛私密 ACL
	tmpFile := path + ".tmp"
	if err := os.WriteFile(tmpFile, b, 0600); err != nil {
		return err
	}
	if err := daemon.ApplyWindowsPrivateACL(tmpFile); err != nil {
		_ = os.Remove(tmpFile)
		return fmt.Errorf("secure device config ACL: %w", err)
	}
	return os.Rename(tmpFile, path)
}

// claim 使用短期 Claim Token 向服务端换取专属 Device Token 并持久化保存到本地设备状态文件
func claim(args []string) error {
	fs := flag.NewFlagSet("claim", flag.ContinueOnError)
	server := fs.String("server", envOrDefault("HOMEAGENT_SERVER", "https://homeagent.rokilai.online"), "HomeAgent server URL")
	claimToken := fs.String("claim-token", envOrDefault("HOMEAGENT_CLAIM_TOKEN", os.Getenv("HOMEAGENT_JOIN_TOKEN")), "Claim Token")
	configPath := fs.String("config", os.Getenv("HOMEAGENT_DEVICE_CONFIG"), "Path to device.json state file")
	sshUser := fs.String("ssh-user", "", "SSH user (defaults to current user)")
	sshPort := fs.Int("ssh-port", 22, "SSH port")
	if err := fs.Parse(args); err != nil {
		return err
	}
	serverURLs := splitAndNormalizeURLs(*server)
	if len(serverURLs) == 0 || *claimToken == "" {
		return errors.New("--claim-token (or HOMEAGENT_CLAIM_TOKEN) is required")
	}
	cfgFile := *configPath
	if cfgFile == "" {
		cfgFile = getDeviceConfigPath()
	}

	d, privateKey, err := localDevice(*sshUser, *sshPort)
	if err != nil {
		return err
	}
	if err := ensureDeviceKey(privateKey); err != nil {
		return err
	}
	pub, err := os.ReadFile(privateKey + ".pub")
	if err != nil {
		return err
	}
	d.PublicKey = strings.TrimSpace(string(pub))

	client := &http.Client{Timeout: 15 * time.Second}
	claimReqBody := map[string]any{
		"device":            d,
		"hardware_identity": collectHardwareIdentity(),
	}
	b, _ := json.Marshal(claimReqBody)

	var claimResp struct {
		Success        bool   `json:"success"`
		DeviceID       string `json:"device_id"`
		DeviceToken    string `json:"device_token"`
		AdminPublicKey string `json:"admin_public_key"`
	}

	var lastErr error
	var successfulServer string

	for _, srv := range serverURLs {
		reqURL := srv + "/api/v1/devices/claim"
		req, err := http.NewRequest("POST", reqURL, bytes.NewReader(b))
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("Authorization", "Bearer "+*claimToken)
		req.Header.Set("Content-Type", "application/json")

		resp, err := client.Do(req)
		if err != nil {
			lastErr = fmt.Errorf("claim to %s failed: %w", srv, err)
			continue
		}

		if resp.StatusCode != 200 {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			lastErr = fmt.Errorf("claim to %s failed: HTTP %d: %s", srv, resp.StatusCode, bytes.TrimSpace(body))
			continue
		}

		decodeErr := json.NewDecoder(resp.Body).Decode(&claimResp)
		resp.Body.Close()
		if decodeErr != nil {
			lastErr = fmt.Errorf("decode claim response from %s: %w", srv, decodeErr)
			continue
		}

		successfulServer = srv
		lastErr = nil
		break
	}

	if lastErr != nil {
		return lastErr
	}

	if claimResp.AdminPublicKey != "" {
		if err := installAdminKey(claimResp.AdminPublicKey); err != nil {
			fmt.Fprintf(os.Stderr, "warning: failed to install admin public key: %v\n", err)
		}
	}

	devCfg := DeviceConfigFile{
		ServerURL:   successfulServer,
		ServerURLs:  serverURLs,
		DeviceID:    claimResp.DeviceID,
		DeviceToken: claimResp.DeviceToken,
		SSHUser:     d.SSHUser,
		SSHPort:     d.SSHPort,
	}
	if err := saveDeviceConfig(cfgFile, devCfg); err != nil {
		return fmt.Errorf("save device config: %w", err)
	}

	fmt.Printf("device successfully claimed: ID=%s (persisted to %s)\n", claimResp.DeviceID, cfgFile)
	return nil
}

// join 旧版基于 HOMEAGENT_JOIN_TOKEN 的注册子命令已停用，统一迁移至 claim 认领流程。
func join(_ []string) error {
	return errors.New("subcommand 'join' has been retired: /api/v1/bootstrap/admin-key and /api/v1/devices/register now require an Owner session; migrate using 'homeagent-agent claim --server <url> --claim-token <token>' (legacy HOMEAGENT_JOIN_TOKEN is accepted by POST /api/v1/devices/claim to exchange for a per-device token)")
}

func info() error {
	d, key, err := localDevice("", 22)
	if err != nil {
		return err
	}
	if b, err := os.ReadFile(key + ".pub"); err == nil {
		d.PublicKey = strings.TrimSpace(string(b))
	}
	return json.NewEncoder(os.Stdout).Encode(d)
}
