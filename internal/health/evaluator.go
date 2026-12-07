// Package health 实现纯函数式健康状态评估器与多维度规则合并。
package health

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// EvaluatorConfig 包含健康评估的各项时间阈值与策略参数。
type EvaluatorConfig struct {
	StaleAfter                time.Duration // 默认 15m
	OfflineAfter              time.Duration // 默认 30m
	OfflinePendingFor         time.Duration // 默认 5m
	SSHDriftAfter             time.Duration // 默认 10m
	UpgradeConvergenceTimeout time.Duration // 默认 15m
	RuleVersion               int
}

// DefaultEvaluatorConfig 返回默认的健康评估配置。
func DefaultEvaluatorConfig() EvaluatorConfig {
	return EvaluatorConfig{
		StaleAfter:                15 * time.Minute,
		OfflineAfter:              30 * time.Minute,
		OfflinePendingFor:         5 * time.Minute,
		SSHDriftAfter:             10 * time.Minute,
		UpgradeConvergenceTimeout: 15 * time.Minute,
		RuleVersion:               1,
	}
}

// EvaluationInput 封装单次评估所需的所有输入事实。
type EvaluationInput struct {
	Device        *DeviceFactSummary
	SSHDesired    *SSHDesiredInfo
	DDNSState     *DDNSDeviceState
	UpgradeCmd    *CommandSummary
	SSHCmd        *CommandSummary
	VersionPolicy *VersionPolicyInfo
	Previous      *HealthSnapshot
	Now           time.Time
}

// SSHDesiredInfo 封装 SSH KeySet 的期望状态。
type SSHDesiredInfo struct {
	Version int64
	Hash    string
	Enabled bool
}

// VersionPolicyInfo 封装版本策略基线。
type VersionPolicyInfo struct {
	RecommendedVersion      string
	MinimumSupportedVersion string
}

// Evaluate 根据输入的事实与前序快照，纯函数式计算出最新健康快照与历史事件。
func Evaluate(cfg EvaluatorConfig, input EvaluationInput) (HealthSnapshot, []HealthEvent) {
	now := input.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}

	deviceID := ""
	connected := false
	var lastSeen *time.Time
	var facts *RuntimeFacts

	if input.Device != nil {
		deviceID = input.Device.ID
		connected = input.Device.Connected
		if !input.Device.LastSeenAt.IsZero() {
			t := input.Device.LastSeenAt.UTC()
			lastSeen = &t
		}
		facts = input.Device.RuntimeFacts
	}

	var reasons []Reason
	reasons = append(reasons, evaluateLivenessRule(cfg, lastSeen, input.Previous, now)...)
	reasons = append(reasons, evaluateVersionRule(input, now)...)
	reasons = append(reasons, evaluateSSHRule(cfg, input, now)...)
	reasons = append(reasons, evaluateDDNSRule(input.DDNSState, now)...)
	reasons = append(reasons, evaluateUpgradeRule(cfg, input, now)...)
	reasons = append(reasons, evaluateResourceRules(facts, input.Previous, now)...)

	// 保持历史 FirstObservedAt 并排序
	if input.Previous != nil {
		prevReasonMap := make(map[string]Reason, len(input.Previous.Reasons))
		for _, pr := range input.Previous.Reasons {
			prevReasonMap[pr.Code] = pr
		}
		for i := range reasons {
			if pr, ok := prevReasonMap[reasons[i].Code]; ok && pr.State == RuleFiring && reasons[i].State == RuleFiring {
				reasons[i].FirstObservedAt = pr.FirstObservedAt
			}
		}
	}

	sort.SliceStable(reasons, func(i, j int) bool {
		si := severityWeight(reasons[i].Severity)
		sj := severityWeight(reasons[j].Severity)
		if si != sj {
			return si > sj
		}
		return reasons[i].Code < reasons[j].Code
	})

	// 计算综合状态
	var overall Status
	hasOffline := false
	hasNeverSeen := false
	hasWarningOrCritical := false

	for _, r := range reasons {
		if r.Code == "device_offline" && r.State == RuleFiring {
			hasOffline = true
		}
		if r.Code == "device_never_seen" {
			hasNeverSeen = true
		}
		if r.State == RuleFiring && (r.Severity == SeverityCritical || r.Severity == SeverityWarning) {
			hasWarningOrCritical = true
		}
	}

	if hasOffline {
		overall = StatusOffline
	} else if hasNeverSeen {
		overall = StatusUnknown
	} else if hasWarningOrCritical {
		overall = StatusDegraded
	} else {
		overall = StatusHealthy
	}

	since := now
	revision := uint64(1)
	if input.Previous != nil {
		revision = input.Previous.Revision + 1
		if input.Previous.Status == overall {
			since = input.Previous.Since
		}
	}

	snapshot := HealthSnapshot{
		DeviceID:    deviceID,
		Status:      overall,
		Connected:   connected,
		EvaluatedAt: now,
		LastSeenAt:  lastSeen,
		Since:       since,
		RuleVersion: cfg.RuleVersion,
		Reasons:     reasons,
		Facts:       facts,
		Revision:    revision,
	}

	// 生成事件
	events := generateEvents(input.Previous, snapshot, now)

	return snapshot, events
}

