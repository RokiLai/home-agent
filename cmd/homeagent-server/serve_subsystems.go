package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"homeagent/internal/alerting"
	"homeagent/internal/alerting/webhook"
	"homeagent/internal/auth"
	"homeagent/internal/broker"
	"homeagent/internal/command"
	"homeagent/internal/ddns"
	legacycloudflare "homeagent/internal/ddns/providers/cloudflare"
	"homeagent/internal/devicestate"
	"homeagent/internal/domainbinding"
	domaincloudflare "homeagent/internal/domainbinding/cloudflare"
	"homeagent/internal/fileaccess"
	"homeagent/internal/githubrelease"
	"homeagent/internal/health"
	"homeagent/internal/networkaddr"
	"homeagent/internal/prefixstate"
	"homeagent/internal/registry"
	"homeagent/internal/routermonitor"
	"homeagent/internal/servernetwork"
	"homeagent/internal/serverupgrade"
	"homeagent/internal/sshsync"
	"homeagent/internal/store"
	"homeagent/internal/store/consul"
	"homeagent/internal/store/filestore"
	"homeagent/internal/store/mysqlstore"
	"homeagent/internal/upgradeplan"
	"homeagent/internal/versionstatus"
)

func initStorageDriver(c config, logger *slog.Logger) (*mysqlstore.MySQLStore, auth.AuditLogger, error) {
	var auditLogger auth.AuditLogger = auth.NewMemoryAuditLogger(500)
	if c.storageDriver != "mysql" {
		logger.Info("storage_driver_initialized", "driver", "file", "data_dir", c.dataDir)
		return nil, auditLogger, nil
	}

	mysqlDSN := c.mysqlDSN
	if mysqlDSN == "" && c.consulService != "" {
		consulResolver := consul.NewResolver(c.consulAddr, 3*time.Second)
		dsn, err := consulResolver.BuildMySQLDSN(context.Background(), c.consulService, env("HOMEAGENT_MYSQL_USER", "homeagent"), os.Getenv("HOMEAGENT_MYSQL_PASSWORD"), env("HOMEAGENT_MYSQL_DATABASE", "homeagent"), "")
		if err != nil {
			return nil, nil, fmt.Errorf("consul resolve mysql service failed: %w", err)
		}
		mysqlDSN = dsn
		logger.Info("consul_resolved_mysql_dsn_successfully", "service", c.consulService)
	}
	if mysqlDSN == "" {
		return nil, nil, errors.New("storage driver 'mysql' requires HOMEAGENT_MYSQL_DSN or HOMEAGENT_CONSUL_MYSQL_SERVICE")
	}

	ms, err := mysqlstore.NewMySQLStore(mysqlstore.Config{DSN: mysqlDSN})
	if err != nil {
		return nil, nil, fmt.Errorf("init mysql store: %w", err)
	}

	// 检查并执行自动迁移（若 MySQL 为空且本地存在旧 json 文件）
	authPath := filepath.Join(c.dataDir, "auth.json")
	devicesPath := filepath.Join(c.dataDir, "devices.json")
	if fs, err := filestore.NewFileStore(authPath, devicesPath); err == nil {
		migrated, migErr := store.AutoMigrateFileStoreToMySQL(context.Background(), fs, fs, ms, ms, authPath, devicesPath)
		if migErr != nil {
			logger.Warn("mysql_auto_migration_warning", "error", migErr)
		} else if migrated {
			logger.Info("mysql_auto_migrated_from_filestore_successfully")
		}
	}
	logger.Info("storage_driver_initialized", "driver", "mysql")
	return ms, ms.AsAuditLogger(), nil
}

type authControlPlaneBundle struct {
	sessionMgr           *auth.SessionManager
	fileAccess           *fileaccess.Service
	enrollmentMgr        *auth.EnrollmentManager
	controlPlane         *store.ControlPlaneService
	domainBindingService *domainbinding.Service
	domainBindingConfig  domainbinding.ConfigResult
}

