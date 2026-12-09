// Package main 实现 homeagent-server 服务端核心程序，提供中央控制平面、
// REST/SSE 接口、Web 控制面板 UI、设备持久化注册表、SSH 密钥同步控制器及 DDNS 自动化服务。
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"homeagent/internal/api"
	"homeagent/internal/auth"
	"homeagent/internal/broker"
	"homeagent/internal/command"
	commandfile "homeagent/internal/command/file"
	"homeagent/internal/fileaccess"
	"homeagent/internal/fileshare"
	"homeagent/internal/githubrelease"
	"homeagent/internal/githubsync"
	"homeagent/internal/serverupgrade"
	"homeagent/internal/upgradeplan"
	"homeagent/internal/version"
	"homeagent/internal/versionstatus"
)

const serverUsageLine = "usage: homeagent-server <serve|devices|rename|sync|ssh-test|wake|shutdown|ipv6|upgrade|self-upgrade|backup|restore|version> [flags] [device-id|alias] [alias]"

type cliHandlers struct {
	serve       func(config) error
	list        func(config) error
	rename      func(config, []string) error
	sync        func(config, []string) error
	wake        func(config, []string) error
	shutdown    func(config, []string) error
	ipv6        func(config, []string) error
	upgrade     func(config, []string) error
	selfUpgrade func([]string) error
	backup      func([]string, io.Writer) error
	restore     func([]string, io.Writer) error
}

func defaultCLIHandlers() cliHandlers {
	return cliHandlers{
		serve:       serve,
		list:        list,
		rename:      renameCommand,
		sync:        syncCommand,
		wake:        wakeCommand,
		shutdown:    shutdownCommand,
		ipv6:        ipv6Command,
		upgrade:     upgradeCommand,
		selfUpgrade: selfUpgradeCommand,
		backup:      backupCommand,
		restore:     restoreCommand,
	}
}

func runCLI(args []string, stdout, stderr io.Writer, handlers cliHandlers) int {
	if len(args) < 1 {
		fmt.Fprintln(stderr, serverUsageLine)
		return 2
	}
	subcommand := args[0]
	restArgs := args[1:]
	if subcommand == "version" || subcommand == "-v" || subcommand == "--version" {
		fmt.Fprintf(stdout, "homeagent-server %s (%s/%s)\n", version.GetServer(), runtime.GOOS, runtime.GOARCH)
		return 0
	}
	if subcommand == "self-upgrade" {
		if err := handlers.selfUpgrade(restArgs); err != nil {
			fmt.Fprintln(stderr, "homeagent-server:", err)
			return 1
		}
		return 0
	}
	if subcommand == "backup" {
		if err := handlers.backup(restArgs, stdout); err != nil {
			fmt.Fprintln(stderr, "homeagent-server:", err)
			return 1
		}
		return 0
	}
	if subcommand == "restore" {
		if err := handlers.restore(restArgs, stdout); err != nil {
			fmt.Fprintln(stderr, "homeagent-server:", err)
			return 1
		}
		return 0
	}
	cfg, rest, err := parseConfig(subcommand, restArgs)
	if err != nil {
		fmt.Fprintln(stderr, "homeagent-server:", err)
		return 1
	}
	switch subcommand {
	case "serve":
		err = handlers.serve(cfg)
	case "devices":
		err = handlers.list(cfg)
	case "rename", "alias":
		err = handlers.rename(cfg, rest)
	case "sync", "ssh-test":
		err = handlers.sync(cfg, rest)
	case "wake", "wol":
		err = handlers.wake(cfg, rest)
	case "shutdown", "poweroff":
		err = handlers.shutdown(cfg, rest)
	case "ipv6":
		err = handlers.ipv6(cfg, rest)
	case "upgrade":
		err = handlers.upgrade(cfg, rest)
	default:
		fmt.Fprintln(stderr, serverUsageLine)
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "homeagent-server:", err)
		return 1
	}
	return 0
}

func main() {
	if code := runCLI(os.Args[1:], os.Stdout, os.Stderr, defaultCLIHandlers()); code != 0 {
		os.Exit(code)
	}
}

