package health

import (
	"fmt"
	"strings"
	"time"
)

func evaluateLivenessRule(cfg EvaluatorConfig, lastSeen *time.Time, prev *HealthSnapshot, now time.Time) []Reason {
	if lastSeen == nil {
		return []Reason{{
			Code:            "device_never_seen",
			State:           RuleUnknown,
			Severity:        SeverityInfo,
			Summary:         "从未收到已认证的设备活跃证据",
			FirstObservedAt: now,
			LastObservedAt:  now,
			SuggestedAction: "等待设备 Agent 启动并完成首次认证登记",
		}}
	}
	age := now.Sub(*lastSeen)
	if age >= cfg.OfflineAfter {
		offlineEligible := false
		if prev != nil && prev.Status == StatusOffline {
			offlineEligible = true
		} else {
			firstStale := now
			if prev != nil {
				for _, r := range prev.Reasons {
					if r.Code == "heartbeat_stale" || r.Code == "device_offline" {
						firstStale = r.FirstObservedAt
						break
					}
				}
			}
			if now.Sub(firstStale) >= cfg.OfflinePendingFor || age >= cfg.OfflineAfter+cfg.OfflinePendingFor {
				offlineEligible = true
			}
		}
		if offlineEligible {
			return []Reason{{
				Code:            "device_offline",
				State:           RuleFiring,
				Severity:        SeverityCritical,
				Summary:         fmt.Sprintf("设备超过 %d 分钟未上报心跳", int(cfg.OfflineAfter.Minutes())),
				FirstObservedAt: now,
				LastObservedAt:  now,
				SuggestedAction: "检查设备供电、网络和 Agent 守护进程状态",
				Evidence: map[string]any{
					"age_seconds":   int64(age.Seconds()),
					"last_seen_at":  lastSeen.Format(time.RFC3339),
					"threshold_min": int(cfg.OfflineAfter.Minutes()),
				},
			}}
		}
		return []Reason{{
			Code:            "heartbeat_stale",
			State:           RuleFiring,
			Severity:        SeverityWarning,
			Summary:         fmt.Sprintf("心跳陈旧，已持续 %d 分钟未收到活跃上报（正在确认离线）", int(age.Minutes())),
			FirstObservedAt: now,
			LastObservedAt:  now,
			SuggestedAction: "检查设备网络连通性",
			Evidence: map[string]any{
				"age_seconds":  int64(age.Seconds()),
				"last_seen_at": lastSeen.Format(time.RFC3339),
			},
		}}
	}
	if age >= cfg.StaleAfter {
		return []Reason{{
			Code:            "heartbeat_stale",
			State:           RuleFiring,
			Severity:        SeverityWarning,
			Summary:         fmt.Sprintf("心跳陈旧，已超过 %d 分钟未收到活跃上报", int(cfg.StaleAfter.Minutes())),
			FirstObservedAt: now,
			LastObservedAt:  now,
			SuggestedAction: "检查设备网络连通性或 Agent 服务运行状态",
			Evidence: map[string]any{
				"age_seconds":  int64(age.Seconds()),
				"last_seen_at": lastSeen.Format(time.RFC3339),
			},
		}}
	}
	return nil
}

