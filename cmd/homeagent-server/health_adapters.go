package main

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"homeagent/internal/acl"
	"homeagent/internal/broker"
	"homeagent/internal/command"
	"homeagent/internal/ddns"
	"homeagent/internal/device"
	"homeagent/internal/devicestate"
	"homeagent/internal/domainbinding"
	"homeagent/internal/githubrelease"
	"homeagent/internal/health"
	"homeagent/internal/openwrtagent"
	"homeagent/internal/prefixstate"
	"homeagent/internal/registry"
	"homeagent/internal/sshsync"
	"homeagent/internal/versionstatus"
)

type serverHealthAdapters struct {
	reg           *registry.Registry
	broker        *broker.Broker
	syncer        *sshsync.Controller
	aclPath       string
	adminPub      string
	devState       *devicestate.Service
	prefixState    *prefixstate.Service
	ddnsSvc        *ddns.Service
	domainBindings *domainbinding.Service
	cmdRepo        command.Repository
	versionStatus *versionstatus.Service
}

func (a *serverHealthAdapters) GetDeviceFacts(ctx context.Context, deviceID string) (*health.DeviceFactSummary, error) {
	d, err := a.reg.Get(deviceID)
	if err != nil {
		return nil, err
	}
	connected := false
	if a.broker != nil {
		connected = a.broker.IsConnected(d.ID)
	}

	var facts *health.RuntimeFacts
	if d.RuntimeFacts != nil {
		facts = &health.RuntimeFacts{
			ObservedAt:           d.RuntimeFacts.ObservedAt,
			UptimeSeconds:        d.RuntimeFacts.UptimeSeconds,
			Load1:                d.RuntimeFacts.Load1,
			LogicalCPUCount:      d.RuntimeFacts.LogicalCPUCount,
			MemoryTotalBytes:     d.RuntimeFacts.MemoryTotalBytes,
			MemoryAvailableBytes: d.RuntimeFacts.MemoryAvailableBytes,
			DiskTotalBytes:       d.RuntimeFacts.DiskTotalBytes,
			DiskAvailableBytes:   d.RuntimeFacts.DiskAvailableBytes,
			DiskMount:            d.RuntimeFacts.DiskMount,
		}
	}

	return &health.DeviceFactSummary{
		ID:                d.ID,
		Hostname:          d.Hostname,
		AgentVersion:      d.AgentVersion,
		OS:                d.OS,
		Arch:              d.Arch,
		LastSeenAt:        d.LastSeenAt,
		Connected:         connected,
		SyncStatus:        d.SyncStatus,
		AppliedVersion:    d.AppliedVersion,
		AppliedHash:       d.AppliedHash,
		SyncError:         d.SyncError,
		SyncUpdatedAt:     d.SyncUpdatedAt,
		GitHubSyncEnabled: d.GitHubSyncEnabled,
		GitHubStatus:      d.GitHubStatus,
		RuntimeFacts:      facts,
	}, nil
}

func (a *serverHealthAdapters) ListAllDeviceIDs(ctx context.Context) ([]string, error) {
	devices := a.reg.List()
	ids := make([]string, 0, len(devices))
	for _, d := range devices {
		ids = append(ids, d.ID)
	}
	return ids, nil
}

func (a *serverHealthAdapters) GetDesiredKeySet(ctx context.Context) (int64, string, bool, error) {
	devices := a.reg.List()
	keys := make([]sshsync.Key, 0, len(devices)+1)
	if a.adminPub != "" {
		keys = append(keys, sshsync.Key{DeviceID: "homeagent-admin", PublicKey: a.adminPub})
	}
	for _, d := range devices {
		keys = append(keys, sshsync.Key{DeviceID: d.ID, PublicKey: d.PublicKey})
	}
	hash := sshsync.ComputeKeySetHash(keys)
	return 0, hash, true, nil
}

