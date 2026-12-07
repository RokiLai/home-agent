// Package alerting 提供告警状态管理、去重、静默判定与多通道投递编排。
package alerting

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"sync"
	"time"

	"homeagent/internal/health"
)

// DeviceNameResolver 用于根据 deviceID 解析设备展示名称。
type DeviceNameResolver interface {
	GetDeviceName(ctx context.Context, deviceID string) string
}

type activeRetryInfo struct {
	cancel context.CancelFunc
	event  string
}

// ServiceConfig 封装创建告警服务所需的依赖。
type ServiceConfig struct {
	Repo            Repository
	NameResolver    DeviceNameResolver
	BackoffSchedule func(attemptNum int, retryAfter time.Duration) time.Duration
}

// Service 协调告警生命周期与通道分发。
type Service struct {
	mu              sync.RWMutex
	repo            Repository
	nameResolver    DeviceNameResolver
	channels        map[string]Channel
	backoffSchedule func(attemptNum int, retryAfter time.Duration) time.Duration
	activeRetries   map[string]activeRetryInfo // 复合键: alertID:channelID
}

// NewService 创建告警服务实例。
func NewService(cfg ServiceConfig) *Service {
	schedule := cfg.BackoffSchedule
	if schedule == nil {
		schedule = defaultBackoffSchedule
	}
	return &Service{
		repo:            cfg.Repo,
		nameResolver:    cfg.NameResolver,
		channels:        make(map[string]Channel),
		backoffSchedule: schedule,
		activeRetries:   make(map[string]activeRetryInfo),
	}
}

// defaultBackoffSchedule 实现 30s, 2m, 10m, 30m, 2h 标准退避阶梯并叠加 ±20% Jitter。
func defaultBackoffSchedule(attemptNum int, retryAfter time.Duration) time.Duration {
	var base time.Duration
	switch attemptNum {
	case 1:
		base = 30 * time.Second
	case 2:
		base = 2 * time.Minute
	case 3:
		base = 10 * time.Minute
	case 4:
		base = 30 * time.Minute
	default:
		base = 2 * time.Hour
	}
	if retryAfter > 0 && retryAfter > base {
		base = retryAfter
	}
	if base > 2*time.Hour {
		base = 2 * time.Hour
	}
	jitterFactor := 0.8 + 0.4*rand.Float64()
	return time.Duration(float64(base) * jitterFactor)
}

// RegisterChannel 注册一个告警投递通道。
func (s *Service) RegisterChannel(ch Channel) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.channels[ch.ID()] = ch
}

// HandleHealthEvents 消费来自 health 模块的状态变更事件。
func (s *Service) HandleHealthEvents(ctx context.Context, events []health.HealthEvent) {
	for _, ev := range events {
		if err := s.handleSingleEvent(ctx, ev); err != nil {
			slog.Error("failed to handle health event in alerting service", "event_id", ev.ID, "error", err)
		}
	}
}

