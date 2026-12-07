package main

import (
	"context"
	"flag"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"homeagent/internal/auth"
	"homeagent/internal/devicestate"
	"homeagent/internal/domainbinding"
	"homeagent/internal/githubsync"
	"homeagent/internal/registry"
	"homeagent/internal/servernetwork"
	"homeagent/internal/sshsync"
)

type config struct {
	listen, publicURL, dataDir, token, downloads, scripts string
	adminUser, adminPass                                  string
	storageDriver, mysqlDSN                               string
	consulAddr, consulService                             string
	githubRepo, githubMirrorPrefix, upgradeSource         string
	githubToken                                           string
	timeout                                               time.Duration
	sync                                                  bool
	mac, broadcast                                        string
	burst, port                                           int
	interval                                              time.Duration
	serverIPv6SelfUpdate                                  bool
	serverIPv6Interface, serverDDNSRecords                string
	serverDDNSInterval, serverDDNSDebounce                time.Duration
}

type bindingSourceResolver struct {
	devices *devicestate.Service
	server  *servernetwork.Collector
	users   interface {
		GetUser(string) (*auth.User, error)
	}
	authorizer *auth.Authorizer
}

func (resolver bindingSourceResolver) DesiredIPv6(ctx context.Context, binding domainbinding.Binding) (string, error) {
	switch binding.SourceType {
	case domainbinding.SourceDevice:
		if binding.OwnerUserID != "legacy-admin" {
			if resolver.users == nil || resolver.authorizer == nil {
				return "", domainbinding.ErrSourceUnauthorized
			}
			user, err := resolver.users.GetUser(binding.OwnerUserID)
			if err != nil || user.Status != auth.UserStatusActive {
				return "", domainbinding.ErrSourceUnauthorized
			}
			decision := resolver.authorizer.Authorize(auth.AuthorizationRequest{
				Actor:      auth.Actor{UserID: user.ID, Username: user.Username, Role: user.Role},
				Permission: auth.PermDevicesUpdate,
				Resource:   auth.DeviceResource(binding.SourceID),
			})
			if !decision.Allowed {
				return "", domainbinding.ErrSourceUnauthorized
			}
		}
		state, err := resolver.devices.Get(binding.SourceID)
		if err != nil {
			return "", err
		}
		address := strings.TrimSpace(state.DesiredAddress)
		if address == "" {
			return "", domainbinding.ErrNoDesiredAddress
		}
		parsed, err := netip.ParseAddr(address)
		if err != nil || !parsed.Is6() || parsed.Is4In6() {
			return "", domainbinding.ErrNoDesiredAddress
		}
		return parsed.String(), nil
	case domainbinding.SourceServer:
		if binding.SourceID != domainbinding.LocalServerSourceID {
			return "", domainbinding.ErrNoDesiredAddress
		}
		address, err := resolver.server.Collect(ctx, netip.Addr{})
		if err != nil {
			return "", err
		}
		return address.String(), nil
	default:
		return "", domainbinding.ErrNoDesiredAddress
	}
}