// GetDeviceDesiredKeySet 按 ACL 规则计算单台设备的期望 SSH KeySet 摘要，返回版本号 0 以便纯按摘要校验收敛。
func (a *serverHealthAdapters) GetDeviceDesiredKeySet(ctx context.Context, deviceID string) (int64, string, bool, error) {
	if _, err := a.reg.Get(deviceID); err != nil {
		return 0, "", false, err
	}
	devices := a.reg.List()
	policy := acl.Policy{DefaultAllow: true}
	if a.aclPath != "" {
		policy, _ = acl.Load(a.aclPath)
	}
	allowed := policy.ResolveScoped(deviceID, devices, a.reg.AllGrants())
	keys := make([]sshsync.Key, 0, len(allowed)+1)
	if a.adminPub != "" {
		keys = append(keys, sshsync.Key{DeviceID: "homeagent-admin", PublicKey: a.adminPub})
	}
	for _, d := range allowed {
		keys = append(keys, sshsync.Key{DeviceID: d.ID, PublicKey: d.PublicKey})
	}
	hash := sshsync.ComputeKeySetHash(keys)
	return 0, hash, true, nil
}

func (a *serverHealthAdapters) isPrefixStale(networkID string, ignoreRouterPrefix bool) bool {
	if ignoreRouterPrefix || a.prefixState == nil || networkID == "" {
		return false
	}
	ps, err := a.prefixState.GetByNetwork(networkID)
	return err == nil && ps != nil && !ps.LastSeenAt.IsZero() && time.Now().UTC().Sub(ps.LastSeenAt) > 15*time.Minute
}

func (a *serverHealthAdapters) buildLegacyDDNSHealthState(st *devicestate.DeviceIPv6State, ignoreRouterPrefix bool) *health.DDNSDeviceState {
	inGrace := false
	var graceUntil time.Time
	if st.GracePeriodEnd != nil {
		graceUntil = *st.GracePeriodEnd
		inGrace = time.Now().UTC().Before(graceUntil)
	}
	return &health.DDNSDeviceState{
		Enabled:       true,
		SyncStatus:    st.SyncStatus,
		SyncError:     st.SyncError,
		DesiredIPv6:   st.DesiredAddress,
		AppliedIPv6:   st.AppliedAddress,
		InGracePeriod: inGrace,
		GraceUntil:    graceUntil,
		PrefixStale:   a.isPrefixStale(st.NetworkID, ignoreRouterPrefix),
	}
}

func (a *serverHealthAdapters) GetDeviceDDNSState(ctx context.Context, deviceID string) (*health.DDNSDeviceState, error) {
	ignoreRouterPrefix := false
	if a.reg != nil {
		if d, err := a.reg.Get(deviceID); err == nil {
			ignoreRouterPrefix = d.DDNSIgnoreRouterPrefix
		}
	}

	legacyEnabled := a.ddnsSvc != nil && a.ddnsSvc.HasDevice(deviceID)
	var activeAAAABindings []domainbinding.Binding
	if a.domainBindings != nil {
		if bindings, err := a.domainBindings.List(ctx, domainbinding.SourceDevice, deviceID); err == nil {
			for _, b := range bindings {
				if b.ConfigState == domainbinding.ConfigEnabled && b.EffectiveRecordType() == domainbinding.RecordTypeAAAA {
					activeAAAABindings = append(activeAAAABindings, b)
				}
			}
		}
	}

	var st *devicestate.DeviceIPv6State
	if a.devState != nil {
		loaded, err := a.devState.Get(deviceID)
		if err == nil {
			st = loaded
		}
	}

	// Preserve direct legacy/unit-test adapter behavior when neither controller is wired.
	if a.domainBindings == nil && a.ddnsSvc == nil {
		if st == nil {
			return nil, nil
		}
		return a.buildLegacyDDNSHealthState(st, ignoreRouterPrefix), nil
	}

	if !legacyEnabled && len(activeAAAABindings) == 0 {
		return &health.DDNSDeviceState{Enabled: false}, nil
	}

	var res *health.DDNSDeviceState
	if st != nil && legacyEnabled {
		res = a.buildLegacyDDNSHealthState(st, ignoreRouterPrefix)
	} else {
		res = &health.DDNSDeviceState{Enabled: true}
		if st != nil {
			res.DesiredIPv6 = st.DesiredAddress
			res.PrefixStale = a.isPrefixStale(st.NetworkID, ignoreRouterPrefix)
		}
	}

	for _, b := range activeAAAABindings {
		if b.RuntimeState == domainbinding.RuntimeFailed {
			res.SyncStatus = "failed"
			if b.LastError != "" {
				res.SyncError = b.LastError
			} else if res.SyncError == "" {
				res.SyncError = "domain binding sync failed"
			}
		}
		if b.LastAppliedIPv6 != "" && (b.RuntimeState == domainbinding.RuntimeSynced || b.RuntimeState == domainbinding.RuntimeStale) {
			if res.AppliedIPv6 == "" || (res.DesiredIPv6 != "" && b.LastAppliedIPv6 != res.DesiredIPv6) {
				res.AppliedIPv6 = b.LastAppliedIPv6
			}
		}
	}
	return res, nil
}

