package domainbinding

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
)

type ConfigLoadState string

const (
	ConfigUnconfigured        ConfigLoadState = "unconfigured"
	ConfigInvalid             ConfigLoadState = "invalid"
	ConfigInsecurePermissions ConfigLoadState = "insecure_permissions"
	ConfigReady               ConfigLoadState = "ready"
)

type Config struct {
	Provider      string `json:"provider,omitempty"`
	RouterURL     string `json:"router_url,omitempty"`
	RouterToken   string `json:"router_token,omitempty"`
	RouterCAFile  string `json:"router_ca_file,omitempty"`
	APIToken      string `json:"api_token"`
	ZoneID        string `json:"zone_id"`
	ManagedSuffix string `json:"managed_suffix"`
}

func (config Config) Token() string { return config.APIToken }

type ConfigResult struct {
	RouterMode bool
	Enabled    bool
	State      ConfigLoadState
	Diagnostic string
	Config     *Config
}

func LoadConfig(path string) ConfigResult {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return ConfigResult{State: ConfigUnconfigured, Diagnostic: "Cloudflare DDNS 未配置"}
	}
	if err != nil {
		return ConfigResult{State: ConfigInvalid, Diagnostic: "无法读取 Cloudflare DDNS 配置"}
	}
	if !hasSecurePermissions(info) {
		return ConfigResult{State: ConfigInsecurePermissions, Diagnostic: "Cloudflare DDNS 配置的所有者或权限不安全"}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ConfigResult{State: ConfigInvalid, Diagnostic: "无法读取 Cloudflare DDNS 配置"}
	}
	var config Config
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	decodeErr := decoder.Decode(&config)
	result := ConfigResult{RouterMode: config.Provider == "router", State: ConfigInvalid, Diagnostic: "DDNS 配置无效"}
	if decodeErr != nil || decoder.Decode(new(any)) != io.EOF || strings.TrimSpace(config.ManagedSuffix) != ManagedSuffix {
		return result
	}
	config.ManagedSuffix = ManagedSuffix
	switch config.Provider {
	case "router":
		if strings.TrimSpace(config.RouterURL) == "" || strings.TrimSpace(config.RouterToken) == "" ||
			config.APIToken != "" || config.ZoneID != "" {
			return result
		}
		result.Diagnostic = "路由器 DNS 发布配置已就绪"
	case "", "cloudflare":
		config.APIToken = strings.TrimSpace(config.APIToken)
		config.ZoneID = strings.TrimSpace(config.ZoneID)
		if config.APIToken == "" || config.ZoneID == "" || config.RouterURL != "" ||
			config.RouterToken != "" || config.RouterCAFile != "" {
			return result
		}
		result.Diagnostic = "Cloudflare DDNS 配置已就绪"
	default:
		return result
	}
	result.Enabled = true
	result.State = ConfigReady
	result.Config = &config
	return result
}