func evaluateVersionRule(input EvaluationInput, now time.Time) []Reason {
	if input.Device == nil || input.VersionPolicy == nil || input.Device.AgentVersion == "" {
		return nil
	}
	v := input.Device.AgentVersion
	if !isValidSemVer(v) {
		return []Reason{{
			Code:            "agent_version_invalid",
			State:           RuleUnknown,
			Severity:        SeverityInfo,
			Summary:         fmt.Sprintf("Agent 版本格式非法 (%s)，无法进行版本规则比较", v),
			FirstObservedAt: now,
			LastObservedAt:  now,
			SuggestedAction: "检查并规范化 Agent 版本号格式",
			Evidence:        map[string]any{"raw_version": v},
		}}
	}
	if input.VersionPolicy.MinimumSupportedVersion != "" && semverCompare(v, input.VersionPolicy.MinimumSupportedVersion) < 0 {
		return []Reason{{
			Code:            "agent_version_outdated",
			State:           RuleFiring,
			Severity:        SeverityCritical,
			Summary:         fmt.Sprintf("Agent 版本 (%s) 低于最低支持版本 (%s)", v, input.VersionPolicy.MinimumSupportedVersion),
			FirstObservedAt: now,
			LastObservedAt:  now,
			SuggestedAction: "执行自升级命令或手动更新 Agent 到最新版本",
			Evidence: map[string]any{
				"current_version": v,
				"min_supported":   input.VersionPolicy.MinimumSupportedVersion,
			},
		}}
	}
	if input.VersionPolicy.RecommendedVersion != "" && semverCompare(v, input.VersionPolicy.RecommendedVersion) < 0 {
		return []Reason{{
			Code:            "agent_version_outdated",
			State:           RuleFiring,
			Severity:        SeverityWarning,
			Summary:         fmt.Sprintf("Agent 版本 (%s) 落后于推荐版本 (%s)", v, input.VersionPolicy.RecommendedVersion),
			FirstObservedAt: now,
			LastObservedAt:  now,
			SuggestedAction: "执行自升级以获取最新功能与安全修复",
			Evidence: map[string]any{
				"current_version":     v,
				"recommended_version": input.VersionPolicy.RecommendedVersion,
			},
		}}
	}
	return nil
}

func evaluateSSHRule(cfg EvaluatorConfig, input EvaluationInput, now time.Time) []Reason {
	if input.SSHDesired == nil || !input.SSHDesired.Enabled || input.Device == nil {
		return nil
	}
	if input.Device.SyncStatus == "failed" || input.Device.SyncStatus == "error" || (input.SSHCmd != nil && (input.SSHCmd.Status == "failed" || input.SSHCmd.Status == "timed_out")) {
		errMsg := input.Device.SyncError
		if errMsg == "" && input.SSHCmd != nil {
			errMsg = input.SSHCmd.ErrorCode
		}
		return []Reason{{
			Code:            "ssh_sync_failed",
			State:           RuleFiring,
			Severity:        SeverityWarning,
			Summary:         fmt.Sprintf("SSH 密钥同步失败: %s", errMsg),
			FirstObservedAt: now,
			LastObservedAt:  now,
			SuggestedAction: "检查设备 SSH 托管目录权限与网络状态，重新触发同步",
			Evidence:        map[string]any{"sync_error": errMsg},
		}}
	}
	if input.SSHDesired.Hash != "" && (input.Device.AppliedHash != input.SSHDesired.Hash || (input.SSHDesired.Version > 0 && input.Device.AppliedVersion != input.SSHDesired.Version)) {
		driftDuration := now.Sub(input.Device.SyncUpdatedAt)
		if input.Device.SyncUpdatedAt.IsZero() || driftDuration >= cfg.SSHDriftAfter {
			return []Reason{{
				Code:            "ssh_key_drift",
				State:           RuleFiring,
				Severity:        SeverityWarning,
				Summary:         "SSH 密钥配置与期望状态不一致，存在漂移",
				FirstObservedAt: now,
				LastObservedAt:  now,
				SuggestedAction: "重新下发 SSH 密钥同步任务以收敛配置",
				Evidence: map[string]any{
					"desired_version": input.SSHDesired.Version,
					"applied_version": input.Device.AppliedVersion,
					"desired_hash":    input.SSHDesired.Hash,
					"applied_hash":    input.Device.AppliedHash,
				},
			}}
		}
	}
	return nil
}

