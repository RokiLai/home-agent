package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"strings"
	"time"

	"homeagent/internal/networkaddr"
	"homeagent/internal/prefixstate"
)

type networkReportConfig struct {
	ctx             context.Context
	client          *http.Client
	serverURLs      []string
	getActiveServer func() string
	token           string
	deviceID        string
	networkID       string
	reportType      string
	endpointPath    string
	buildPayload    func(rev uint64, observedAt time.Time) (any, error)
	store           *revisionStore
	logger          *slog.Logger
}

func maxUint64(a, b uint64) uint64 {
	if a > b {
		return a
	}
	return b
}

func sendNetworkReport(cfg networkReportConfig) error {
	key := revisionKey{
		ReportType: cfg.reportType,
		DeviceID:   cfg.deviceID,
		NetworkID:  cfg.networkID,
	}
	rev, err := cfg.store.Allocate(key)
	if err != nil {
		if cfg.logger != nil {
			cfg.logger.Warn("failed_to_allocate_revision", "report_type", cfg.reportType, "error", err)
		}
		return err
	}

	observedAt := time.Now().UTC()
	payloadObj, err := cfg.buildPayload(rev, observedAt)
	if err != nil {
		return err
	}
	bodyBytes, err := json.Marshal(payloadObj)
	if err != nil {
		return err
	}

	backoff := 1 * time.Second
	recovered := false
	var sendErr error

	for attempt := 0; attempt < 5; attempt++ {
		active := ""
		if cfg.getActiveServer != nil {
			active = cfg.getActiveServer()
		}
		var targets []string
		if active != "" {
			targets = append(targets, active)
		}
		for _, u := range cfg.serverURLs {
			if u != active {
				targets = append(targets, u)
			}
		}
		if len(targets) == 0 {
			targets = []string{"http://127.0.0.1:8080"}
		}

		targetIdx := 0
		for targetIdx < len(targets) {
			targetURL := targets[targetIdx]
			targetIdx++

			reqURL := fmt.Sprintf("%s%s", strings.TrimRight(targetURL, "/"), cfg.endpointPath)
			req, err := http.NewRequestWithContext(cfg.ctx, http.MethodPut, reqURL, bytes.NewReader(bodyBytes))
			if err != nil {
				sendErr = err
				continue
			}
			req.Header.Set("Authorization", "Bearer "+cfg.token)
			req.Header.Set("Content-Type", "application/json")

			resp, err := cfg.client.Do(req)
			if err != nil {
				sendErr = err
				continue
			}

			respBody, _ := io.ReadAll(http.MaxBytesReader(nil, resp.Body, 64*1024))
			_ = resp.Body.Close()

			if resp.StatusCode < 400 {
				if cfg.logger != nil {
					cfg.logger.Info("network_report_succeeded", "report_type", cfg.reportType, "server", targetURL, "revision", rev)
				}
				return nil
			}

			if resp.StatusCode == http.StatusConflict {
				ct := resp.Header.Get("Content-Type")
				if strings.HasPrefix(ct, "application/json") && !recovered {
					var conflict struct {
						Error            string `json:"error"`
						CurrentRevision  uint64 `json:"current_revision"`
						ReceivedRevision uint64 `json:"received_revision"`
					}
					if err := json.Unmarshal(respBody, &conflict); err == nil {
						if (conflict.Error == "revision_conflict" || conflict.Error == "revision_content_mismatch") &&
							conflict.ReceivedRevision == rev &&
							conflict.CurrentRevision >= conflict.ReceivedRevision &&
							conflict.CurrentRevision > 0 &&
							maxUint64(rev, conflict.CurrentRevision) < math.MaxUint64 {

							nextRev, advErr := cfg.store.AdvanceAfterConflict(key, conflict.CurrentRevision)
							if advErr == nil {
								recovered = true
								rev = nextRev
								observedAt = time.Now().UTC()
								newPayload, pErr := cfg.buildPayload(rev, observedAt)
								if pErr == nil {
									bodyBytes, _ = json.Marshal(newPayload)
									targetIdx = 0
									continue
								}
							}
						}
					}
				}
			}

			sendErr = fmt.Errorf("HTTP %d from %s", resp.StatusCode, targetURL)
		}

		if cfg.logger != nil {
			cfg.logger.Warn("failed_to_send_network_report_retrying", "report_type", cfg.reportType, "error", sendErr, "retry_in", backoff)
		}

		select {
		case <-cfg.ctx.Done():
			return cfg.ctx.Err()
		case <-time.After(backoff):
			backoff *= 2
		}
	}

	return sendErr
}

