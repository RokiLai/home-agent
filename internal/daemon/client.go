package daemon

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"homeagent/internal/githubsync"
)

// Config 保存 Agent 守护进程连接控制平面 SSE 的各项参数、重连退避策略与公钥路径。
type Config struct {
	ServerURL          string
	ServerURLs         []string
	Token              string
	DeviceID           string
	AuthorizedKeysPath string
	DropbearKeysPath   string
	GitHubKeyPath      string
	GHHostsPath        string
	SSHConfigPath      string
	Logger             *slog.Logger
	HTTPClient         *http.Client
	RetryInitialWait   time.Duration
	RetryMaxWait       time.Duration
	RestartCallback    func() error
	ShutdownRunner     CommandRunner
	CommandLedgerPath  string
}

// Daemon 维护与 HomeAgent 控制平面的长连接，监听并分发 SSE 事件（密钥同步、升级、GitHub 凭据同步等）。
type Daemon struct {
	cfg                 Config
	log                 *slog.Logger
	mu                  sync.RWMutex
	activeServerURL     string
	ledger              *commandLedger
	applyKeyRetryDelays []time.Duration
}

type commandIDContextKey struct{}

// New 初始化 Agent Daemon 实例，校验必填参数并自动补全平台默认路径。
func New(cfg Config) (*Daemon, error) {
	if len(cfg.ServerURLs) == 0 && cfg.ServerURL != "" {
		cfg.ServerURLs = []string{cfg.ServerURL}
	}
	if cfg.ServerURL == "" && len(cfg.ServerURLs) > 0 {
		cfg.ServerURL = cfg.ServerURLs[0]
	}
	if len(cfg.ServerURLs) == 0 || cfg.Token == "" || cfg.DeviceID == "" {
		return nil, errors.New("server URL(s), token, and device ID are required")
	}

	for i, u := range cfg.ServerURLs {
		cfg.ServerURLs[i] = strings.TrimRight(strings.TrimSpace(u), "/")
	}
	cfg.ServerURL = cfg.ServerURLs[0]

	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{
			Timeout: 0, // 长连接 SSE 流，流式读取无总超时
			Transport: &http.Transport{
				Proxy: http.ProxyFromEnvironment,
				DialContext: (&net.Dialer{
					Timeout:   5 * time.Second,
					KeepAlive: 30 * time.Second,
				}).DialContext,
				ForceAttemptHTTP2:     true,
				MaxIdleConns:          10,
				IdleConnTimeout:       90 * time.Second,
				TLSHandshakeTimeout:   5 * time.Second,
				ResponseHeaderTimeout: 5 * time.Second,
				ExpectContinueTimeout: 1 * time.Second,
			},
		}
	}
	if cfg.RetryInitialWait <= 0 {
		cfg.RetryInitialWait = 1 * time.Second
	}
	if cfg.RetryMaxWait <= 0 {
		cfg.RetryMaxWait = 30 * time.Second
	}
	if cfg.AuthorizedKeysPath == "" {
		p, err := DefaultAuthorizedKeysPath()
		if err != nil {
			return nil, err
		}
		cfg.AuthorizedKeysPath = p
	}
	if cfg.DropbearKeysPath == "" {
		cfg.DropbearKeysPath = DefaultDropbearKeysPath()
	}
	if cfg.GitHubKeyPath == "" {
		sshDir, err := githubsync.DefaultSSHDir()
		if err == nil {
			cfg.GitHubKeyPath = filepath.Join(sshDir, githubsync.DefaultGitHubKeyFilename)
		}
	}
	if cfg.GHHostsPath == "" {
		p, err := githubsync.DefaultGitHubHostsPath()
		if err == nil {
			cfg.GHHostsPath = p
		}
	}
	if cfg.SSHConfigPath == "" {
		p, err := githubsync.DefaultSSHConfigPath()
		if err == nil {
			cfg.SSHConfigPath = p
		}
	}
	ledger, err := openCommandLedger(cfg.CommandLedgerPath)
	if err != nil {
		return nil, fmt.Errorf("open command ledger: %w", err)
	}
	return &Daemon{
		cfg:             cfg,
		log:             cfg.Logger,
		activeServerURL: cfg.ServerURL,
		ledger:          ledger,
	}, nil
}

// GetActiveServerURL 返回当前已成功连接或首选的服务端地址。
func (d *Daemon) GetActiveServerURL() string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.activeServerURL != "" {
		return d.activeServerURL
	}
	if len(d.cfg.ServerURLs) > 0 {
		return d.cfg.ServerURLs[0]
	}
	return d.cfg.ServerURL
}

func (d *Daemon) setActiveServerURL(url string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.activeServerURL = strings.TrimRight(strings.TrimSpace(url), "/")
}