func initSessionAndControlPlane(c config, r *registry.Registry, ms *mysqlstore.MySQLStore, logger *slog.Logger) (*authControlPlaneBundle, error) {
	sessionMgr, err := auth.NewSessionManager(filepath.Join(c.dataDir, "auth.json"))
	if err != nil {
		return nil, fmt.Errorf("init session manager: %w", err)
	}

	if ms != nil {
		if err := syncMySQLUsers(c.dataDir, sessionMgr, ms, logger); err != nil {
			return nil, err
		}
	}

	adminUser := c.adminUser
	if adminUser == "" {
		adminUser = "admin"
	}
	if c.adminPass != "" {
		created, err := sessionMgr.InitAdminBootstrap(adminUser, c.adminPass)
		if err != nil {
			logger.Warn("failed_to_bootstrap_admin_user", "error", err)
		} else if created {
			logger.Info("admin_user_bootstrap_initialized", "username", adminUser)
		} else {
			logger.Info("admin_user_already_exists_preserving_password", "username", adminUser)
		}
	} else if !sessionMgr.HasAdmin() {
		randPass, _ := auth.GenerateSecureToken("admin_", 8)
		_, _ = sessionMgr.InitAdminBootstrap(adminUser, randPass)
		logger.Info("admin_user_bootstrap_created", "username", adminUser, "password", randPass, "hint", "Please login and change your password in the Web Console")
	}

	fileAccess, fileAccessErr := openFileAccess(filepath.Join(c.dataDir, "file-access-tokens.json"), sessionMgr)
	if fileAccessErr != nil {
		logger.Error("file_token_initialization_failed", "error", fileAccessErr)
	}

	enrollmentMgr, err := auth.LoadEnrollmentManagerReadOnly(filepath.Join(c.dataDir, "enrollment.json"))
	if err != nil {
		return nil, fmt.Errorf("init enrollment manager: %w", err)
	}

	var controlPlaneRepository store.ControlPlaneRepository
	if ms != nil {
		controlPlaneRepository = ms.ControlPlaneRepository()
	} else {
		controlPlaneRepository, err = filestore.OpenControlPlane(filepath.Join(c.dataDir, "control-plane.json"))
		if err != nil {
			return nil, fmt.Errorf("initialize control plane: %w", err)
		}
	}
	controlPlane := store.NewControlPlaneService(controlPlaneRepository)
	domainBindingService := domainbinding.NewService(controlPlane, nil)
	if recovered, recoverErr := domainBindingService.Recover(context.Background()); recoverErr != nil {
		return nil, fmt.Errorf("recover domain binding reconcile queue: %w", recoverErr)
	} else if len(recovered) > 0 {
		logger.Info("domain_binding_reconcile_queue_recovered", "tasks", len(recovered))
	}
	domainBindingConfig := domainbinding.LoadConfig(filepath.Join(c.dataDir, "cloudflare-ddns.json"))
	if !domainBindingConfig.Enabled {
		logger.Warn("cloudflare_domain_binding_disabled", "state", domainBindingConfig.State, "diagnostic", domainBindingConfig.Diagnostic)
	}
	if err := controlPlane.ImportLegacy(context.Background(), r.List(), r.AllGrants(), enrollmentMgr.ExportActiveTokens()); err != nil {
		return nil, fmt.Errorf("migrate legacy control plane state: %w", err)
	}
	controlPlaneDevices, controlPlaneGrants, err := controlPlane.RegistryState(context.Background())
	if err != nil {
		return nil, fmt.Errorf("load control plane devices: %w", err)
	}
	r.AttachControlPlane(controlPlane, controlPlaneDevices, controlPlaneGrants)
	if err := finalizeControlPlaneMigration(c.dataDir); err != nil {
		return nil, fmt.Errorf("finalize control plane migration: %w", err)
	}

	return &authControlPlaneBundle{
		sessionMgr:           sessionMgr,
		fileAccess:           fileAccess,
		enrollmentMgr:        enrollmentMgr,
		controlPlane:         controlPlane,
		domainBindingService: domainBindingService,
		domainBindingConfig:  domainBindingConfig,
	}, nil
}

type networkDDNSBundle struct {
	devStateSvc              *devicestate.Service
	prefixStateSvc           *prefixstate.Service
	ddnsSvc                  *ddns.Service
	serverNetworkCoord       *servernetwork.Coordinator
	serverIPv6Collector      *servernetwork.Collector
	domainBindingCoordinator *domainbinding.Coordinator
}