func startIPv6Reporter(ctx context.Context, serverURLs []string, getActiveServer func() string, token, deviceID, networkID, iface string, store *revisionStore, logger *slog.Logger) {
	if store == nil {
		store = newRevisionStore(os.TempDir())
	}
	client := &http.Client{Timeout: 5 * time.Second}

	sendReport := func(snapshot []networkaddr.ReportedIPv6Address) {
		mac := localMAC(localAddresses())
		cfg := networkReportConfig{
			ctx:             ctx,
			client:          client,
			serverURLs:      serverURLs,
			getActiveServer: getActiveServer,
			token:           token,
			deviceID:        deviceID,
			networkID:       networkID,
			reportType:      reportTypeDeviceNetworkState,
			endpointPath:    fmt.Sprintf("/api/v1/devices/%s/network-state", deviceID),
			buildPayload: func(rev uint64, observedAt time.Time) (any, error) {
				return map[string]any{
					"network_id":     networkID,
					"revision":       rev,
					"observed_at":    observedAt,
					"ipv6_addresses": snapshot,
					"mac":            mac,
				}, nil
			},
			store:  store,
			logger: logger,
		}
		go func() {
			_ = sendNetworkReport(cfg)
		}()
	}

	watcher := networkaddr.NewWatcher(networkaddr.WatcherConfig{
		Interface:         iface,
		DebounceDuration:  2 * time.Second,
		HeartbeatInterval: 10 * time.Minute,
		Logger:            logger,
		OnSnapshot: func(snapshot []networkaddr.ReportedIPv6Address, changed bool) {
			sendReport(snapshot)
		},
	})

	watcher.Start()
	go func() {
		<-ctx.Done()
		watcher.Stop()
	}()
}

func startRouterPrefixReporter(ctx context.Context, serverURLs []string, getActiveServer func() string, token, routerID, networkID, iface string, store *revisionStore, logger *slog.Logger) {
	if store == nil {
		store = newRevisionStore(os.TempDir())
	}
	client := &http.Client{Timeout: 5 * time.Second}
	provider := prefixstate.NewOpenWrtUbusProvider(iface)

	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()

		var lastPrefixes []prefixstate.ReportedIPv6Prefix

		report := func(force bool) {
			pCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			prefixes, err := provider.GetPrefixes(pCtx)
			cancel()
			if err != nil {
				if logger != nil {
					logger.Warn("failed_to_query_openwrt_prefixes", "error", err)
				}
				return
			}

			changed := !prefixstate.PrefixesEqual(lastPrefixes, prefixes)
			if !changed && !force {
				return
			}
			lastPrefixes = prefixes

			mac := localMAC(localAddresses())
			cfg := networkReportConfig{
				ctx:             ctx,
				client:          client,
				serverURLs:      serverURLs,
				getActiveServer: getActiveServer,
				token:           token,
				deviceID:        routerID,
				networkID:       networkID,
				reportType:      reportTypeRouterPrefixes,
				endpointPath:    fmt.Sprintf("/api/v1/devices/%s/network-prefixes", routerID),
				buildPayload: func(rev uint64, observedAt time.Time) (any, error) {
					return map[string]any{
						"network_id":  networkID,
						"revision":    rev,
						"observed_at": observedAt,
						"prefixes":    prefixes,
						"mac":         mac,
					}, nil
				},
				store:  store,
				logger: logger,
			}
			go func() {
				_ = sendNetworkReport(cfg)
			}()
		}

		// Initial report
		report(true)

		heartbeat := time.NewTicker(10 * time.Minute)
		defer heartbeat.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				report(false)
			case <-heartbeat.C:
				report(true)
			}
		}
	}()
}

// runService 处理 "service" CLI 子命令，管理 Agent 守护服务在操作系统上的安装、卸载、启动、停止及状态查看。
