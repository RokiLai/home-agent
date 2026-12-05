package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"homeagent/internal/fileshare"
)

func TestStartFileShareAsyncFastSuccess(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := t.TempDir()
	ptr := startFileShareAsync(ctx, dir, time.Second, time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)), fileshare.Open)
	if ptr.Load() == nil {
		t.Fatal("expected initialized fileshare service when open succeeds within startupWait")
	}
}

func TestStartFileShareAsyncSlowOpenDoesNotBlockAndTransitionsReady(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := t.TempDir()
	unblock := make(chan struct{})
	openStarted := make(chan struct{})

	start := time.Now()
	ptr := startFileShareAsync(ctx, dir, 25*time.Millisecond, time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)), func(d string, opts fileshare.Options) (*fileshare.Service, error) {
		close(openStarted)
		<-unblock
		return fileshare.Open(d, opts)
	})
	elapsed := time.Since(start)
	<-openStarted

	if ptr.Load() != nil {
		t.Fatal("expected nil fileshare service while open is blocked past startupWait")
	}
	if elapsed > 300*time.Millisecond {
		t.Fatalf("startFileShareAsync blocked for %v past startupWait", elapsed)
	}

	close(unblock)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ptr.Load() != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("fileshare service did not become ready after unblock")
}

func TestStartFileShareAsyncErrorAndCanceledContext(t *testing.T) {
	t.Run("open error leaves pointer nil without blocking", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		ptr := startFileShareAsync(ctx, t.TempDir(), time.Second, time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)), func(string, fileshare.Options) (*fileshare.Service, error) {
			return nil, errors.New("disk offline")
		})
		if ptr.Load() != nil {
			t.Fatal("expected nil fileshare service when open returns error")
		}
	})

	t.Run("canceled context drops late open result", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		dir := t.TempDir()
		unblock := make(chan struct{})
		done := make(chan struct{})
		var opened atomic.Bool

		ptr := startFileShareAsync(ctx, dir, 15*time.Millisecond, time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil)), func(d string, opts fileshare.Options) (*fileshare.Service, error) {
			<-unblock
			svc, err := fileshare.Open(d, opts)
			opened.Store(err == nil)
			close(done)
			return svc, err
		})
		cancel()
		close(unblock)
		<-done

		if !opened.Load() {
			t.Fatal("expected test open callback to finish")
		}
		// Give background goroutine a brief moment to check ctx.Err() before returning.
		time.Sleep(20 * time.Millisecond)
		if ptr.Load() != nil {
			t.Fatal("expected canceled context not to publish late fileshare service")
		}
	})
}