func initNetworkAndDDNS(c config, r *registry.Registry, authCP *authControlPlaneBundle, logger *slog.Logger) (*networkDDNSBundle, error) {
	deviceStateStore, err := devicestate.OpenFileStore(filepath.Join(c.dataDir, "device-network-state.json"))
	if err != nil {
		return nil, fmt.Errorf("initialize device network state: %w", err)
	}
	prefixStateStore, err := prefixstate.OpenFileStore(filepath.Join(c.dataDir, "router-prefix-state.json"))
	if err != nil {
		return nil, fmt.Errorf("initialize router prefix state: %w", err)
	}
	devStateSvc := devicestate.NewService(deviceStateStore)
	prefixStateSvc := prefixstate.NewService(prefixStateStore)

	var ddnsSvc *ddns.Service
	var cfClient *legacycloudflare.Client
	cfToken := os.Getenv("HOMEAGENT_CLOUDFLARE_TOKEN")
	cfZoneID := os.Getenv("HOMEAGENT_CLOUDFLARE_ZONE_ID")
	if cfToken != "" {
		var err error
		cfClient, err = legacycloudflare.NewClient(legacycloudflare.Config{
			APIToken: cfToken,
			ZoneID:   cfZoneID,
		})
		if err != nil {
			logger.Error("failed_to_init_cloudflare_client", "error", err)
		} else {
			ddnsCfg := ddns.Config{
				Enabled:  true,
				Networks: make(map[string]ddns.NetworkConfig),
				Devices:  make(map[string]ddns.DeviceConfig),
			}
			netID := env("HOMEAGENT_DDNS_NETWORK_ID", "home")
			routerID := os.Getenv("HOMEAGENT_DDNS_ROUTER_ID")
			if routerID != "" {
				ddnsCfg.Networks[netID] = ddns.NetworkConfig{
					RouterDeviceID: routerID,
					PrefixStateTTL: 15 * time.Minute,
				}
			}
			targetDevID := os.Getenv("HOMEAGENT_DDNS_DEVICE_ID")
			record := os.Getenv("HOMEAGENT_DDNS_RECORD")
			if targetDevID != "" && record != "" {
				ddnsCfg.Devices[targetDevID] = ddns.DeviceConfig{
					NetworkID: netID,
					Record:    record,
				}
			}
			ddnsSvc = ddns.NewService(ddnsCfg, devStateSvc, prefixStateSvc, cfClient, logger)
		}
	}

	var serverNetworkCoord *servernetwork.Coordinator
	serverIPv6Collector := servernetwork.NewAutoCollector(networkaddr.NewDefaultProvider())
	var domainBindingCoordinator *domainbinding.Coordinator
	if authCP.domainBindingConfig.Enabled && authCP.domainBindingConfig.Config != nil {
		provider, providerErr := domaincloudflare.New(domaincloudflare.Config{
			APIToken:      authCP.domainBindingConfig.Config.Token(),
			ZoneID:        authCP.domainBindingConfig.Config.ZoneID,
			ManagedSuffix: authCP.domainBindingConfig.Config.ManagedSuffix,
		})
		if providerErr != nil {
			return nil, fmt.Errorf("initialize domain binding cloudflare provider: %w", providerErr)
		}
		authCP.domainBindingService.AttachProvider(provider)
		domainBindingCoordinator = domainbinding.NewCoordinator(authCP.domainBindingService, provider, bindingSourceResolver{
			devices:    devStateSvc,
			server:     serverIPv6Collector,
			users:      authCP.sessionMgr,
			authorizer: auth.NewAuthorizer(r),
		})
	}
	if cfClient != nil {
		stateStore := servernetwork.NewFileStateStore(c.dataDir)
		enabled := c.serverIPv6SelfUpdate
		records := strings.Split(c.serverDDNSRecords, ",")
		configVersion := int64(1)

		if persistedCfg, err := stateStore.LoadConfig(); err == nil && persistedCfg != nil {
			enabled = persistedCfg.Enabled
			if len(persistedCfg.Records) > 0 {
				records = persistedCfg.Records
			}
			if persistedCfg.Version > 0 {
				configVersion = persistedCfg.Version
			}
		}

		coord, err := servernetwork.NewCoordinator(servernetwork.Config{
			Enabled:    enabled,
			Records:    records,
			Version:    configVersion,
			Interval:   c.serverDDNSInterval,
			Debounce:   c.serverDDNSDebounce,
			MaxBackoff: 60 * time.Second,
			TTL:        300,
			ConflictChecker: func(recs []string) error {
				targetDevID := os.Getenv("HOMEAGENT_DDNS_DEVICE_ID")
				devRecord := os.Getenv("HOMEAGENT_DDNS_RECORD")
				if targetDevID != "" && devRecord != "" {
					for _, r := range recs {
						if strings.EqualFold(strings.TrimSpace(r), strings.TrimSpace(devRecord)) {
							return fmt.Errorf("ownership conflict: record %s is already managed by device DDNS", r)
						}
					}
				}
				return nil
			},
		}, serverIPv6Collector, cfClient, stateStore, logger)
		if err != nil {
			logger.Warn("init_server_ipv6_coordinator_failed", "error", err)
		} else {
			serverNetworkCoord = coord
		}
	}

	return &networkDDNSBundle{
		devStateSvc:              devStateSvc,
		prefixStateSvc:           prefixStateSvc,
		ddnsSvc:                  ddnsSvc,
		serverNetworkCoord:       serverNetworkCoord,
		serverIPv6Collector:      serverIPv6Collector,
		domainBindingCoordinator: domainBindingCoordinator,
	}, nil
}

