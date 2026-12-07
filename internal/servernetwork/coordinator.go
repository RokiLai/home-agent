package servernetwork

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"homeagent/internal/ddns"
	"homeagent/internal/networkaddr"
)

var ErrConfigConflict = errors.New("config version conflict")

// Config 定义服务端 IPv6 自更新协调器的配置项。
type Config struct {
	Enabled         bool
	Interface       string
	Records         []string
	Version         int64
	Interval        time.Duration
	Debounce        time.Duration
	MaxBackoff      time.Duration
	TTL             int
	ConflictChecker func(records []string) error
}

// StatusView 提供给外部或 API 展示的服务端网络自举当前状态快照。
type StatusView struct {
	Enabled         bool         `json:"enabled"`
	Interface       string       `json:"interface"`
	Records         []string     `json:"records"`
	Status          RecordStatus `json:"status"`
	CurrentAddress  string       `json:"current_address"`
	ConfigVersion   int64        `json:"config_version"`
	LastSuccessTime *time.Time   `json:"last_success_time,omitempty"`
	LastError       string       `json:"last_error,omitempty"`
}

// Coordinator 实现服务端 DNS 自更新、自举恢复与独占调和控制器。
type Coordinator struct {
	cfg       Config
	collector *Collector
	publisher ddns.DNSPublisher
	store     StateStore
	logger    *slog.Logger

	mu               sync.Mutex
	started          bool
	running          bool
	baseCtx          context.Context
	runCancel        context.CancelFunc
	stopCh           chan struct{}
	doneCh           chan struct{}
	watcher          *networkaddr.Watcher
	pendingDetection *Detection
	pendingSince     time.Time
}

// NewCoordinator 创建 Coordinator 实例并校验配置。
func NewCoordinator(cfg Config, collector *Collector, publisher ddns.DNSPublisher, store StateStore, logger *slog.Logger) (*Coordinator, error) {
	if cfg.Interval <= 0 {
		cfg.Interval = 30 * time.Second
	}
	if cfg.Debounce <= 0 {
		cfg.Debounce = 3 * time.Second
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = 60 * time.Second
	}
	if cfg.TTL <= 0 {
		cfg.TTL = 300
	}
	if logger == nil {
		logger = slog.Default()
	}

	// 规范化并去重受管域名
	normalizedRecords := make([]string, 0, len(cfg.Records))
	seen := make(map[string]bool)
	for _, r := range cfg.Records {
		rec := strings.TrimSpace(strings.ToLower(r))
		if rec != "" && !seen[rec] {
			seen[rec] = true
			normalizedRecords = append(normalizedRecords, rec)
		}
	}
	slices.Sort(normalizedRecords)
	cfg.Records = normalizedRecords

	if cfg.Version <= 0 {
		cfg.Version = 1
	}
	if cfg.Enabled {
		if len(cfg.Records) == 0 {
			return nil, errors.New("server ddns records cannot be empty when self update is enabled")
		}
		if cfg.ConflictChecker != nil {
			if err := cfg.ConflictChecker(cfg.Records); err != nil {
				return nil, fmt.Errorf("ddns record conflict check: %w", err)
			}
		}
	}

	return &Coordinator{
		cfg:       cfg,
		collector: collector,
		publisher: publisher,
		store:     store,
		logger:    logger,
	}, nil
}

// Start 启动后台协调器，包含初始同步、事件监听与定期轮询。
func (c *Coordinator) Start(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	c.mu.Lock()
	if c.started {
		c.mu.Unlock()
		return
	}
	c.started = true
	c.baseCtx = ctx
	if !c.cfg.Enabled {
		c.mu.Unlock()
		return
	}
	c.startRunLocked()
	c.mu.Unlock()
}

