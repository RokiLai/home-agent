package main

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"homeagent/internal/fileshare"
)

const (
	defaultFileShareStartupWait    = time.Second
	defaultFileShareCleanupInterval = 10 * time.Minute
)

// startFileShareAsync 在后台打开文件中转站存储，主启动流程最多等待 startupWait；
// 若外置宗卷或权限检查阻塞，立即返回指针使控制面先就绪，并在打开完成后自动切换为可用状态。
func startFileShareAsync(
	ctx context.Context,
	dir string,
	startupWait time.Duration,
	cleanupInterval time.Duration,
	logger *slog.Logger,
	openFn func(string, fileshare.Options) (*fileshare.Service, error),
) *atomic.Pointer[fileshare.Service] {
	if openFn == nil {
		openFn = fileshare.Open
	}
	if startupWait < 0 {
		startupWait = 0
	}
	if cleanupInterval <= 0 {
		cleanupInterval = defaultFileShareCleanupInterval
	}

	ptr := &atomic.Pointer[fileshare.Service]{}
	readyCh := make(chan struct{})

	go func() {
		svc, err := openFn(dir, fileshare.Options{})
		if err != nil {
			if logger != nil {
				logger.Error("fileshare_initialization_failed", "error", err)
			}
			close(readyCh)
			return
		}
		if ctx.Err() != nil {
			close(readyCh)
			return
		}
		ptr.Store(svc)
		if cleanupErr := svc.CleanupExpired(); cleanupErr != nil && logger != nil {
			logger.Warn("fileshare_startup_cleanup_failed", "error", cleanupErr)
		}
		close(readyCh)

		ticker := time.NewTicker(cleanupInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if cleanupErr := svc.CleanupExpired(); cleanupErr != nil && logger != nil {
					logger.Warn("fileshare_cleanup_failed", "error", cleanupErr)
				}
			}
		}
	}()

	timer := time.NewTimer(startupWait)
	defer timer.Stop()
	select {
	case <-readyCh:
	case <-timer.C:
		if logger != nil {
			logger.Warn("fileshare_initialization_deferred", "dir", dir, "wait", startupWait)
		}
	case <-ctx.Done():
	}
	return ptr
}