// GetServerURLs 返回所有配置的候选服务端地址列表。
func (d *Daemon) GetServerURLs() []string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if len(d.cfg.ServerURLs) > 0 {
		return append([]string(nil), d.cfg.ServerURLs...)
	}
	if d.cfg.ServerURL != "" {
		return []string{d.cfg.ServerURL}
	}
	return nil
}

// Run 启动守护进程主循环，包含自动指数退避重连、抖动及优雅停机信号捕获。
func (d *Daemon) Run(ctx context.Context) error {

	backoff := d.cfg.RetryInitialWait

	d.log.Info("agent_daemon_started", "device_id", d.cfg.DeviceID, "servers", d.GetServerURLs())
	d.recoverInterruptedCommands(ctx)
	go d.retryCommittedAcks(ctx)

	for {
		select {
		case <-ctx.Done():
			d.log.Info("agent_daemon_stopping", "reason", ctx.Err())
			return ctx.Err()
		default:
		}

		err := d.connectAndListen(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}

		d.log.Warn("sse_connection_lost_reconnecting", "error", err, "retry_in", backoff)

		// Sleep with jitter
		jitter := d.calculateJitter(backoff)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff + jitter):
		}

		// Exponential backoff increase
		backoff = backoff * 2
		if backoff > d.cfg.RetryMaxWait {
			backoff = d.cfg.RetryMaxWait
		}
	}
}

func (d *Daemon) retryCommittedAcks(ctx context.Context) {
	delay := time.Second
	for {
		pending := d.ledger.pendingAcks()
		failed := false
		for _, ack := range pending {
			if err := d.postAck(ctx, ack); err != nil {
				failed = true
			}
		}
		if failed {
			delay *= 2
			if delay > 30*time.Second {
				delay = 30 * time.Second
			}
		} else if len(pending) > 0 {
			delay = time.Second
		} else {
			delay = 30 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func (d *Daemon) connectAndListen(ctx context.Context) error {
	urls := d.GetServerURLs()
	var lastErr error

	for _, srvURL := range urls {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		endpoint := fmt.Sprintf("%s/api/v1/devices/%s/events", srvURL, d.cfg.DeviceID)
		req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
		if err != nil {
			lastErr = fmt.Errorf("create request (%s): %w", srvURL, err)
			continue
		}
		req.Header.Set("Authorization", "Bearer "+d.cfg.Token)
		req.Header.Set("Accept", "text/event-stream")
		if lastEventID := d.ledger.lastEventID(); lastEventID != "" {
			req.Header.Set("Last-Event-ID", lastEventID)
		}

		resp, err := d.cfg.HTTPClient.Do(req)
		if err != nil {
			lastErr = fmt.Errorf("connect to SSE endpoint (%s): %w", srvURL, err)
			d.log.Debug("sse_candidate_unreachable", "server", srvURL, "error", err)
			continue
		}

		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
			resp.Body.Close()
			lastErr = fmt.Errorf("unexpected HTTP %d from %s: %s", resp.StatusCode, srvURL, bytes.TrimSpace(body))
			d.log.Debug("sse_candidate_rejected", "server", srvURL, "status", resp.StatusCode)
			continue
		}

		d.setActiveServerURL(srvURL)
		d.log.Info("sse_connected_successfully", "device_id", d.cfg.DeviceID, "server", srvURL)

		return d.readStream(ctx, resp.Body)
	}

	return lastErr
}

func (d *Daemon) readStream(ctx context.Context, body io.ReadCloser) error {
	defer body.Close()
	reader := bufio.NewReader(body)
	var currentEvent, currentData, currentID string

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		line, err := reader.ReadString('\n')
		if err != nil {
			return fmt.Errorf("stream read error: %w", err)
		}

		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			// Empty line indicates dispatch of event
			if currentEvent != "" || currentData != "" {
				if currentID != "" {
					if err := d.ledger.recordEventID(currentID); err != nil {
						d.log.Error("sse_event_cursor_persist_failed", "event_id", currentID, "error", err)
					}
				}
				eventCtx := ctx
				if currentID != "" {
					eventCtx = context.WithValue(ctx, commandIDContextKey{}, currentID)
				}
				d.handleEvent(eventCtx, currentEvent, currentData)
				currentEvent = ""
				currentData = ""
				currentID = ""
			}
			continue
		}

		if strings.HasPrefix(line, ":") {
			// SSE comment / keep-alive
			continue
		}

		if strings.HasPrefix(line, "event:") {
			currentEvent = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "id:") {
			currentID = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
		} else if strings.HasPrefix(line, "data:") {
			dataVal := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if currentData == "" {
				currentData = dataVal
			} else {
				currentData = currentData + "\n" + dataVal
			}
		}
	}
}