func (s *Service) handleSingleEvent(ctx context.Context, ev health.HealthEvent) error {
	fp := ComputeFingerprint(ev.DeviceID, ev.ReasonCode)

	switch ev.Type {
	case "opened", "changed":
		active, err := s.repo.FindActiveAlertByFingerprint(ctx, fp)
		if err != nil {
			return err
		}

		var alert Alert
		if active != nil {
			alert = *active
			alert.LastObservedAt = ev.OccurredAt
			alert.Severity = ev.Severity
			alert.Evidence = ev.Evidence
			alert.NotificationRevision++
		} else {
			alert = Alert{
				ID:                   fmt.Sprintf("alt_%s_%s_%d", ev.DeviceID, ev.ReasonCode, ev.OccurredAt.UnixNano()),
				Fingerprint:          fp,
				DeviceID:             ev.DeviceID,
				ReasonCode:           ev.ReasonCode,
				Severity:             ev.Severity,
				State:                AlertFiring,
				OpenedAt:             ev.OccurredAt,
				LastObservedAt:       ev.OccurredAt,
				Summary:              summarizeReason(ev.ReasonCode, ev.Evidence),
				SuggestedAction:      suggestAction(ev.ReasonCode),
				Evidence:             ev.Evidence,
				FiringNotified:       false,
				NotificationRevision: 1,
			}
		}

		// 1. 先持久化 Alert 状态，确保状态落盘
		if err := s.repo.SaveAlert(ctx, alert); err != nil {
			return err
		}

		// 2. 检查静默与是否已通知
		silenced, _ := s.isSilenced(ctx, ev.DeviceID, ev.ReasonCode, ev.OccurredAt)
		if !silenced && !alert.FiringNotified {
			notif := s.buildNotification("alert.firing", alert, "")
			deliveredAny := s.dispatchNotification(ctx, notif, alert.ID)
			if deliveredAny {
				alert.FiringNotified = true
				_ = s.repo.SaveAlert(ctx, alert)
			}
		}

		return nil

	case "resolved":
		active, err := s.repo.FindActiveAlertByFingerprint(ctx, fp)
		if err != nil || active == nil {
			return nil
		}

		alert := *active
		alert.State = AlertResolved
		resolvedAt := ev.OccurredAt
		alert.ResolvedAt = &resolvedAt
		alert.LastObservedAt = ev.OccurredAt

		// 取消该告警正在进行的所有 firing 重试
		s.cancelFiringRetriesForAlert(alert.ID)

		// 1. 先持久化 resolved 状态
		if err := s.repo.SaveAlert(ctx, alert); err != nil {
			return err
		}

		// 2. 如果 firing 曾成功通知过，且当前未被静默，则发送 resolved 通知
		silenced, _ := s.isSilenced(ctx, ev.DeviceID, ev.ReasonCode, ev.OccurredAt)
		if !silenced && alert.FiringNotified {
			notif := s.buildNotification("alert.resolved", alert, "")
			s.dispatchNotification(ctx, notif, alert.ID)
		}

		return nil
	}

	return nil
}

func (s *Service) isSilenced(ctx context.Context, deviceID, reasonCode string, at time.Time) (bool, error) {
	silences, err := s.repo.ListSilences(ctx)
	if err != nil {
		return false, err
	}
	for _, sil := range silences {
		if sil.Matches(deviceID, reasonCode, at) {
			return true, nil
		}
	}
	return false, nil
}

// ListAlerts 查询告警列表。
func (s *Service) ListAlerts(ctx context.Context, filter AlertFilter) ([]Alert, string, error) {
	return s.repo.ListAlerts(ctx, filter)
}

// GetAlert 获取单条告警详情。
func (s *Service) GetAlert(ctx context.Context, id string) (*Alert, error) {
	return s.repo.GetAlert(ctx, id)
}

// CreateSilence 创建一条告警静默规则。
func (s *Service) CreateSilence(ctx context.Context, sil Silence) (Silence, error) {
	if sil.EndsAt.Before(sil.StartsAt) {
		return Silence{}, errors.New("ends_at must be after starts_at")
	}
	if sil.ID == "" {
		sil.ID = fmt.Sprintf("sil_%d", time.Now().UnixNano())
	}
	if sil.CreatedAt.IsZero() {
		sil.CreatedAt = time.Now().UTC()
	}
	if err := s.repo.SaveSilence(ctx, sil); err != nil {
		return Silence{}, err
	}
	return sil, nil
}

// DeleteSilence 删除一条静默规则。
func (s *Service) DeleteSilence(ctx context.Context, id string) error {
	return s.repo.DeleteSilence(ctx, id)
}

// ListSilences 列出全部静默规则。
func (s *Service) ListSilences(ctx context.Context) ([]Silence, error) {
	return s.repo.ListSilences(ctx)
}

// ListDeliveryAttempts 查询投递记录列表。
func (s *Service) ListDeliveryAttempts(ctx context.Context, filter DeliveryFilter) ([]DeliveryAttempt, string, error) {
	return s.repo.ListDeliveryAttempts(ctx, filter)
}
