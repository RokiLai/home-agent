// Package api 实现 HomeAgent 服务端 REST API、Server-Sent Events (SSE) 控制平面流、设备路由与 Web 交互。
package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"homeagent/internal/alerting"
	"homeagent/internal/auth"
	"homeagent/internal/broker"
	"homeagent/internal/command"
	"homeagent/internal/ddns"
	"homeagent/internal/ddns/providers/cloudflare"
	"homeagent/internal/devicestate"
	"homeagent/internal/domainbinding"
	"homeagent/internal/fileaccess"
	"homeagent/internal/fileshare"
	"homeagent/internal/githubrelease"
	"homeagent/internal/githubsync"
	"homeagent/internal/health"
	"homeagent/internal/prefixstate"
	"homeagent/internal/registry"
	"homeagent/internal/routermonitor"
	"homeagent/internal/servernetwork"
	"homeagent/internal/serverupgrade"
	"homeagent/internal/sshsync"
	"homeagent/internal/store"
	"homeagent/internal/ui"
	"homeagent/internal/upgradeplan"
	"homeagent/internal/versionstatus"
)

// Server 协调服务端 HTTP 路由、SSE 推送、身份鉴权、网络唤醒分发、DDNS 以及设备状态管理。
type Server struct {
	RouterMonitor             *routermonitor.Latest
	RouterEvents              *routermonitor.EventStore
	RouterMonitorAgent        string
	RouterMonitorID           string
	networkStateMu            sync.Mutex
	Registry                  *registry.Registry
	Authorizer                *auth.Authorizer
	auditMu                   sync.Mutex
	AuditLogger               auth.AuditLogger
	Broker                    *broker.Broker
	SessionManager            *auth.SessionManager
	EnrollmentManager         *auth.EnrollmentManager
	ControlPlane              *store.ControlPlaneService
	DomainBindings            *domainbinding.Service
	DomainBindingConfig       domainbinding.ConfigResult
	RateLimiter               *auth.RateLimiter
	ACLPath                   string
	Token, AdminPublicKey     string
	Sync                      *sshsync.Controller
	GitHubSyncService         *githubsync.Service
	Log                       *slog.Logger
	DownloadsDir              string
	ScriptsDir                string
	PublicURL                 string
	PingInterval              time.Duration
	DeviceStateService        *devicestate.Service
	PrefixStateService        *prefixstate.Service
	DDNSService               *ddns.Service
	CloudflareClient          *cloudflare.Client
	Domain                    string
	ZoneID                    string
	TTL                       int
	Proxied                   bool
	RateLimitDuration         time.Duration
	RecordComment             string
	AutoDeleteStale           bool
	StaleThreshold            time.Duration
	Commands                  *command.Service
	DeliveryRepo              command.DeliveryRepository
	CommandTimeouts           map[command.Kind]command.TimeoutPolicy
	Health                    *health.Service
	Alerting                  *alerting.Service
	UpgradePlans              *upgradeplan.Service
	MacOSAppUpgradeV2Enabled  bool
	UpgradeSource             string
	GitHubRepo                string
	GitHubMirrorPrefix        string
	GitHubReleaseClient       *githubrelease.Client
	VersionStatus             *versionstatus.Service
	ServerUpgradeOperations   *serverupgrade.OperationManager
	ServerUpgradeRunner       func(context.Context, string) error
	ServerIPv6Collector       *servernetwork.Collector
	ServerNetworkCoordinator  *servernetwork.Coordinator
	FileShare                 *fileshare.Service
	FileShareProvider         func() *fileshare.Service
	FileAccess                *fileaccess.Service
	HardwareFingerprintKey    []byte
	serverNetworkValidationMu sync.Mutex
	serverNetworkDetections   map[string]serverNetworkDetection
	serverNetworkTokens       map[string]serverNetworkValidationToken
	fileShareOnce             sync.Once
	fileDownloadSlots         chan struct{}
	fileDownloadRateMu        sync.Mutex
	fileDownloadRates         map[string]*downloadRateWindow
	fileDownloadLastCleanup   time.Time

	version            int64
	wakeRateLimit      sync.Map
	versionRefreshRate sync.Map
	uiHandler          http.Handler
}