func evaluateDDNSRule(ddns *DDNSDeviceState, now time.Time) []Reason {
	if ddns == nil || !ddns.Enabled {
		return nil
	}
	if ddns.SyncStatus == "failed" {
		return []Reason{{
			Code:            "ddns_sync_failed",
			State:           RuleFiring,
			Severity:        SeverityWarning,
			Summary:         fmt.Sprintf("DDNS 解析同步失败: %s", ddns.SyncError),
			FirstObservedAt: now,
			LastObservedAt:  now,
			SuggestedAction: "检查 DDNS API Token 权限与云服务商连通性",
			Evidence:        map[string]any{"error": ddns.SyncError},
		}}
	}
	if ddns.DesiredIPv6 == "" && !ddns.InGracePeriod {
		return []Reason{{
			Code:            "ddns_no_valid_address",
			State:           RuleFiring,
			Severity:        SeverityWarning,
			Summary:         "DDNS 已启用但未检测到有效的公网 IPv6 地址",
			FirstObservedAt: now,
			LastObservedAt:  now,
			SuggestedAction: "检查设备 IPv6 网络连通性或前缀分配",
		}}
	}
	if ddns.DesiredIPv6 != "" && ddns.AppliedIPv6 != "" && ddns.DesiredIPv6 != ddns.AppliedIPv6 && !ddns.InGracePeriod {
		return []Reason{{
			Code:            "ddns_address_drift",
			State:           RuleFiring,
			Severity:        SeverityWarning,
			Summary:         "DDNS 解析记录与当前设备 IPv6 地址不一致",
			FirstObservedAt: now,
			LastObservedAt:  now,
			SuggestedAction: "触发 DDNS 自动更新或检查网络地址变动",
			Evidence: map[string]any{
				"desired_ip": ddns.DesiredIPv6,
				"applied_ip": ddns.AppliedIPv6,
			},
		}}
	}
	if ddns.PrefixStale {
		return []Reason{{
			Code:            "ddns_prefix_stale",
			State:           RuleFiring,
			Severity:        SeverityWarning,
			Summary:         "网络前缀已过期陈旧",
			FirstObservedAt: now,
			LastObservedAt:  now,
			SuggestedAction: "检查路由器 IPv6 前缀分发与 SLAAC 租约状态",
		}}
	}
	return nil
}

func evaluateUpgradeRule(cfg EvaluatorConfig, input EvaluationInput, now time.Time) []Reason {
	if input.UpgradeCmd == nil {
		return nil
	}
	if input.UpgradeCmd.Status == "failed" || input.UpgradeCmd.Status == "timed_out" || input.UpgradeCmd.Status == "interrupted" {
		return []Reason{{
			Code:            "upgrade_failed",
			State:           RuleFiring,
			Severity:        SeverityWarning,
			Summary:         fmt.Sprintf("自升级任务执行失败 (%s)", input.UpgradeCmd.Status),
			FirstObservedAt: now,
			LastObservedAt:  now,
			SuggestedAction: "查看自升级回执详情并排查安装环境后重试",
			Evidence: map[string]any{
				"command_id": input.UpgradeCmd.CommandID,
				"status":     input.UpgradeCmd.Status,
				"error_code": input.UpgradeCmd.ErrorCode,
			},
		}}
	}
	target := strings.TrimSpace(input.UpgradeCmd.TargetVersion)
	if target == "" && input.VersionPolicy != nil {
		target = strings.TrimSpace(input.VersionPolicy.RecommendedVersion)
	}
	if input.UpgradeCmd.Status == "succeeded" && input.Device != nil && target != "" {
		current := strings.TrimSpace(input.Device.AgentVersion)
		var notConverged bool
		if current == "" {
			notConverged = true
		} else if isValidSemVer(current) && isValidSemVer(target) {
			notConverged = semverCompare(current, target) < 0
		} else {
			notConverged = current != target
		}
		if !notConverged {
			return nil
		}
		finishedAge := now.Sub(input.UpgradeCmd.CreatedAt)
		if input.UpgradeCmd.FinishedAt != nil && !input.UpgradeCmd.FinishedAt.IsZero() {
			finishedAge = now.Sub(*input.UpgradeCmd.FinishedAt)
		}
		if finishedAge >= cfg.UpgradeConvergenceTimeout {
			return []Reason{{
				Code:            "upgrade_not_converged",
				State:           RuleFiring,
				Severity:        SeverityWarning,
				Summary:         fmt.Sprintf("自升级已成功执行，但上报版本 (%s) 超过 %d 分钟未收敛至目标版本 (%s)", input.Device.AgentVersion, int(cfg.UpgradeConvergenceTimeout.Minutes()), target),
				FirstObservedAt: now,
				LastObservedAt:  now,
				SuggestedAction: "查看自升级日志并检查 Agent 重启与运行状态",
				Evidence: map[string]any{
					"current_version": input.Device.AgentVersion,
					"target_version":  target,
					"command_id":      input.UpgradeCmd.CommandID,
				},
			}}
		}
	}
	return nil
}