func (c *Coordinator) startRunLocked() {
	if c.running {
		return
	}
	baseCtx := c.baseCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	runCtx, runCancel := context.WithCancel(baseCtx)
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	interval := c.cfg.Interval
	if interval <= 0 {
		interval = 30 * time.Second
	}
	iface := c.cfg.Interface
	records := append([]string(nil), c.cfg.Records...)

	c.running = true
	c.runCancel = runCancel
	c.stopCh = stopCh
	c.doneCh = doneCh

	c.logger.Info("starting_server_ipv6_coordinator", "interface", iface, "records", records)

	// 启动网络事件监听 Watcher；Start 仅同步 wg.Add(1) 后异步运行，不会反向等待 c.mu。
	if c.collector != nil && c.collector.provider != nil {
		c.watcher = networkaddr.NewWatcher(networkaddr.WatcherConfig{
			Interface:         iface,
			DebounceDuration:  c.cfg.Debounce,
			HeartbeatInterval: interval * 2,
			PollInterval:      interval,
			Provider:          c.collector.provider,
			OnSnapshot: func(snapshot []networkaddr.ReportedIPv6Address, changed bool) {
				if runCtx.Err() != nil {
					return
				}
				if changed {
					c.logger.Info("server_interface_address_changed_triggering_reconcile", "interface", iface)
					_ = c.Reconcile(runCtx)
				}
			},
		})
		c.watcher.Start()
	}

	go c.loop(runCtx, stopCh, doneCh, interval)
}

func (c *Coordinator) stopRunLocked() (*networkaddr.Watcher, chan struct{}) {
	if !c.running {
		return nil, nil
	}
	watcher := c.watcher
	runCancel := c.runCancel
	stopCh := c.stopCh
	doneCh := c.doneCh
	c.watcher = nil
	c.runCancel = nil
	c.stopCh = nil
	c.doneCh = nil
	c.running = false
	if stopCh != nil {
		close(stopCh)
	}
	if runCancel != nil {
		runCancel()
	}
	return watcher, doneCh
}

func waitCoordinatorStop(watcher *networkaddr.Watcher, doneCh chan struct{}) {
	if watcher != nil {
		watcher.Stop()
	}
	if doneCh != nil {
		<-doneCh
	}
}

// Stop 停止后台协调器。
func (c *Coordinator) Stop() {
	c.mu.Lock()
	c.started = false
	watcher, doneCh := c.stopRunLocked()
	c.mu.Unlock()

	waitCoordinatorStop(watcher, doneCh)
	if doneCh != nil {
		c.logger.Info("server_ipv6_coordinator_stopped")
	}
}

func (c *Coordinator) loop(ctx context.Context, stopCh <-chan struct{}, doneCh chan struct{}, interval time.Duration) {
	defer close(doneCh)

	// 启动立即执行一次协调
	_ = c.Reconcile(ctx)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-stopCh:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = c.Reconcile(ctx)
		}
	}
}

// GetConfig 返回当前协调器生效的配置副本。
func (c *Coordinator) GetConfig() Config {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cfg
}