func (a *serverHealthAdapters) GetLatestCommand(ctx context.Context, deviceID string, kind string) (*health.CommandSummary, error) {
	if a.cmdRepo == nil {
		return nil, nil
	}
	k := command.Kind(kind)
	page, err := a.cmdRepo.List(command.Filter{
		DeviceID: deviceID,
		Kind:     k,
		Limit:    1,
	})
	if err != nil || len(page.Commands) == 0 {
		return nil, err
	}
	cmd := page.Commands[0]
	var targetVersion string
	if k == command.KindUpgrade && len(cmd.Request) > 0 {
		var req struct {
			TargetVersion string `json:"target_version"`
			Version       string `json:"version"`
		}
		if json.Unmarshal(cmd.Request, &req) == nil {
			targetVersion = strings.TrimSpace(req.TargetVersion)
			if targetVersion == "" {
				targetVersion = strings.TrimSpace(req.Version)
			}
		}
	}
	return &health.CommandSummary{
		CommandID:     string(cmd.ID),
		Kind:          string(cmd.Kind),
		Status:        string(cmd.Status),
		TargetVersion: targetVersion,
		CreatedAt:     cmd.CreatedAt,
		FinishedAt:    cmd.FinishedAt,
		ErrorCode:     cmd.ErrorCode,
	}, nil
}

func healthVersionComponent(d device.Device) githubrelease.Component {
	if d.OpenWrt.PackageArch != "" && d.UpgradeSecurityMode != "v2_locked" &&
		openwrtagent.Matches(d.OpenWrt.PackageArch, d.OS, d.Arch) &&
		(d.OpenWrt.Kind == "c" || d.OpenWrt.Kind == "go") {
		return githubrelease.ComponentAgentOpenWrt
	}
	return githubrelease.ComponentAgent
}

func (a *serverHealthAdapters) GetDeviceVersionPolicy(ctx context.Context, deviceID string) (string, string, error) {
	if a.versionStatus == nil {
		return "", "", nil
	}
	component := githubrelease.ComponentAgent
	if a.reg != nil {
		if d, err := a.reg.Get(deviceID); err == nil {
			component = healthVersionComponent(d)
		}
	}
	snapshot := a.versionStatus.Snapshot(component)
	if snapshot.Status != versionstatus.StatusAvailable && snapshot.Status != versionstatus.StatusStale {
		return "", "", nil
	}
	return snapshot.LatestVersion, "", nil
}

func (a *serverHealthAdapters) GetVersionPolicy(ctx context.Context) (string, string, error) {
	if a.versionStatus == nil {
		return "", "", nil
	}
	snapshot := a.versionStatus.Snapshot(githubrelease.ComponentAgent)
	if snapshot.Status != versionstatus.StatusAvailable && snapshot.Status != versionstatus.StatusStale {
		return "", "", nil
	}
	return snapshot.LatestVersion, "", nil
}

type serverNameResolver struct {
	reg *registry.Registry
}

func (r *serverNameResolver) GetDeviceName(ctx context.Context, deviceID string) string {
	if r.reg == nil {
		return deviceID
	}
	d, err := r.reg.Get(deviceID)
	if err != nil {
		return deviceID
	}
	if d.Alias != "" {
		return d.Alias
	}
	if d.Hostname != "" {
		return d.Hostname
	}
	return deviceID
}
