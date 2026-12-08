package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"homeagent/internal/device"
	"homeagent/internal/openwrtagent"
)

type deviceFactsPayload struct {
	OpenWrt                 *device.OpenWrtAgent           `json:"openwrt,omitempty"`
	Hostname                string                         `json:"hostname"`
	MAC                     string                         `json:"mac,omitempty"`
	AgentVersion            string                         `json:"agent_version,omitempty"`
	OS                      string                         `json:"os"`
	Arch                    string                         `json:"arch"`
	SSHUser                 string                         `json:"ssh_user"`
	SSHPort                 int                            `json:"ssh_port"`
	Addresses               []string                       `json:"addresses"`
	ControlProtocols        []int                          `json:"control_protocols,omitempty"`
	UpgradeTransactionID    string                         `json:"upgrade_transaction_id,omitempty"`
	UpgradeFenceRevision    uint64                         `json:"upgrade_fence_revision,omitempty"`
	UpgradeReleaseSequence  uint64                         `json:"upgrade_release_sequence,omitempty"`
	ConfirmedManifestDigest string                         `json:"confirmed_manifest_digest,omitempty"`
	RunningBundleDigest     string                         `json:"running_bundle_digest,omitempty"`
	UpgradeSecurityMode     string                         `json:"upgrade_security_mode,omitempty"`
	Runtime                 *device.RuntimeFacts           `json:"runtime,omitempty"`
	HardwareIdentity        *device.HardwareIdentityReport `json:"hardware_identity,omitempty"`
}

func collectDeviceFacts(sshUser string, port int) (deviceFactsPayload, error) {
	d, _, err := localDevice(sshUser, port)
	if err != nil {
		return deviceFactsPayload{}, err
	}
	return deviceFactsPayload{
		Hostname: d.Hostname, MAC: d.MAC, AgentVersion: d.AgentVersion,
		OS: d.OS, Arch: d.Arch, SSHUser: d.SSHUser, SSHPort: d.SSHPort,
		Addresses:        d.Addresses,
		ControlProtocols: []int{1, 2},
		OpenWrt:          openwrtagent.LocalGoTarget(),
		Runtime:          getSystemRuntimeFacts(),
		HardwareIdentity: collectHardwareIdentity(),
	}, nil
}

func sendDeviceFacts(ctx context.Context, client *http.Client, serverURLs []string, getActiveServer func() string, token, deviceID string, facts deviceFactsPayload) (string, error) {
	target, _, err := sendDeviceFactsWithStatus(ctx, client, serverURLs, getActiveServer, token, deviceID, facts)
	return target, err
}