func parseConfig(name string, args []string) (config, []string, error) {
	home, _ := os.UserHomeDir()
	defaultData := filepath.Join(home, "Library", "Application Support", "HomeAgent")
	if value := os.Getenv("HOMEAGENT_DATA_DIR"); value != "" {
		defaultData = value
	}
	c := config{
		listen:               env("HOMEAGENT_LISTEN", ":8080"),
		publicURL:            env("HOMEAGENT_PUBLIC_URL", ""),
		dataDir:              defaultData,
		token:                os.Getenv("HOMEAGENT_JOIN_TOKEN"),
		adminUser:            env("HOMEAGENT_ADMIN_USERNAME", "admin"),
		adminPass:            os.Getenv("HOMEAGENT_ADMIN_PASSWORD"),
		storageDriver:        env("HOMEAGENT_STORAGE_DRIVER", "file"),
		mysqlDSN:             os.Getenv("HOMEAGENT_MYSQL_DSN"),
		consulAddr:           env("HOMEAGENT_CONSUL_ADDRESS", "127.0.0.1:8500"),
		consulService:        os.Getenv("HOMEAGENT_CONSUL_MYSQL_SERVICE"),
		downloads:            os.Getenv("HOMEAGENT_DOWNLOADS_DIR"),
		scripts:              env("HOMEAGENT_SCRIPTS_DIR", "scripts"),
		githubRepo:           env("HOMEAGENT_GITHUB_REPO", "RokiLai/home-agent"),
		githubMirrorPrefix:   env("HOMEAGENT_GITHUB_MIRROR_PREFIX", ""),
		githubToken:          env("HOMEAGENT_GITHUB_TOKEN", env("GITHUB_TOKEN", "")),
		upgradeSource:        env("HOMEAGENT_UPGRADE_SOURCE", "github"),
		timeout:              5 * time.Second,
		sync:                 true,
		burst:                3,
		port:                 9,
		interval:             50 * time.Millisecond,
		serverIPv6SelfUpdate: boolEnv("HOMEAGENT_SERVER_IPV6_SELF_UPDATE", false),
		serverIPv6Interface:  env("HOMEAGENT_SERVER_IPV6_INTERFACE", ""),
		serverDDNSRecords:    env("HOMEAGENT_SERVER_DDNS_RECORDS", ""),
		serverDDNSInterval:   durationEnv("HOMEAGENT_SERVER_DDNS_INTERVAL", 30*time.Second),
		serverDDNSDebounce:   durationEnv("HOMEAGENT_SERVER_DDNS_DEBOUNCE", 3*time.Second),
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.StringVar(&c.listen, "listen", c.listen, "listen address")
	fs.StringVar(&c.publicURL, "public-url", c.publicURL, "public server URL")
	fs.StringVar(&c.dataDir, "data-dir", c.dataDir, "data directory")
	fs.StringVar(&c.token, "join-token", c.token, "legacy join token (deprecated)")
	fs.StringVar(&c.adminUser, "admin-user", c.adminUser, "admin username")
	fs.StringVar(&c.adminPass, "admin-pass", c.adminPass, "admin password")
	fs.StringVar(&c.storageDriver, "storage-driver", c.storageDriver, "storage driver: file (default) or mysql")
	fs.StringVar(&c.mysqlDSN, "mysql-dsn", c.mysqlDSN, "MySQL DSN connection string")
	fs.StringVar(&c.consulAddr, "consul-addr", c.consulAddr, "Consul agent HTTP address")
	fs.StringVar(&c.consulService, "consul-mysql-service", c.consulService, "Consul service name for MySQL/ProxySQL")
	fs.StringVar(&c.downloads, "downloads-dir", c.downloads, "agent binary directory")
	fs.StringVar(&c.scripts, "scripts-dir", c.scripts, "installer scripts directory")
	fs.StringVar(&c.githubRepo, "github-repo", c.githubRepo, "GitHub repository (owner/repo)")
	fs.StringVar(&c.githubMirrorPrefix, "github-mirror-prefix", c.githubMirrorPrefix, "GitHub mirror or proxy prefix")
	fs.StringVar(&c.githubToken, "github-token", c.githubToken, "GitHub personal access token for release querying")
	fs.StringVar(&c.upgradeSource, "upgrade-source", c.upgradeSource, "upgrade source mode (github or local)")
	fs.DurationVar(&c.timeout, "ssh-timeout", c.timeout, "SSH timeout")
	fs.BoolVar(&c.sync, "sync", c.sync, "enable SSH synchronization")
	fs.StringVar(&c.mac, "mac", c.mac, "target MAC address for wake")
	fs.StringVar(&c.broadcast, "broadcast", c.broadcast, "broadcast address for wake")
	fs.IntVar(&c.burst, "burst", c.burst, "burst count for wake")
	fs.IntVar(&c.port, "port", c.port, "UDP port for wake")
	fs.DurationVar(&c.interval, "interval", c.interval, "burst interval for wake")
	fs.BoolVar(&c.serverIPv6SelfUpdate, "server-ipv6-self-update", c.serverIPv6SelfUpdate, "enable server IPv6 DDNS self update")
	fs.StringVar(&c.serverIPv6Interface, "server-ipv6-interface", c.serverIPv6Interface, "server network interface for IPv6 self update")
	fs.StringVar(&c.serverDDNSRecords, "server-ddns-records", c.serverDDNSRecords, "comma-separated DDNS records for server self update")
	fs.DurationVar(&c.serverDDNSInterval, "server-ddns-interval", c.serverDDNSInterval, "server DDNS reconcile interval")
	fs.DurationVar(&c.serverDDNSDebounce, "server-ddns-debounce", c.serverDDNSDebounce, "server DDNS debounce duration")
	if err := fs.Parse(args); err != nil {
		return c, nil, err
	}
	return c, fs.Args(), nil
}
func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
func boolEnv(name string, fallback bool) bool {
	raw := os.Getenv(name)
	if raw == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(raw)
	if err != nil {
		return fallback
	}
	return parsed
}
func durationEnv(name string, fallback time.Duration) time.Duration {
	raw := os.Getenv(name)
	if raw == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}

type githubTokenGetter interface {
	GetCredentials() (githubsync.GitHubCredentials, error)
}

func resolveGitHubToken(svc githubTokenGetter, fallbackToken string) string {
	if svc != nil {
		if creds, err := svc.GetCredentials(); err == nil {
			if tok := strings.TrimSpace(creds.Auth.AccessToken); tok != "" {
				return tok
			}
		}
	}
	if tok := strings.TrimSpace(fallbackToken); tok != "" {
		return tok
	}
	if tok := strings.TrimSpace(os.Getenv("HOMEAGENT_GITHUB_TOKEN")); tok != "" {
		return tok
	}
	if tok := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); tok != "" {
		return tok
	}
	return ""
}

func components(c config) (*registry.Registry, *sshsync.Controller, string, error) {
	r, err := registry.Open(filepath.Join(c.dataDir, "devices.json"))
	if err != nil {
		return nil, nil, "", err
	}
	private := filepath.Join(c.dataDir, "keys", "admin_ed25519")
	pub, err := sshsync.EnsureAdminKey(private)
	if err != nil {
		return nil, nil, "", err
	}
	controller := &sshsync.Controller{Registry: r, ACLPath: filepath.Join(c.dataDir, "acl.yaml"), PrivateKey: private, KnownHosts: filepath.Join(c.dataDir, "ssh", "known_hosts"), Timeout: c.timeout}
	controller.AdminPublicKey = pub
	return r, controller, pub, nil
}