func (s *Server) ensureAuditLogger() auth.AuditLogger {
	s.auditMu.Lock()
	defer s.auditMu.Unlock()
	if s.AuditLogger == nil {
		s.AuditLogger = auth.NewMemoryAuditLogger(500)
	}
	return s.AuditLogger
}

// Handler 构建并返回包含所有 REST API、SSE 控制流及 Web UI 的 HTTP 请求多路复用路由处理器。
func (s *Server) Handler() http.Handler {
	if s.UpgradePlans == nil {
		s.UpgradePlans = upgradeplan.NewService()
	}
	if s.Commands != nil {
		s.Commands.SetOnExpired(func(c command.Command) {
			if c.Kind == command.KindUpgrade {
				s.terminateActiveUpgradePlanForCommand(c.DeviceID, c.ID, upgradeplan.StageFailed, "command_timeout")
			}
		})
	}
	if s.Commands != nil && s.Registry != nil {
		s.recoverCommandProjections()
	}

	if s.GitHubSyncService != nil {
		s.GitHubSyncService.OnCredentialsUpdated = func(creds *githubsync.GitHubCredentials) {
			if s.Log != nil {
				s.Log.Info("github_oauth_complete_broadcasting_sync", "user", creds.User.Login)
			}
			s.broadcastGitHubSync()
		}
	}

	if s.Registry != nil && s.Token != "" {
		s.Registry.SetLegacyJoinToken(s.Token)
	}

	if s.Registry != nil && s.Authorizer == nil {
		s.Authorizer = auth.NewAuthorizer(s.Registry)
	}

	if s.GitHubReleaseClient == nil {
		s.GitHubReleaseClient = githubrelease.NewClient(githubrelease.Config{
			Repo:         s.GitHubRepo,
			MirrorPrefix: s.GitHubMirrorPrefix,
		})
	}
	if s.UpgradeSource == "" {
		s.UpgradeSource = "auto"
	}

	// 统一细粒度权限鉴权中间件
	requirePerm := func(perm auth.Permission, resResolver func(r *http.Request) auth.ResourceRef) func(http.Handler) http.Handler {
		if s.SessionManager != nil {
			return auth.RequirePermission(s.SessionManager, s.Authorizer, perm, resResolver)
		}
		return func(next http.Handler) http.Handler { return auth.Bearer(s.Token, next) }
	}

	// 统一基础 Session 鉴权中间件（用于自身状态、登出等基础操作）
	var requireSession func(http.Handler) http.Handler
	if s.SessionManager != nil {
		requireSession = auth.RequireAdmin(s.SessionManager)
	} else {
		requireSession = func(next http.Handler) http.Handler { return auth.Bearer(s.Token, next) }
	}

	var requireDevice func(http.Handler) http.Handler
	if s.Registry != nil {
		requireDevice = auth.RequireDevice(s.Registry)
	} else {
		requireDevice = func(next http.Handler) http.Handler { return auth.Bearer(s.Token, next) }
	}

	requirePermOrDevice := func(perm auth.Permission, resResolver func(r *http.Request) auth.ResourceRef) func(http.Handler) http.Handler {
		if s.SessionManager != nil && s.Registry != nil {
			return auth.RequirePermissionOrDevice(s.SessionManager, s.Authorizer, s.Registry, perm, resResolver)
		}
		return func(next http.Handler) http.Handler { return auth.Bearer(s.Token, next) }
	}

	requireLoopbackOr := func(base func(http.Handler) http.Handler) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if isLoopbackRequest(r) {
					next.ServeHTTP(w, r)
					return
				}
				bearer := auth.ExtractBearerToken(r)
				if s.Token != "" && len(bearer) == len(s.Token) && subtle.ConstantTimeCompare([]byte(bearer), []byte(s.Token)) == 1 {
					next.ServeHTTP(w, r)
					return
				}
				if r.Header.Get("Authorization") == "" && bearer != "" {
					r.Header.Set("Authorization", "Bearer "+bearer)
				}
				base(next).ServeHTTP(w, r)
			})
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) })
	if s.DownloadsDir != "" {
		mux.Handle("GET /downloads/", http.StripPrefix("/downloads/", http.FileServer(http.Dir(s.DownloadsDir))))
	}
	if s.ScriptsDir != "" {
		mux.HandleFunc("GET /install.sh", func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, s.ScriptsDir+"/install.sh") })
		mux.HandleFunc("GET /install.ps1", func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, s.ScriptsDir+"/install.ps1") })
	}

	// Web Dashboard UI routes
	uiHandler := ui.Handler()
	s.uiHandler = uiHandler
	mux.Handle("GET /static/", http.StripPrefix("/static/", uiHandler))
	mux.HandleFunc("GET /{$}", s.indexPage)
	mux.HandleFunc("GET /dashboard", s.indexPage)

	// Public configuration & metadata
	mux.HandleFunc("GET /api/v1/config", s.getConfig)

	// Auth routes (Public)
	mux.HandleFunc("POST /api/v1/auth/login", s.authLogin)

	// Auth routes (Session Protected)
	mux.Handle("GET /api/v1/auth/me", requireSession(http.HandlerFunc(s.authMe)))
	mux.Handle("POST /api/v1/auth/logout", requireSession(http.HandlerFunc(s.authLogout)))
	mux.Handle("POST /api/v1/auth/logout-all", requireSession(http.HandlerFunc(s.authLogoutAll)))
	mux.Handle("POST /api/v1/auth/password", requireSession(http.HandlerFunc(s.authChangePassword)))

	// Security Audit Logs
	mux.Handle("GET /api/v1/audit/logs", requirePerm(auth.PermAuditRead, nil)(http.HandlerFunc(s.handleListAuditLogs)))

	// User Management routes (Multi-User RBAC Protected)
	mux.Handle("GET /api/v1/users", requirePerm(auth.PermUsersRead, nil)(http.HandlerFunc(s.listUsers)))
	mux.Handle("POST /api/v1/users", requirePerm(auth.PermUsersCreate, nil)(http.HandlerFunc(s.createUser)))
	mux.Handle("PATCH /api/v1/users/{id}", requirePerm(auth.PermUsersUpdateRole, auth.ResolveUserFromPath)(http.HandlerFunc(s.updateUserRole)))
	mux.Handle("POST /api/v1/users/{id}/disable", requirePerm(auth.PermUsersDisable, auth.ResolveUserFromPath)(http.HandlerFunc(s.disableUser)))
	mux.Handle("POST /api/v1/users/{id}/enable", requirePerm(auth.PermUsersDisable, auth.ResolveUserFromPath)(http.HandlerFunc(s.enableUser)))
	mux.Handle("POST /api/v1/users/{id}/password-reset", requirePerm(auth.PermUsersResetPassword, auth.ResolveUserFromPath)(http.HandlerFunc(s.resetUserPassword)))
	mux.Handle("DELETE /api/v1/users/{id}", requirePerm(auth.PermUsersDelete, auth.ResolveUserFromPath)(http.HandlerFunc(s.deleteUser)))

	// Enrollment / Claim Token Management (RBAC Protected)
	mux.Handle("POST /api/v1/enrollment-tokens", requirePerm(auth.PermDevicesClaimTokenCreate, nil)(http.HandlerFunc(s.createEnrollmentToken)))
	mux.Handle("GET /api/v1/enrollment-tokens", requirePerm(auth.PermDevicesClaimTokenRead, nil)(http.HandlerFunc(s.listEnrollmentTokens)))
	mux.Handle("DELETE /api/v1/enrollment-tokens/{id}", requirePerm(auth.PermDevicesClaimTokenRevoke, nil)(http.HandlerFunc(s.deleteEnrollmentToken)))

	// Device Claim (Claim Token Header Protected)
	mux.HandleFunc("POST /api/v1/devices/claim", s.claimDevice)
	// Legacy Register (Owner session protected; legacy HOMEAGENT_JOIN_TOKEN migration uses POST /api/v1/devices/claim)
	mux.Handle("POST /api/v1/devices/register", requirePerm(auth.PermInstanceSettingsManage, nil)(http.HandlerFunc(s.register)))

	// Device Sharing & Transfer routes
	mux.Handle("GET /api/v1/devices/{id}/grants", requirePerm(auth.PermDevicesShare, auth.ResolveDeviceFromPath)(http.HandlerFunc(s.listDeviceGrants)))
	mux.Handle("PUT /api/v1/devices/{id}/grants/{user_id}", requirePerm(auth.PermDevicesShare, auth.ResolveDeviceFromPath)(http.HandlerFunc(s.putDeviceGrant)))
	mux.Handle("DELETE /api/v1/devices/{id}/grants/{user_id}", requirePerm(auth.PermDevicesShare, auth.ResolveDeviceFromPath)(http.HandlerFunc(s.deleteDeviceGrant)))
	mux.Handle("POST /api/v1/devices/{id}/transfer", requirePerm(auth.PermDevicesTransfer, auth.ResolveDeviceFromPath)(http.HandlerFunc(s.transferDevice)))

	// Device Management routes
	mux.Handle("GET /api/v1/bootstrap/admin-key", requirePerm(auth.PermInstanceSettingsRead, nil)(http.HandlerFunc(s.adminKey)))
	mux.Handle("GET /api/v1/devices", requirePerm(auth.PermDevicesRead, nil)(http.HandlerFunc(s.devices)))
	mux.Handle("GET /api/v1/devices/{id}", requirePerm(auth.PermDevicesRead, auth.ResolveDeviceFromPath)(http.HandlerFunc(s.getDevice)))
	mux.Handle("PATCH /api/v1/devices/{id}", requirePerm(auth.PermDevicesUpdate, auth.ResolveDeviceFromPath)(http.HandlerFunc(s.patchDevice)))
	mux.Handle("DELETE /api/v1/devices/{id}", requirePerm(auth.PermDevicesDelete, auth.ResolveDeviceFromPath)(http.HandlerFunc(s.deleteDevice)))
	mux.Handle("POST /api/v1/devices/{id}/sync", requirePerm(auth.PermDevicesSync, auth.ResolveDeviceFromPath)(http.HandlerFunc(s.syncDevice)))
	mux.Handle("POST /api/v1/devices/{id}/wake", requirePerm(auth.PermDevicesWake, auth.ResolveDeviceFromPath)(http.HandlerFunc(s.wakeDevice)))
	mux.Handle("POST /api/v1/devices/{id}/shutdown", requirePerm(auth.PermDevicesShutdown, auth.ResolveDeviceFromPath)(http.HandlerFunc(s.shutdownDevice)))
	mux.Handle("POST /api/v1/devices/{id}/upgrade", requirePerm(auth.PermDevicesUpgrade, auth.ResolveDeviceFromPath)(http.HandlerFunc(s.upgradeDevice)))
	mux.Handle("POST /api/v1/devices/upgrade-all", requirePerm(auth.PermDevicesUpgrade, nil)(http.HandlerFunc(s.upgradeAll)))
	mux.Handle("POST /api/v1/devices/all/upgrade", requirePerm(auth.PermDevicesUpgrade, nil)(http.HandlerFunc(s.upgradeAll)))
	mux.Handle("POST /api/v2/devices/upgrade-batch", requirePerm(auth.PermDevicesUpgrade, nil)(http.HandlerFunc(s.upgradeAll)))
	mux.Handle("POST /api/v1/sync", requirePerm(auth.PermDevicesSync, nil)(http.HandlerFunc(s.syncAll)))
	mux.Handle("GET /api/v1/commands", requirePerm(auth.PermCommandsRead, nil)(http.HandlerFunc(s.listCommands)))
	mux.Handle("GET /api/v1/commands/{id}", requirePerm(auth.PermCommandsRead, nil)(http.HandlerFunc(s.getCommand)))
	mux.Handle("POST /api/v1/commands/{id}/cancel", requirePerm(auth.PermCommandsCancel, nil)(http.HandlerFunc(s.cancelCommand)))

	requireFile := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, ok := r.Context().Value(fileCredentialKey{}).(fileCredential); ok {
				next.ServeHTTP(w, r)
				return
			}
			requireSession(next).ServeHTTP(w, r)
		})
	}
	mux.Handle("POST /api/v1/file-access-tokens", requireSession(http.HandlerFunc(s.createFileAccessToken)))
	mux.Handle("GET /api/v1/file-access-tokens", requireSession(http.HandlerFunc(s.listFileAccessTokens)))
	mux.Handle("DELETE /api/v1/file-access-tokens/{id}", requireSession(http.HandlerFunc(s.revokeFileAccessToken)))
	// Temporary file relay routes. Public downloads are authorized by an expiring capability token.
	mux.Handle("POST /api/v1/files", requireFile(http.HandlerFunc(s.uploadFile)))
	mux.Handle("GET /api/v1/files", requireFile(http.HandlerFunc(s.listFiles)))
	mux.Handle("GET /api/v1/files/settings", requireSession(http.HandlerFunc(s.getFileSettings)))
	mux.Handle("PUT /api/v1/files/settings", requirePerm(auth.PermInstanceSettingsManage, nil)(http.HandlerFunc(s.putFileSettings)))
	mux.Handle("GET /api/v1/files/{id}/download", requireFile(http.HandlerFunc(s.downloadFile)))
	mux.Handle("DELETE /api/v1/files/{id}", requireSession(http.HandlerFunc(s.deleteFile)))
	mux.Handle("POST /api/v1/files/{id}/links", requireFile(http.HandlerFunc(s.createFileLink)))
	mux.Handle("GET /api/v1/files/{id}/links", requireSession(http.HandlerFunc(s.listFileLinks)))
	mux.Handle("DELETE /api/v1/files/{id}/links/{link_id}", requireSession(http.HandlerFunc(s.revokeFileLink)))
	mux.HandleFunc("GET /api/v1/public/files/{id}/download", s.downloadPublicFile)
	mux.Handle("GET /api/v1/upgrade-plans", requirePerm(auth.PermDevicesRead, nil)(http.HandlerFunc(s.listUpgradePlans)))
	mux.Handle("GET /api/v1/upgrade-plans/{id}", requirePerm(auth.PermDevicesRead, nil)(http.HandlerFunc(s.getUpgradePlan)))

	// System / Server Info & Self-Upgrade routes
	mux.Handle("GET /api/v1/system/version-check", requirePerm(auth.PermInstanceSettingsRead, nil)(http.HandlerFunc(s.systemVersionCheck)))
	mux.Handle("GET /api/v2/system/version-status", requirePerm(auth.PermInstanceSettingsRead, nil)(http.HandlerFunc(s.systemVersionStatus)))
	mux.Handle("POST /api/v1/system/upgrade", requirePerm(auth.PermInstanceSettingsManage, nil)(http.HandlerFunc(s.systemUpgrade)))
	mux.Handle("POST /api/v2/system/server-upgrades", requirePerm(auth.PermInstanceSettingsManage, nil)(http.HandlerFunc(s.createServerUpgradeOperation)))
	mux.Handle("GET /api/v2/system/server-upgrades/{id}", requirePerm(auth.PermInstanceSettingsRead, nil)(http.HandlerFunc(s.getServerUpgradeOperation)))

	// Health & Alerting Management routes
	mux.Handle("GET /api/v1/health/summary", requirePerm(auth.PermHealthRead, nil)(http.HandlerFunc(s.handleHealthSummary)))
	mux.Handle("GET /api/v1/devices/{id}/health", requirePerm(auth.PermHealthRead, auth.ResolveDeviceFromPath)(http.HandlerFunc(s.handleDeviceHealth)))
	mux.Handle("GET /api/v1/devices/{id}/health/events", requirePerm(auth.PermHealthRead, auth.ResolveDeviceFromPath)(http.HandlerFunc(s.handleDeviceHealthEvents)))
	mux.Handle("GET /api/v1/alerts", requirePerm(auth.PermAlertsRead, nil)(http.HandlerFunc(s.handleListAlerts)))
	mux.Handle("GET /api/v1/alerts/{id}", requirePerm(auth.PermAlertsRead, nil)(http.HandlerFunc(s.handleGetAlert)))
	mux.Handle("POST /api/v1/alerts/silences", requirePerm(auth.PermAlertsManage, nil)(http.HandlerFunc(s.handleCreateSilence)))
	mux.Handle("DELETE /api/v1/alerts/silences/{id}", requirePerm(auth.PermAlertsManage, nil)(http.HandlerFunc(s.handleDeleteSilence)))
	mux.Handle("GET /api/v1/alerts/silences", requirePerm(auth.PermAlertsRead, nil)(http.HandlerFunc(s.handleListSilences)))
	mux.Handle("GET /api/v1/alert-deliveries", requirePerm(auth.PermAlertsRead, nil)(http.HandlerFunc(s.handleListAlertDeliveries)))
	mux.Handle("POST /api/v1/alert-channels/{id}/test", requirePerm(auth.PermAlertsManage, nil)(http.HandlerFunc(s.handleTestAlertChannel)))

	// SSE and Control Plane routes (Device Token Protected with IDOR checks)
	mux.Handle("GET /api/v1/devices/{id}/events", requireDevice(http.HandlerFunc(s.deviceEvents)))
	mux.Handle("POST /api/v1/devices/{id}/ack", requireDevice(http.HandlerFunc(s.deviceAck)))
	mux.Handle("GET /api/v1/devices/{id}/keys", requireDevice(http.HandlerFunc(s.deviceKeys)))
	mux.Handle("GET /api/v1/router-monitor", requireSession(http.HandlerFunc(s.readRouterMonitor)))
	mux.Handle("GET /api/v1/router-monitor/events", requireSession(http.HandlerFunc(s.readRouterMonitorEvents)))
	if s.Registry != nil {
		mux.Handle("PUT /api/v1/devices/{id}/router-monitor/{router}", requireDevice(http.HandlerFunc(s.putRouterMonitor)))
		mux.Handle("POST /api/v1/devices/{id}/router-monitor/{router}/events", requireDevice(http.HandlerFunc(s.postRouterMonitorEvents)))
	}
	mux.Handle("PUT /api/v1/devices/{id}/facts", requireDevice(http.HandlerFunc(s.putDeviceFacts)))

	// IPv6 & DDNS Control Plane routes (Permissioned Admin or Device)
	mux.Handle("PUT /api/v1/devices/{id}/network-state", requirePermOrDevice(auth.PermDevicesUpdate, auth.ResolveDeviceFromPath)(http.HandlerFunc(s.putDeviceNetworkState)))
	mux.Handle("GET /api/v1/devices/{id}/network-state", requirePermOrDevice(auth.PermDevicesRead, auth.ResolveDeviceFromPath)(http.HandlerFunc(s.getDeviceNetworkState)))
	mux.Handle("GET /api/v1/devices/{id}/ipv6", requireLoopbackOr(requirePermOrDevice(auth.PermDevicesRead, auth.ResolveDeviceFromPath))(http.HandlerFunc(s.getDeviceIPv6Text)))
	mux.Handle("GET /api/v1/devices/{id}/domain-bindings", requirePerm(auth.PermDevicesRead, auth.ResolveDeviceFromPath)(http.HandlerFunc(s.listDeviceDomainBindings)))
	mux.Handle("POST /api/v1/devices/{id}/domain-bindings/preflight", requirePerm(auth.PermDevicesUpdate, auth.ResolveDeviceFromPath)(http.HandlerFunc(s.preflightDeviceDomainBinding)))
	mux.Handle("POST /api/v1/devices/{id}/domain-bindings", requirePerm(auth.PermDevicesUpdate, auth.ResolveDeviceFromPath)(http.HandlerFunc(s.createDeviceDomainBinding)))
	mux.Handle("POST /api/v1/devices/{id}/domain-bindings/{binding_id}/enable", requirePerm(auth.PermDevicesUpdate, auth.ResolveDeviceFromPath)(http.HandlerFunc(s.enableDeviceDomainBinding)))
	mux.Handle("POST /api/v1/devices/{id}/domain-bindings/{binding_id}/disable", requirePerm(auth.PermDevicesUpdate, auth.ResolveDeviceFromPath)(http.HandlerFunc(s.disableDeviceDomainBinding)))
	mux.Handle("DELETE /api/v1/devices/{id}/domain-bindings/{binding_id}", requirePerm(auth.PermDevicesUpdate, auth.ResolveDeviceFromPath)(http.HandlerFunc(s.deleteDeviceDomainBinding)))
	mux.Handle("PUT /api/v1/devices/{id}/network-prefixes", requireDevice(http.HandlerFunc(s.putRouterPrefixes)))
	mux.Handle("GET /api/v1/networks/{id}/prefixes", requirePerm(auth.PermDevicesRead, nil)(http.HandlerFunc(s.getNetworkPrefixes)))

	// GitHub Credential Sync routes (Admin Protected / Device Protected)
	mux.Handle("POST /api/v1/github/auth/device-code", requirePerm(auth.PermGitHubManage, nil)(http.HandlerFunc(s.githubDeviceCode)))
	mux.Handle("GET /api/v1/github/status", requirePerm(auth.PermGitHubManage, nil)(http.HandlerFunc(s.githubStatus)))
	mux.Handle("POST /api/v1/github/disconnect", requirePerm(auth.PermGitHubManage, nil)(http.HandlerFunc(s.githubDisconnect)))
	mux.HandleFunc("GET /api/v1/github/avatar", s.githubAvatar)
	mux.Handle("POST /api/v1/devices/{id}/github/ssh-key", requireDevice(http.HandlerFunc(s.deviceRegisterGitHubSSHKey)))

	// Server Network Bootstrap routes (Admin Protected)
	mux.Handle("GET /api/v1/server/network", requirePerm(auth.PermInstanceSettingsRead, nil)(http.HandlerFunc(s.getServerNetwork)))
	mux.Handle("GET /api/v1/server/network/candidates", requirePerm(auth.PermInstanceSettingsRead, nil)(http.HandlerFunc(s.getServerNetworkCandidates)))
	mux.Handle("POST /api/v1/server/network/validate", requirePerm(auth.PermInstanceSettingsManage, nil)(http.HandlerFunc(s.validateServerNetwork)))
	mux.Handle("PUT /api/v1/server/network", requirePerm(auth.PermInstanceSettingsManage, nil)(http.HandlerFunc(s.putServerNetwork)))
	mux.Handle("GET /api/v1/server/ipv6", requireLoopbackOr(requirePerm(auth.PermInstanceSettingsRead, nil))(http.HandlerFunc(s.getServerIPv6Text)))
	mux.Handle("GET /api/v1/server/domain-bindings", requirePerm(auth.PermInstanceSettingsRead, nil)(http.HandlerFunc(s.listServerDomainBindings)))
	mux.Handle("POST /api/v1/server/domain-bindings/preflight", requirePerm(auth.PermInstanceSettingsManage, nil)(http.HandlerFunc(s.preflightServerDomainBinding)))
	mux.Handle("POST /api/v1/server/domain-bindings", requirePerm(auth.PermInstanceSettingsManage, nil)(http.HandlerFunc(s.createServerDomainBinding)))
	mux.Handle("POST /api/v1/server/domain-bindings/{binding_id}/enable", requirePerm(auth.PermInstanceSettingsManage, nil)(http.HandlerFunc(s.enableServerDomainBinding)))
	mux.Handle("POST /api/v1/server/domain-bindings/{binding_id}/disable", requirePerm(auth.PermInstanceSettingsManage, nil)(http.HandlerFunc(s.disableServerDomainBinding)))
	mux.Handle("DELETE /api/v1/server/domain-bindings/{binding_id}", requirePerm(auth.PermInstanceSettingsManage, nil)(http.HandlerFunc(s.deleteServerDomainBinding)))

	return withCORS(s.fileCredentialBoundary(mux))
}

func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Forwarded-Proto, Idempotency-Key")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func normalizeProtocols(in []int) []int {
	seen := map[int]bool{}
	out := make([]int, 0, len(in))
	for _, v := range in {
		if v > 0 && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Ints(out)
	return out
}

func (s *Server) indexPage(w http.ResponseWriter, r *http.Request) {
	handler := s.uiHandler
	if handler == nil {
		handler = ui.Handler()
	}
	req := r.Clone(r.Context())
	urlCopy := *r.URL
	urlCopy.Path = "/"
	urlCopy.RawPath = ""
	req.URL = &urlCopy
	handler.ServeHTTP(w, req)
}

func (s *Server) adminKey(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, 200, map[string]string{"public_key": s.AdminPublicKey})
}

func statusError(w http.ResponseWriter, err error) {
	if errors.Is(err, registry.ErrNotFound) {
		http.Error(w, "not found", 404)
	} else {
		http.Error(w, "internal error", 500)
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// RedactedRequest 格式化 HTTP 请求信息并自动对 Authorization 头中的令牌脱敏，用于安全日志输出。
func RedactedRequest(r *http.Request) string {

	return r.Method + " " + r.URL.Path + " authorization=" + strings.Repeat("*", len(r.Header.Get("Authorization")))
}