func evaluateResourceRules(facts *RuntimeFacts, prev *HealthSnapshot, now time.Time) []Reason {
	if facts == nil {
		return nil
	}
	var prevDiskReason, prevMemReason *Reason
	if prev != nil {
		for i := range prev.Reasons {
			r := &prev.Reasons[i]
			if r.Code == "disk_space_low" {
				prevDiskReason = r
			}
			if r.Code == "memory_pressure" {
				prevMemReason = r
			}
		}
	}
	var out []Reason
	if r := evaluateDiskRule(facts, prevDiskReason, now); r != nil {
		out = append(out, *r)
	}
	if r := evaluateMemoryRule(facts, prevMemReason, now); r != nil {
		out = append(out, *r)
	}
	return out
}

func consecutiveCount(prev *Reason, defaultOnFiring int) (bool, int) {
	if prev == nil {
		return false, 0
	}
	firing := prev.State == RuleFiring
	if cnt, ok := prev.Evidence["consecutive_count"].(int); ok {
		return firing, cnt
	}
	if cntF, ok := prev.Evidence["consecutive_count"].(float64); ok {
		return firing, int(cntF)
	}
	if firing {
		return true, defaultOnFiring
	}
	return false, 0
}

func evaluateDiskRule(facts *RuntimeFacts, prev *Reason, now time.Time) *Reason {
	if facts.DiskTotalBytes <= 0 {
		return nil
	}
	availRatio := float64(facts.DiskAvailableBytes) / float64(facts.DiskTotalBytes)
	const fiveGiB = 5 * 1024 * 1024 * 1024
	const eightGiB = 8 * 1024 * 1024 * 1024
	useAbs := facts.DiskTotalBytes >= eightGiB
	prevFiring, prevCons := consecutiveCount(prev, 2)
	sampleExceeded := availRatio < 0.10 || (useAbs && facts.DiskAvailableBytes < fiveGiB)

	state, cons := RuleOK, 0
	if prevFiring {
		if !(availRatio >= 0.15 && (!useAbs || facts.DiskAvailableBytes >= eightGiB)) {
			state, cons = RuleFiring, prevCons+1
		}
	} else if sampleExceeded {
		cons = prevCons + 1
		if cons >= 2 {
			state = RuleFiring
		}
	}
	if state != RuleFiring && cons == 0 {
		return nil
	}
	return &Reason{
		Code:            "disk_space_low",
		State:           state,
		Severity:        SeverityWarning,
		Summary:         fmt.Sprintf("磁盘空间不足 (可用: %.1f%% / %d MiB)", availRatio*100, facts.DiskAvailableBytes/(1024*1024)),
		FirstObservedAt: now,
		LastObservedAt:  now,
		SuggestedAction: "清理系统日志与临时文件释放磁盘空间",
		Evidence: map[string]any{
			"mount":             facts.DiskMount,
			"available_bytes":   facts.DiskAvailableBytes,
			"total_bytes":       facts.DiskTotalBytes,
			"avail_ratio":       availRatio,
			"consecutive_count": cons,
		},
	}
}

func evaluateMemoryRule(facts *RuntimeFacts, prev *Reason, now time.Time) *Reason {
	if facts.MemoryTotalBytes <= 0 {
		return nil
	}
	availRatio := float64(facts.MemoryAvailableBytes) / float64(facts.MemoryTotalBytes)
	prevFiring, prevCons := consecutiveCount(prev, 3)

	state, cons := RuleOK, 0
	if prevFiring {
		if availRatio < 0.20 {
			state, cons = RuleFiring, prevCons+1
		}
	} else if availRatio < 0.10 {
		cons = prevCons + 1
		if cons >= 3 {
			state = RuleFiring
		}
	}
	if state != RuleFiring && cons == 0 {
		return nil
	}
	return &Reason{
		Code:            "memory_pressure",
		State:           state,
		Severity:        SeverityWarning,
		Summary:         fmt.Sprintf("可用内存严重不足 (可用: %.1f%% / %d MiB)", availRatio*100, facts.MemoryAvailableBytes/(1024*1024)),
		FirstObservedAt: now,
		LastObservedAt:  now,
		SuggestedAction: "检查高内存占用进程并及时释放",
		Evidence: map[string]any{
			"available_bytes":   facts.MemoryAvailableBytes,
			"total_bytes":       facts.MemoryTotalBytes,
			"avail_ratio":       availRatio,
			"consecutive_count": cons,
		},
	}
}