func initHealthAndAlerting(c config, r *registry.Registry, eventBroker *broker.Broker, syncer *sshsync.Controller, pub string, netBundle *networkDDNSBundle, commandRepo command.Repository, versionStatusSvc *versionstatus.Service, logger *slog.Logger) (*health.Service, *alerting.Service, error) {
	adapters := &serverHealthAdapters{
		reg:           r,
		broker:        eventBroker,
		syncer:        syncer,
		aclPath:       filepath.Join(c.dataDir, "acl.yaml"),
		adminPub:      pub,
		devState:      netBundle.devStateSvc,
		prefixState:   netBundle.prefixStateSvc,
		ddnsSvc:       netBundle.ddnsSvc,
		cmdRepo:       commandRepo,
		versionStatus: versionStatusSvc,
	}

	healthRepo, err := health.NewFileRepository(filepath.Join(c.dataDir, "health"))
	if err != nil {
		return nil, nil, fmt.Errorf("init health repository: %w", err)
	}
	healthSvc := health.NewService(health.ServiceConfig{
		Config:      health.DefaultEvaluatorConfig(),
		Repo:        healthRepo,
		FactsPort:   adapters,
		SSHPort:     adapters,
		DDNSPort:    adapters,
		CmdPort:     adapters,
		VersionPort: adapters,
	})

	alertRepo, err := alerting.NewFileRepository(filepath.Join(c.dataDir, "alerting"))
	if err != nil {
		return nil, nil, fmt.Errorf("init alerting repository: %w", err)
	}
	alertingSvc := alerting.NewService(alerting.ServiceConfig{
		Repo:         alertRepo,
		NameResolver: &serverNameResolver{reg: r},
	})

	webhookURL := os.Getenv("HOMEAGENT_WEBHOOK_URL")
	webhookSecret := os.Getenv("HOMEAGENT_WEBHOOK_SECRET")
	if webhookURL != "" {
		if len([]byte(webhookSecret)) < 32 {
			logger.Error("webhook_alert_channel_disabled_invalid_secret", "hint", "HOMEAGENT_WEBHOOK_SECRET must be at least 32 bytes")
		} else {
			whChannel, whErr := webhook.NewChannel(webhook.Config{
				ID:        "default-webhook",
				URL:       webhookURL,
				Secret:    webhookSecret,
				Timeout:   5 * time.Second,
				AllowHTTP: strings.HasPrefix(webhookURL, "http://127.0.0.1") || strings.HasPrefix(webhookURL, "http://localhost"),
			})
			if whErr == nil {
				alertingSvc.RegisterChannel(whChannel)
				logger.Info("webhook_alert_channel_registered", "url", webhookURL)
			} else {
				logger.Warn("failed_to_register_webhook_channel", "error", whErr)
			}
		}
	}

	if err := alertingSvc.RecoverPendingRetries(context.Background()); err != nil {
		logger.Warn("failed_to_recover_pending_alert_retries", "error", err)
	}

	healthSvc.RegisterListener(func(ctx context.Context, events []health.HealthEvent) {
		alertingSvc.HandleHealthEvents(ctx, events)
	})

	return healthSvc, alertingSvc, nil
}

