package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInstallScriptChecksumVerification(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX shell")
	}

	repoRoot := filepath.Clean(filepath.Join("..", ".."))
	installScript := filepath.Join(repoRoot, "scripts", "install.sh")

	dummyBinary := []byte("#!/bin/sh\necho 'running agent'\nexit 0\n")
	// SHA256 of dummyBinary
	correctSHA := fmt.Sprintf("%x", sha256sumBytes(dummyBinary))
	mismatchedSHA := "0000000000000000000000000000000000000000000000000000000000000000"

	t.Run("matching checksum succeeds", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, ".sha256") {
				fmt.Fprintf(w, "%s  homeagent-agent-%s-%s\n", correctSHA, runtime.GOOS, runtime.GOARCH)
				return
			}
			w.Write(dummyBinary)
		}))
		defer server.Close()

		tempDir := t.TempDir()
		installDir := filepath.Join(tempDir, "bin")

		cmd := exec.Command("sh", installScript)
		cmd.Env = append(os.Environ(),
			"HOMEAGENT_SERVER="+server.URL,
			"HOMEAGENT_DOWNLOAD_BASE_URL="+server.URL+"/downloads",
			"HOMEAGENT_CLAIM_TOKEN=test-claim-token",
			"HOMEAGENT_INSTALL_DIR="+installDir,
		)
		if runtime.GOOS == "darwin" {
			appRoot := filepath.Join(tempDir, "HomeAgent.app")
			cmd.Env = append(os.Environ(),
				"HOMEAGENT_SERVER="+server.URL,
				"HOMEAGENT_DOWNLOAD_BASE_URL="+server.URL+"/downloads",
				"HOMEAGENT_CLAIM_TOKEN=test-claim-token",
				"HOMEAGENT_INSTALL_DIR="+filepath.Join(appRoot, "Contents", "MacOS"),
			)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("install.sh with valid checksum failed: %v\n%s", err, out)
		}
	})

	t.Run("mismatched checksum fails safely and cleans up", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, ".sha256") {
				fmt.Fprintf(w, "%s  homeagent-agent-%s-%s\n", mismatchedSHA, runtime.GOOS, runtime.GOARCH)
				return
			}
			w.Write(dummyBinary)
		}))
		defer server.Close()

		tempDir := t.TempDir()
		installDir := filepath.Join(tempDir, "bin")
		if runtime.GOOS == "darwin" {
			installDir = filepath.Join(tempDir, "HomeAgent.app", "Contents", "MacOS")
		}

		cmd := exec.Command("sh", installScript)
		cmd.Env = append(os.Environ(),
			"HOMEAGENT_SERVER="+server.URL,
			"HOMEAGENT_DOWNLOAD_BASE_URL="+server.URL+"/downloads",
			"HOMEAGENT_CLAIM_TOKEN=test-claim-token",
			"HOMEAGENT_INSTALL_DIR="+installDir,
		)
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("expected install.sh with mismatched checksum to fail, but it succeeded")
		}
		if !strings.Contains(string(out), "SHA256 checksum mismatch") {
			t.Fatalf("expected output to mention checksum mismatch, got:\n%s", out)
		}
		// Verify destination binary was not created
		destBinary := filepath.Join(installDir, "homeagent-agent")
		if _, statErr := os.Stat(destBinary); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected binary not to be installed on checksum mismatch, found: %v", statErr)
		}
	})

	t.Run("missing checksum 404 fails safely", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, ".sha256") {
				http.NotFound(w, r)
				return
			}
			w.Write(dummyBinary)
		}))
		defer server.Close()

		tempDir := t.TempDir()
		installDir := filepath.Join(tempDir, "bin")
		if runtime.GOOS == "darwin" {
			installDir = filepath.Join(tempDir, "HomeAgent.app", "Contents", "MacOS")
		}

		cmd := exec.Command("sh", installScript)
		cmd.Env = append(os.Environ(),
			"HOMEAGENT_SERVER="+server.URL,
			"HOMEAGENT_DOWNLOAD_BASE_URL="+server.URL+"/downloads",
			"HOMEAGENT_CLAIM_TOKEN=test-claim-token",
			"HOMEAGENT_INSTALL_DIR="+installDir,
		)
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("expected install.sh with 404 checksum to fail, but it succeeded, out=%s", out)
		}
		// Verify destination binary was not created
		destBinary := filepath.Join(installDir, "homeagent-agent")
		if _, statErr := os.Stat(destBinary); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected binary not to be installed on 404 checksum, found: %v", statErr)
		}
	})

	t.Run("download base URL override succeeds", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, ".sha256") {
				fmt.Fprintf(w, "%s  homeagent-agent-%s-%s\n", correctSHA, runtime.GOOS, runtime.GOARCH)
				return
			}
			w.Write(dummyBinary)
		}))
		defer server.Close()

		tempDir := t.TempDir()
		installDir := filepath.Join(tempDir, "bin")
		if runtime.GOOS == "darwin" {
			installDir = filepath.Join(tempDir, "HomeAgent.app", "Contents", "MacOS")
		}

		cmd := exec.Command("sh", installScript)
		cmd.Env = append(os.Environ(),
			"HOMEAGENT_DOWNLOAD_BASE_URL="+server.URL+"/custom-downloads",
			"HOMEAGENT_CLAIM_TOKEN=test-claim-token",
			"HOMEAGENT_INSTALL_DIR="+installDir,
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("install.sh with HOMEAGENT_DOWNLOAD_BASE_URL failed: %v\n%s", err, out)
		}
		destBinary := filepath.Join(installDir, "homeagent-agent")
		if _, statErr := os.Stat(destBinary); statErr != nil {
			t.Fatalf("expected binary to be installed, err: %v", statErr)
		}
	})

	t.Run("zero token binary only install succeeds and prints guidance", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, ".sha256") {
				fmt.Fprintf(w, "%s  homeagent-agent-%s-%s\n", correctSHA, runtime.GOOS, runtime.GOARCH)
				return
			}
			w.Write(dummyBinary)
		}))
		defer server.Close()

		tempDir := t.TempDir()
		installDir := filepath.Join(tempDir, "bin")
		if runtime.GOOS == "darwin" {
			installDir = filepath.Join(tempDir, "HomeAgent.app", "Contents", "MacOS")
		}

		cmd := exec.Command("sh", installScript)
		cmd.Env = append(os.Environ(),
			"HOMEAGENT_DOWNLOAD_BASE_URL="+server.URL+"/downloads",
			"HOMEAGENT_INSTALL_DIR="+installDir,
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("install.sh without token should succeed for binary install, got: %v\n%s", err, out)
		}
		if !strings.Contains(string(out), "HomeAgent Agent binary installed successfully") {
			t.Fatalf("expected output to mention successful binary installation, got:\n%s", out)
		}
		destBinary := filepath.Join(installDir, "homeagent-agent")
		if _, statErr := os.Stat(destBinary); statErr != nil {
			t.Fatalf("expected binary to be installed, err: %v", statErr)
		}
	})
}