// serve 初始化后端各子系统（注册表、Broker、DDNS、GitHub 同步、管理员密钥、会话与认领凭据管理器）并启动 HTTP 服务监听。
func serve(c config) error {
	r, syncer, pub, err := components(c)
	if err != nil {
		return err
	}
	if !c.sync {
		syncer = nil
	}
	eventBroker := broker.New()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	commandRepo, err := commandfile.Open(filepath.Join(c.dataDir, "commands.json"))
	if err != nil {
		return fmt.Errorf("init command repository: %w", err)
	}
	commandService := command.NewService(commandRepo, nil)
	deliveryRepo, err := commandfile.OpenDeliveryRepository(filepath.Join(c.dataDir, "deliveries.json"))
	if err != nil {
		return fmt.Errorf("init delivery repository: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fileSharePtr := startFileShareAsync(ctx, filepath.Join(c.dataDir, "files"), defaultFileShareStartupWait, defaultFileShareCleanupInterval, logger, fileshare.Open)
	acceptTimeout := durationEnv("HOMEAGENT_COMMAND_ACCEPT_TIMEOUT", 15*time.Second)
	commandTimeouts := map[command.Kind]command.TimeoutPolicy{
		command.KindSSHKeys:      {Accept: acceptTimeout, Finish: durationEnv("HOMEAGENT_COMMAND_SSH_FINISH_TIMEOUT", time.Minute)},
		command.KindUpgrade:      {Accept: acceptTimeout, Finish: durationEnv("HOMEAGENT_COMMAND_UPGRADE_FINISH_TIMEOUT", 10*time.Minute)},
		command.KindShutdown:     {Accept: acceptTimeout, Finish: durationEnv("HOMEAGENT_COMMAND_SHUTDOWN_FINISH_TIMEOUT", 30*time.Second)},
		command.KindGitHubSync:   {Accept: acceptTimeout, Finish: durationEnv("HOMEAGENT_COMMAND_GITHUB_FINISH_TIMEOUT", 2*time.Minute)},
		command.KindGitHubRevoke: {Accept: acceptTimeout, Finish: durationEnv("HOMEAGENT_COMMAND_GITHUB_FINISH_TIMEOUT", 2*time.Minute)},
	}
	if interrupted, interruptErr := commandService.InterruptNonTerminal(); interruptErr != nil {
		return fmt.Errorf("interrupt incomplete commands: %w", interruptErr)
	} else if interrupted > 0 {
		logger.Info("commands_interrupted_on_startup", "count", interrupted)
	}

	ms, auditLogger, err := initStorageDriver(c, logger)
	if err != nil {
		return err
	}
	if ms != nil {
		defer ms.Close()
	}

	authCP, err := initSessionAndControlPlane(c, r, ms, logger)
	if err != nil {
		return err
	}

	rateLimiter := auth.NewRateLimiter(5, 15*time.Minute)
	hardwareFingerprintKey, err := loadOrCreateHardwareFingerprintKey(c.dataDir)
	if err != nil {
		return fmt.Errorf("initialize hardware fingerprint key: %w", err)
	}

	netBundle, err := initNetworkAndDDNS(c, r, authCP, logger)
	if err != nil {
		return err
	}

	ghSvc, err := githubsync.NewService(c.dataDir, nil, logger)
	if err != nil {
		logger.Warn("failed_to_initialize_github_sync_service", "error", err)
	}
	releaseClient := githubrelease.NewClient(githubrelease.Config{
		Repo:         c.githubRepo,
		MirrorPrefix: c.githubMirrorPrefix,
		TokenFunc: func() string {
			return resolveGitHubToken(ghSvc, c.githubToken)
		},
	})
	versionStatusSvc, err := versionstatus.NewService(
		releaseClient,
		versionstatus.FileRepository{Path: filepath.Join(c.dataDir, "version-status.json")},
		version.GetServer(),
		time.Now,
	)
	if err != nil {
		return fmt.Errorf("initialize version status service: %w", err)
	}

	healthSvc, alertingSvc, err := initHealthAndAlerting(c, r, eventBroker, syncer, pub, netBundle, commandRepo, versionStatusSvc, logger)
	if err != nil {
		return err
	}

	serverUpgradeOperations, err := serverupgrade.LoadOperationManager(filepath.Join(c.dataDir, "server-upgrades.json"), version.GetServer())
	if err != nil {
		return fmt.Errorf("initialize server upgrade operations: %w", err)
	}

	upgradePlans := upgradeplan.NewService()
	attachUpgradePlanExpiryHook(commandService, upgradePlans)

	go runCommandExpiryLoop(ctx, commandService, logger)
	if netBundle.domainBindingCoordinator != nil {
		go netBundle.domainBindingCoordinator.Run(ctx, 30*time.Second)
	}

	serverUpgradeRunner := buildServerUpgradeRunner(c, releaseClient, logger, stop)
	handler := (&api.Server{
		Registry:                 r,
		Broker:                   eventBroker,
		SessionManager:           authCP.sessionMgr,
		FileAccess:               authCP.fileAccess,
		EnrollmentManager:        authCP.enrollmentMgr,
		ControlPlane:             authCP.controlPlane,
		DomainBindings:           authCP.domainBindingService,
		DomainBindingConfig:      authCP.domainBindingConfig,
		RateLimiter:              rateLimiter,
		HardwareFingerprintKey:   hardwareFingerprintKey,
		ACLPath:                  filepath.Join(c.dataDir, "acl.yaml"),
		Token:                    c.token,
		AdminPublicKey:           pub,
		Sync:                     syncer,
		GitHubSyncService:        ghSvc,
		Log:                      logger,
		DownloadsDir:             c.downloads,
		ScriptsDir:               c.scripts,
		PublicURL:                c.publicURL,
		DeviceStateService:       netBundle.devStateSvc,
		PrefixStateService:       netBundle.prefixStateSvc,
		DDNSService:              netBundle.ddnsSvc,
		Commands:                 commandService,
		UpgradePlans:             upgradePlans,
		DeliveryRepo:             deliveryRepo,
		CommandTimeouts:          commandTimeouts,
		Health:                   healthSvc,
		Alerting:                 alertingSvc,
		AuditLogger:              auditLogger,
		UpgradeSource:            c.upgradeSource,
		GitHubRepo:               c.githubRepo,
		GitHubMirrorPrefix:       c.githubMirrorPrefix,
		GitHubReleaseClient:      releaseClient,
		VersionStatus:            versionStatusSvc,
		ServerUpgradeOperations:  serverUpgradeOperations,
		ServerUpgradeRunner:      serverUpgradeRunner,
		ServerIPv6Collector:      netBundle.serverIPv6Collector,
		ServerNetworkCoordinator: netBundle.serverNetworkCoord,
		FileShareProvider:        fileSharePtr.Load,
	}).Handler()
	server := &http.Server{Addr: c.listen, Handler: handler, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 120 * time.Second}
	startVersionStatusRefreshLoop(ctx, versionStatusSvc, logger)
	healthSvc.StartSweep(ctx, 1*time.Minute)

	go func() {
		<-ctx.Done()
		if netBundle.serverNetworkCoord != nil {
			netBundle.serverNetworkCoord.Stop()
		}
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	if syncer != nil {
		go syncer.SyncAll(context.Background())
	}
	if netBundle.ddnsSvc != nil {
		netBundle.ddnsSvc.StartBackgroundSweep(ctx, 1*time.Minute)
	}
	if netBundle.serverNetworkCoord != nil {
		netBundle.serverNetworkCoord.Start(ctx)
	}
	addr := c.listen
	if addr == "" {
		addr = ":http"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	if err := serverUpgradeOperations.FinalizeStartup(); err != nil {
		_ = ln.Close()
		return fmt.Errorf("finalize server upgrade operations: %w", err)
	}
	logger.Info("server_started", "listen", c.listen)
	err = server.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func runCommandExpiryLoop(ctx context.Context, service *command.Service, logger *slog.Logger) {
	if service == nil {
		return
	}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			count, err := service.Expire(128)
			if err != nil {
				logger.Error("command_expiry_sweep_failed", "error", err)
			} else if count > 0 {
				logger.Info("command_expiry_sweep_completed", "expired", count)
			}
		}
	}
}

func openFileAccess(path string, sm *auth.SessionManager) (*fileaccess.Service, error) {
	return fileaccess.Open(path, func(id string) (fileaccess.User, error) {
		u, err := sm.GetUser(id)
		if errors.Is(err, auth.ErrUserNotFound) {
			return fileaccess.User{}, fileaccess.ErrNotFound
		}
		if err != nil {
			return fileaccess.User{}, fileaccess.ErrUnavailable
		}
		return fileaccess.User{ID: u.ID, Version: u.SessionVersion, Active: u.Status == auth.UserStatusActive && u.Role != auth.RoleViewer}, nil
	}, time.Now)
}