func sendDeviceFactsWithStatus(ctx context.Context, client *http.Client, serverURLs []string, getActiveServer func() string, token, deviceID string, facts deviceFactsPayload) (string, bool, error) {
	body, err := json.Marshal(facts)
	if err != nil {
		return "", false, err
	}
	active := ""
	if getActiveServer != nil {
		active = getActiveServer()
	}
	targets := make([]string, 0, len(serverURLs)+1)
	if active != "" {
		targets = append(targets, active)
	}
	for _, u := range serverURLs {
		if u != active {
			targets = append(targets, u)
		}
	}
	var lastErr error
	for _, target := range targets {
		reqURL := fmt.Sprintf("%s/api/v1/devices/%s/facts", strings.TrimRight(target, "/"), deviceID)
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPut, reqURL, bytes.NewReader(body))
		if reqErr != nil {
			lastErr = reqErr
			continue
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, reqErr := client.Do(req)
		if reqErr != nil {
			lastErr = reqErr
			continue
		}
		responseBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if resp.StatusCode < 400 {
			return target, false, nil
		}
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
			// 降级重试：若旧 Server 拒绝 control_protocols 或 runtime 扩展字段
			legacyFacts := facts
			modified := facts.OpenWrt != nil
			legacyFacts.OpenWrt = nil
			if len(facts.ControlProtocols) > 0 {
				legacyFacts.ControlProtocols = nil
				modified = true
			}
			if facts.UpgradeTransactionID != "" || facts.UpgradeFenceRevision > 0 || facts.UpgradeReleaseSequence > 0 || facts.ConfirmedManifestDigest != "" || facts.RunningBundleDigest != "" || facts.UpgradeSecurityMode != "" {
				legacyFacts.UpgradeTransactionID = ""
				legacyFacts.UpgradeFenceRevision = 0
				legacyFacts.UpgradeReleaseSequence = 0
				legacyFacts.ConfirmedManifestDigest = ""
				legacyFacts.RunningBundleDigest = ""
				legacyFacts.UpgradeSecurityMode = ""
				modified = true
			}
			if facts.Runtime != nil {
				legacyFacts.Runtime = nil
				modified = true
			}
			if facts.HardwareIdentity != nil {
				legacyFacts.HardwareIdentity = nil
				modified = true
			}
			if modified {
				legacyBody, _ := json.Marshal(legacyFacts)
				legacyReq, legacyErr := http.NewRequestWithContext(ctx, http.MethodPut, reqURL, bytes.NewReader(legacyBody))
				if legacyErr == nil {
					legacyReq.Header.Set("Authorization", "Bearer "+token)
					legacyReq.Header.Set("Content-Type", "application/json")
					legacyResp, doErr := client.Do(legacyReq)
					if doErr == nil {
						_, _ = io.Copy(io.Discard, io.LimitReader(legacyResp.Body, 4096))
						legacyResp.Body.Close()
						if legacyResp.StatusCode < 400 {
							return target, true, nil
						}
						lastErr = fmt.Errorf("HTTP %d from %s", legacyResp.StatusCode, target)
						continue
					}
					lastErr = doErr
					continue
				}
			}
		}
		lastErr = fmt.Errorf("HTTP %d from %s: %s", resp.StatusCode, target, strings.TrimSpace(string(responseBody)))
	}
	if lastErr != nil {
		return "", false, lastErr
	}
	return "", false, errors.New("no server reachable for device facts")
}

func startDeviceFactsReporter(ctx context.Context, serverURLs []string, getActiveServer func() string, token, deviceID, sshUser string, sshPort int, logger *slog.Logger) {
	go func() {
		poll := time.NewTicker(30 * time.Second)
		heartbeat := time.NewTicker(10 * time.Minute)
		defer poll.Stop()
		defer heartbeat.Stop()
		client := &http.Client{Timeout: 5 * time.Second}
		var lastSuccessful []byte
		legacyServerMode := false

		report := func(force bool) {
			facts, err := collectDeviceFacts(sshUser, sshPort)
			if err != nil {
				if logger != nil {
					logger.Warn("failed_to_collect_device_facts", "error", err)
				}
				return
			}
			// 如果处于降级模式且非心跳周期，直接剥离新字段
			if legacyServerMode && !force {
				facts.Runtime = nil
				facts.ControlProtocols = nil
				facts.HardwareIdentity = nil
				facts.OpenWrt = nil
			}
			current, _ := json.Marshal(facts)
			if !force && bytes.Equal(current, lastSuccessful) {
				return
			}
			target, downgraded, err := sendDeviceFactsWithStatus(ctx, client, serverURLs, getActiveServer, token, deviceID, facts)
			if err != nil {
				if logger != nil {
					logger.Warn("failed_to_report_device_facts", "device_id", deviceID, "error", err)
				}
				return
			}
			if downgraded {
				if !legacyServerMode && logger != nil {
					logger.Warn("server_does_not_support_runtime_facts_entering_legacy_mode", "device_id", deviceID, "server", target)
				}
				legacyServerMode = true
			} else if legacyServerMode {
				if logger != nil {
					logger.Info("server_recovered_runtime_facts_support_exiting_legacy_mode", "device_id", deviceID, "server", target)
				}
				legacyServerMode = false
			}
			lastSuccessful = append(lastSuccessful[:0], current...)
			if logger != nil {
				logger.Info("device_facts_reported", "device_id", deviceID, "server", target, "addresses", len(facts.Addresses), "mac", facts.MAC, "legacy_mode", legacyServerMode)
			}
		}

		report(true)
		for {
			select {
			case <-ctx.Done():
				return
			case <-poll.C:
				report(false)
			case <-heartbeat.C:
				report(true)
			}
		}
	}()
}