// GetStatus 获取服务端自举网络的综合状态视图。
func (c *Coordinator) GetStatus(ctx context.Context) StatusView {
	c.mu.Lock()
	defer c.mu.Unlock()

	view := StatusView{
		Enabled:       c.cfg.Enabled,
		Interface:     c.cfg.Interface,
		Records:       c.cfg.Records,
		Status:        StatusDisabled,
		ConfigVersion: c.cfg.Version,
	}

	if !c.cfg.Enabled {
		return view
	}

	state, err := c.store.Load()
	if err != nil {
		view.Status = StatusPending
		view.LastError = err.Error()
		return view
	}
	if state == nil || len(state.Records) == 0 {
		view.Status = StatusPending
		return view
	}

	// 按最严重状态聚合所有受管域名，避免后续正常记录覆盖先前失败记录的错误与状态。
	priority := map[RecordStatus]int{
		StatusDisabled: 0, StatusSynced: 1, StatusPending: 2, StatusSyncing: 3,
		StatusVerifying: 4, StatusWaitingAddress: 5, StatusFailed: 6, StatusBlocked: 7,
	}
	bestPriority := -1
	for _, rec := range c.cfg.Records {
		rs := state.Records[rec]
		if rs == nil {
			continue
		}
		p := priority[rs.Status]
		if p > bestPriority {
			bestPriority = p
			view.Status = rs.Status
			view.LastError = rs.LastError
		} else if p == bestPriority && view.LastError == "" && rs.LastError != "" {
			view.LastError = rs.LastError
		}
		addr := rs.ConfirmedAddress
		if addr == "" {
			addr = rs.DesiredAddress
		}
		if p == bestPriority && addr != "" {
			view.CurrentAddress = addr
		} else if view.CurrentAddress == "" && addr != "" {
			view.CurrentAddress = addr
		}
		if rs.LastSuccessTime != nil && (view.LastSuccessTime == nil || rs.LastSuccessTime.After(*view.LastSuccessTime)) {
			view.LastSuccessTime = rs.LastSuccessTime
		}
	}
	if bestPriority < 0 {
		view.Status = StatusPending
	}

	return view
}

// UpdateConfig 动态更新自举网络配置并热生效。
func (c *Coordinator) UpdateConfig(ctx context.Context, newCfg Config) error {
	// 规范化并校验
	if newCfg.Interval <= 0 {
		newCfg.Interval = 30 * time.Second
	}
	if newCfg.Debounce <= 0 {
		newCfg.Debounce = 3 * time.Second
	}
	if newCfg.MaxBackoff <= 0 {
		newCfg.MaxBackoff = 60 * time.Second
	}
	if newCfg.TTL <= 0 {
		newCfg.TTL = 300
	}

	normalizedRecords := make([]string, 0, len(newCfg.Records))
	seen := make(map[string]bool)
	for _, r := range newCfg.Records {
		rec := strings.TrimSpace(strings.ToLower(r))
		if rec != "" && !seen[rec] {
			seen[rec] = true
			normalizedRecords = append(normalizedRecords, rec)
		}
	}
	slices.Sort(normalizedRecords)
	newCfg.Records = normalizedRecords

	if newCfg.Enabled {
		if len(newCfg.Records) == 0 {
			return errors.New("server ddns records cannot be empty when self update is enabled")
		}
		if c.cfg.ConflictChecker != nil {
			if err := c.cfg.ConflictChecker(newCfg.Records); err != nil {
				return fmt.Errorf("ddns record conflict check: %w", err)
			}
		}
	}

	c.mu.Lock()
	if newCfg.Version > 0 && newCfg.Version != c.cfg.Version {
		c.mu.Unlock()
		return ErrConfigConflict
	}
	newCfg.Version = c.cfg.Version + 1
	newCfg.Interface = c.cfg.Interface

	// 先原子保存，再替换内存配置；失败时两者都保持旧值。
	if cStore, ok := c.store.(ConfigStore); ok {
		if err := cStore.SaveConfig(&PersistedConfig{
			Enabled: newCfg.Enabled,
			Records: newCfg.Records,
			Version: newCfg.Version,
		}); err != nil {
			c.mu.Unlock()
			return fmt.Errorf("save config: %w", err)
		}
	}
	c.cfg.Enabled = newCfg.Enabled
	c.cfg.Records = newCfg.Records
	c.cfg.Version = newCfg.Version

	// 动态管理 Watcher 与后台循环（Wait 必须在释放 c.mu 之后执行，防止与 OnSnapshot->Reconcile 死锁）。
	var stopWatcher *networkaddr.Watcher
	var stopDone chan struct{}
	if c.started {
		if !newCfg.Enabled {
			stopWatcher, stopDone = c.stopRunLocked()
		} else if !c.running {
			c.startRunLocked()
		}
	}
	c.mu.Unlock()

	waitCoordinatorStop(stopWatcher, stopDone)
	return c.Reconcile(ctx)
}