func severityWeight(s Severity) int {
	switch s {
	case SeverityCritical:
		return 3
	case SeverityWarning:
		return 2
	case SeverityInfo:
		return 1
	default:
		return 0
	}
}

func generateEvents(prev *HealthSnapshot, current HealthSnapshot, now time.Time) []HealthEvent {
	var events []HealthEvent

	currentMap := make(map[string]Reason, len(current.Reasons))
	for _, r := range current.Reasons {
		currentMap[r.Code] = r
	}

	prevMap := make(map[string]Reason)
	if prev != nil {
		for _, r := range prev.Reasons {
			prevMap[r.Code] = r
		}
	}

	// 1. 新打开或变更的规则
	for code, cur := range currentMap {
		if cur.State != RuleFiring {
			continue
		}
		old, existed := prevMap[code]
		if !existed || old.State != RuleFiring {
			events = append(events, HealthEvent{
				ID:               fmt.Sprintf("hevt_%s_%s_%d", current.DeviceID, code, now.UnixNano()),
				DeviceID:         current.DeviceID,
				Type:             "opened",
				ReasonCode:       code,
				FromState:        RuleOK,
				ToState:          cur.State,
				Severity:         cur.Severity,
				OccurredAt:       now,
				RuleVersion:      current.RuleVersion,
				Evidence:         cur.Evidence,
				SnapshotRevision: current.Revision,
			})
		} else if old.Severity != cur.Severity {
			events = append(events, HealthEvent{
				ID:               fmt.Sprintf("hevt_%s_%s_%d", current.DeviceID, code, now.UnixNano()),
				DeviceID:         current.DeviceID,
				Type:             "changed",
				ReasonCode:       code,
				FromState:        old.State,
				ToState:          cur.State,
				Severity:         cur.Severity,
				OccurredAt:       now,
				RuleVersion:      current.RuleVersion,
				Evidence:         cur.Evidence,
				SnapshotRevision: current.Revision,
			})
		}
	}

	// 2. 已恢复的规则
	for code, old := range prevMap {
		if old.State != RuleFiring {
			continue
		}
		cur, exists := currentMap[code]
		if !exists || cur.State != RuleFiring {
			events = append(events, HealthEvent{
				ID:               fmt.Sprintf("hevt_%s_%s_%d", current.DeviceID, code, now.UnixNano()),
				DeviceID:         current.DeviceID,
				Type:             "resolved",
				ReasonCode:       code,
				FromState:        old.State,
				ToState:          RuleOK,
				Severity:         old.Severity,
				OccurredAt:       now,
				RuleVersion:      current.RuleVersion,
				Evidence:         old.Evidence,
				SnapshotRevision: current.Revision,
			})
		}
	}

	return events
}

// semverCompare 简易 SemVer 比较工具函数 (返回 -1, 0, 1)
func semverCompare(a, b string) int {
	clean := func(s string) string {
		s = strings.TrimSpace(s)
		s = strings.TrimPrefix(s, "v")
		if idx := strings.Index(s, "-"); idx != -1 {
			s = s[:idx]
		}
		return s
	}
	ca := clean(a)
	cb := clean(b)
	if ca == cb {
		return 0
	}
	pa := strings.Split(ca, ".")
	pb := strings.Split(cb, ".")
	maxLen := len(pa)
	if len(pb) > maxLen {
		maxLen = len(pb)
	}
	for i := 0; i < maxLen; i++ {
		var na, nb int
		if i < len(pa) {
			na, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			nb, _ = strconv.Atoi(pb[i])
		}
		if na < nb {
			return -1
		}
		if na > nb {
			return 1
		}
	}
	return 0
}

func isValidSemVer(s string) bool {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "v")
	if s == "" {
		return false
	}
	if idx := strings.Index(s, "-"); idx != -1 {
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) == 0 {
		return false
	}
	for _, p := range parts {
		if p == "" {
			return false
		}
		if _, err := strconv.Atoi(p); err != nil {
			return false
		}
	}
	return true
}