func attachUpgradePlanExpiryHook(commandService *command.Service, upgradePlans *upgradeplan.Service) {
	commandService.SetOnExpired(func(c command.Command) {
		if c.Kind != command.KindUpgrade || c.DeviceID == "" {
			return
		}
		for attempt := 0; attempt < 3; attempt++ {
			activePlan, planErr := upgradePlans.GetActivePlanByDevice(c.DeviceID)
			if planErr != nil || !activePlan.MatchesCommand(string(c.ID)) {
				return
			}
			_, tErr := upgradePlans.TransitionStage(activePlan.PlanID, activePlan.Revision, upgradeplan.StageFailed, "command_timeout")
			if tErr == nil || errors.Is(tErr, upgradeplan.ErrInvalidPlanTransition) || errors.Is(tErr, upgradeplan.ErrPlanNotFound) {
				return
			}
			if !errors.Is(tErr, upgradeplan.ErrPlanConflict) {
				return
			}
		}
	})
}

func buildServerUpgradeRunner(c config, releaseClient *githubrelease.Client, logger *slog.Logger, stop context.CancelFunc) func(context.Context, string) error {
	if !checkServerSupervised() {
		return nil
	}
	return func(upgradeCtx context.Context, targetVersion string) error {
		res, err := serverupgrade.PerformServerSelfUpgrade(upgradeCtx, serverupgrade.Options{
			TargetVersion: targetVersion,
			Repo:          c.githubRepo,
			MirrorPrefix:  c.githubMirrorPrefix,
			Client:        releaseClient,
			RestartCallback: func() error {
				logger.Info("server_upgrade_triggering_restart", "target_version", targetVersion)
				stop()
				return nil
			},
		})
		if err != nil {
			return err
		}
		if !res.Updated {
			return serverupgrade.ErrAlreadyAtTargetVersion
		}
		return nil
	}
}

func initRouterMonitor(dataDir string) (*routermonitor.Latest, *routermonitor.EventStore, string, string) {
	monitorAgent, monitorID := os.Getenv("HOMEAGENT_ROUTER_MONITOR_AGENT"), os.Getenv("HOMEAGENT_ROUTER_MONITOR_ID")
	var monitor *routermonitor.Latest
	var routerEvents *routermonitor.EventStore
	if monitorAgent != "" && monitorID != "" {
		binding := sha256.Sum256([]byte(monitorAgent + "\x00" + monitorID))
		monitor = routermonitor.NewLatest(filepath.Join(dataDir, fmt.Sprintf("router-monitor-%x.json", binding)))
		routerEvents = routermonitor.NewEventStore(dataDir, monitorAgent, monitorID)
	}
	return monitor, routerEvents, monitorAgent, monitorID
}

func startVersionStatusRefreshLoop(ctx context.Context, versionStatusSvc *versionstatus.Service, logger *slog.Logger) {
	go func() {
		refresh := func() {
			for _, component := range []githubrelease.Component{githubrelease.ComponentServer, githubrelease.ComponentAgent} {
				if ctx.Err() != nil {
					return
				}
				if _, refreshErr := versionStatusSvc.Refresh(ctx, component, true); refreshErr != nil {
					if errors.Is(refreshErr, context.Canceled) {
						return
					}
					logger.Warn("version_channel_refresh_failed", "component", component, "error", refreshErr)
				}
			}
		}
		refresh()
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				for _, component := range []githubrelease.Component{githubrelease.ComponentServer, githubrelease.ComponentAgent} {
					if ctx.Err() != nil {
						return
					}
					if versionStatusSvc.Due(component) {
						if _, refreshErr := versionStatusSvc.Refresh(ctx, component, true); refreshErr != nil {
							if errors.Is(refreshErr, context.Canceled) {
								return
							}
							logger.Warn("version_channel_retry_failed", "component", component, "error", refreshErr)
						}
					}
				}
			}
		}
	}()
}
