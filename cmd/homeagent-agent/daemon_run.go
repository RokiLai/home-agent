package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"homeagent/internal/daemon"
	"homeagent/internal/routermonitor"
)

// runDaemon 启动 Agent 守护进程，监听操作系统信号并维持与服务端的 SSE 长连接和 IPv6 地址变动监听。
func runDaemon(args []string) error {

	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runDaemonWithContext(ctx, args, logger)
}

func runDaemonWithContext(ctx context.Context, args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	server := fs.String("server", os.Getenv("HOMEAGENT_SERVER"), "HomeAgent server URL")
	token := fs.String("token", os.Getenv("HOMEAGENT_JOIN_TOKEN"), "join token or device token")
	deviceID := fs.String("device-id", "", "Device ID (defaults to auto-detected local device ID)")
	configPath := fs.String("config", os.Getenv("HOMEAGENT_DEVICE_CONFIG"), "Path to device.json state file")
	authKeys := fs.String("authorized-keys", "", "Path to authorized_keys file")
	githubKey := fs.String("github-key", os.Getenv("HOMEAGENT_GITHUB_KEY"), "Path to GitHub SSH private key")
	ghHosts := fs.String("gh-hosts", os.Getenv("HOMEAGENT_GH_HOSTS"), "Path to gh CLI hosts.yml")
	sshConfig := fs.String("ssh-config", os.Getenv("HOMEAGENT_SSH_CONFIG"), "Path to SSH config")
	networkID := fs.String("network-id", envOrDefault("HOMEAGENT_NETWORK_ID", "home"), "Network ID for IPv6/DDNS")
	iface := fs.String("interface", os.Getenv("HOMEAGENT_INTERFACE"), "Interface name to monitor (defaults to auto)")
	isRouter := fs.Bool("router", os.Getenv("HOMEAGENT_ROUTER") == "true", "Run as router agent reporting OpenWrt prefixes")
	ipv6Report := fs.Bool("ipv6-report", true, "Enable IPv6 / prefix reporting")
	sshUser := fs.String("ssh-user", os.Getenv("HOMEAGENT_SSH_USER"), "SSH user override")
	sshPort := fs.Int("ssh-port", 0, "SSH port override")

	if err := fs.Parse(args); err != nil {
		return err
	}

	var serverURLs []string
	cfgPath := *configPath
	if cfgPath == "" {
		cfgPath = getDeviceConfigPath()
	}
	var cfgSSHUser string
	var cfgSSHPort int
	if devCfg, err := loadDeviceConfig(cfgPath); err == nil && devCfg != nil {
		if len(devCfg.ServerURLs) > 0 {
			serverURLs = append(serverURLs, devCfg.ServerURLs...)
		} else if devCfg.ServerURL != "" {
			serverURLs = append(serverURLs, devCfg.ServerURL)
		}
		if *token == "" && devCfg.DeviceToken != "" {
			*token = devCfg.DeviceToken
		}
		if *deviceID == "" && devCfg.DeviceID != "" {
			*deviceID = devCfg.DeviceID
		}
		cfgSSHUser = devCfg.SSHUser
		cfgSSHPort = devCfg.SSHPort
	}

	if *server != "" {
		serverURLs = append(splitAndNormalizeURLs(*server), serverURLs...)
	}
	serverURLs = splitAndNormalizeURLs(serverURLs...)

	if len(serverURLs) == 0 || *token == "" {
		return errors.New("--server and --token (or configured device.json) are required")
	}

	devID := *deviceID
	if devID == "" {
		d, _, err := localDevice("", 22)
		if err != nil {
			return fmt.Errorf("detect local device: %w", err)
		}
		devID = d.ID
	}

	d, err := daemon.New(daemon.Config{
		ServerURLs:         serverURLs,
		Token:              *token,
		DeviceID:           devID,
		AuthorizedKeysPath: *authKeys,
		GitHubKeyPath:      *githubKey,
		GHHostsPath:        *ghHosts,
		SSHConfigPath:      *sshConfig,
		CommandLedgerPath:  filepath.Join(filepath.Dir(cfgPath), "command-ledger.json"),
		Logger:             logger,
	})
	if err != nil {
		return err
	}

	finalSSHUser := *sshUser
	if finalSSHUser == "" {
		finalSSHUser = cfgSSHUser
	}
	finalSSHPort := *sshPort
	if finalSSHPort <= 0 {
		finalSSHPort = cfgSSHPort
	}
	if finalSSHPort <= 0 {
		finalSSHPort = 22
	}

	revStore := newRevisionStore(filepath.Dir(cfgPath))
	if *ipv6Report {
		if *isRouter {
			startRouterPrefixReporter(ctx, serverURLs, d.GetActiveServerURL, *token, devID, *networkID, *iface, revStore, logger)
		} else {
			startIPv6Reporter(ctx, serverURLs, d.GetActiveServerURL, *token, devID, *networkID, *iface, revStore, logger)
		}
	}
	collector, monitorErr := routermonitor.NewCollector(
		os.Getenv("HOMEAGENT_ROUTER_MONITOR_MODE"), os.Getenv("HOMEAGENT_ROUTER_MONITOR_SSH_HOST"),
		os.Getenv("HOMEAGENT_ROUTER_MONITOR_ID"), devID,
	)
	if monitorErr != nil {
		logger.Warn("router_monitor_configuration_invalid", "error", monitorErr)
	} else if collector.RouterID != "" {
		go func() {
			ticker := time.NewTicker(time.Minute)
			defer ticker.Stop()
			var currentGen string
			var currentCursor int64

			for ctx.Err() == nil {
				server := d.GetActiveServerURL()
				if server == "" && len(serverURLs) > 0 {
					server = serverURLs[0]
				}

				// 1. 采集并上报状态快照
				report := collector.Collect(ctx)
				if err := routermonitor.Publish(ctx, server, devID, collector.RouterID, *token, report); err != nil {
					logger.Warn("router_monitor_upload_failed", "error", err)
				}

				// 2. 采集并上报恢复事件批次（串行采集会话）
				currentGen, currentCursor = syncRouterMonitorEvents(
					ctx,
					collector.CollectEvents,
					func(pubCtx context.Context, batch routermonitor.EventBatch) (int64, error) {
						return routermonitor.PublishEvents(pubCtx, server, devID, collector.RouterID, *token, batch)
					},
					currentGen,
					currentCursor,
					logger,
				)

				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		}()
	}

	startDeviceFactsReporter(ctx, serverURLs, d.GetActiveServerURL, *token, devID, finalSSHUser, finalSSHPort, logger)

	return d.Run(ctx)
}

func syncRouterMonitorEvents(
	ctx context.Context,
	collect func(context.Context, string, int64, int) (routermonitor.EventBatch, error),
	publish func(context.Context, routermonitor.EventBatch) (int64, error),
	currentGen string,
	currentCursor int64,
	logger *slog.Logger,
) (string, int64) {
	batch, err := collect(ctx, currentGen, currentCursor, 64)
	if err != nil {
		if logger != nil {
			logger.Warn("router_events_collect_failed", "generation", currentGen, "cursor", currentCursor, "error", err)
		}
		return currentGen, currentCursor
	}
	if len(batch.Events) == 0 {
		if currentGen != "" && batch.Generation != "" && batch.Generation != currentGen {
			return batch.Generation, 0
		}
		return currentGen, currentCursor
	}
	ack, pubErr := publish(ctx, batch)
	if pubErr == nil {
		return batch.Generation, ack
	}
	if errors.Is(pubErr, routermonitor.ErrGapDetected) {
		if logger != nil {
			logger.Warn("router_events_gap_detected_resetting_cursor", "generation", currentGen, "cursor", currentCursor, "error", pubErr)
		}
		return "", 0
	}
	if logger != nil {
		logger.Warn("router_events_upload_failed", "error", pubErr)
	}
	return currentGen, currentCursor
}

func envOrDefault(key, fallback string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return fallback
}

func runService(args []string) error {
	if len(args) < 1 {
		return errors.New("usage: homeagent-agent service <install|uninstall|start|stop|status> [flags]")
	}
	action := args[0]
	fs := flag.NewFlagSet("service", flag.ContinueOnError)
	server := fs.String("server", os.Getenv("HOMEAGENT_SERVER"), "HomeAgent server URL")
	token := fs.String("token", os.Getenv("HOMEAGENT_JOIN_TOKEN"), "join token")
	binary := fs.String("binary", "", "Path to homeagent-agent binary")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	if devCfg, err := loadDeviceConfig(""); err == nil && devCfg != nil {
		if *server == "" {
			if len(devCfg.ServerURLs) > 0 {
				*server = strings.Join(devCfg.ServerURLs, ",")
			} else if devCfg.ServerURL != "" {
				*server = devCfg.ServerURL
			}
		}
		if *token == "" && devCfg.DeviceToken != "" {
			*token = devCfg.DeviceToken
		}
	}

	mgr, err := daemon.NewServiceManager(*binary, *server, *token)
	if err != nil {
		return err
	}

	switch action {
	case "install":
		if *server == "" || *token == "" {
			return errors.New("--server and --token are required to install service")
		}
		if err := mgr.Install(); err != nil {
			return fmt.Errorf("install service: %w", err)
		}
		fmt.Println("service installed successfully")
		return nil
	case "uninstall":
		if err := mgr.Uninstall(); err != nil {
			return fmt.Errorf("uninstall service: %w", err)
		}
		fmt.Println("service uninstalled successfully")
		return nil
	case "start":
		if err := mgr.Start(); err != nil {
			return fmt.Errorf("start service: %w", err)
		}
		fmt.Println("service started")
		return nil
	case "stop":
		if err := mgr.Stop(); err != nil {
			return fmt.Errorf("stop service: %w", err)
		}
		fmt.Println("service stopped")
		return nil
	case "status":
		status, err := mgr.Status()
		if err != nil {
			return fmt.Errorf("service status: %w", err)
		}
		fmt.Println(status)
		return nil
	default:
		return fmt.Errorf("unknown service action: %s", action)
	}
}

// localDevice 探测宿主机环境，构造设备注册元数据对象及私钥存放路径。
