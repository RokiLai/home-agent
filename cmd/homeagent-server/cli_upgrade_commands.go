package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"homeagent/internal/api"
	"homeagent/internal/githubrelease"
	"homeagent/internal/serverupgrade"
	"homeagent/internal/version"
)

// upgradeCommand 通过 CLI 命令向指定的单个或全部设备分发自升级指令配置。
func upgradeCommand(c config, args []string) error {

	fs := flag.NewFlagSet("upgrade", flag.ContinueOnError)
	targetVer := fs.String("version", version.GetServer(), "target version")
	url := fs.String("url", "", "agent binary download URL")
	sha := fs.String("sha256", "", "SHA256 checksum of the new binary")
	force := fs.Bool("force", false, "force upgrade even if version matches")
	if err := fs.Parse(args); err != nil {
		return err
	}
	remaining := fs.Args()
	if len(remaining) < 1 {
		return errors.New("usage: homeagent-server upgrade <device-id|alias|all> [--version <ver>] [--url <url>] [--sha256 <sha256>] [--force]")
	}
	targetQuery := strings.TrimSpace(remaining[0])

	r, _, _, err := components(c)
	if err != nil {
		return err
	}

	s := &api.Server{
		Registry:     r,
		DownloadsDir: c.downloads,
	}

	if targetQuery == "all" {
		devices := r.List()
		if len(devices) == 0 {
			fmt.Println("No registered devices found.")
			return nil
		}
		count := 0
		for _, dev := range devices {
			req := api.UpgradeRequest{
				TargetVersion: *targetVer,
				URL:           *url,
				SHA256:        *sha,
				Force:         *force,
			}
			payload, err := s.ResolveUpgradePayload(dev, req, nil)
			if err != nil {
				fmt.Printf("[%s] SKIPPED: %v\n", dev.ID, err)
				continue
			}
			fmt.Printf("[%s (%s)] Target: %s, URL: %s, SHA256: %s\n", dev.ID, dev.Hostname, payload.TargetVersion, payload.URL, payload.SHA256)
			count++
		}
		fmt.Printf("[OK] Triggered upgrade configuration for %d devices.\n", count)
		return nil
	}

	// Search single device
	d, err := r.Get(targetQuery)
	if err != nil {
		found := false
		for _, dev := range r.List() {
			if strings.EqualFold(dev.Alias, targetQuery) || strings.EqualFold(dev.Hostname, targetQuery) || strings.EqualFold(dev.ID, targetQuery) {
				d = dev
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("device %q not found", targetQuery)
		}
	}

	req := api.UpgradeRequest{
		TargetVersion: *targetVer,
		URL:           *url,
		SHA256:        *sha,
		Force:         *force,
	}
	payload, err := s.ResolveUpgradePayload(d, req, nil)
	if err != nil {
		return fmt.Errorf("resolve upgrade for %s: %w", d.ID, err)
	}

	displayName := d.Alias
	if displayName == "" {
		displayName = d.Hostname
	}
	if displayName == "" {
		displayName = d.ID
	}

	fmt.Printf("[OK] Device: %s (%s), TargetVersion: %s, URL: %s, SHA256: %s\n", d.ID, displayName, payload.TargetVersion, payload.URL, payload.SHA256)
	return nil
}

// shutdownCommand 向指定的设备下发远程关机控制指令。
func shutdownCommand(c config, args []string) error {
	fs := flag.NewFlagSet("shutdown", flag.ContinueOnError)
	reason := fs.String("reason", "cli_command", "reason for shutdown")
	delay := fs.Duration("delay", 1*time.Second, "delay before shutdown")
	force := fs.Bool("force", false, "force shutdown")
	serverURL := fs.String("server", "", "server URL (defaults to http://127.0.0.1:<listen-port>)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	remaining := fs.Args()
	if len(remaining) < 1 {
		return errors.New("usage: homeagent-server shutdown <device-id|alias> [--reason <reason>] [--delay <duration>] [--force] [--server <url>]")
	}
	targetQuery := strings.TrimSpace(remaining[0])

	// 尝试通过本地 devices.json 将 alias / hostname 转换为精确 device-id
	targetID := targetQuery
	targetDisplayName := targetQuery
	if r, _, _, err := components(c); err == nil {
		if d, err := r.Get(targetQuery); err == nil {
			targetID = d.ID
			if d.Alias != "" {
				targetDisplayName = fmt.Sprintf("%s (%s)", d.ID, d.Alias)
			} else if d.Hostname != "" {
				targetDisplayName = fmt.Sprintf("%s (%s)", d.ID, d.Hostname)
			}
		} else {
			for _, dev := range r.List() {
				if strings.EqualFold(dev.Alias, targetQuery) || strings.EqualFold(dev.Hostname, targetQuery) {
					targetID = dev.ID
					targetDisplayName = fmt.Sprintf("%s (%s)", dev.ID, dev.Hostname)
					if dev.Alias != "" {
						targetDisplayName = fmt.Sprintf("%s (%s)", dev.ID, dev.Alias)
					}
					break
				}
			}
		}
	}

	srv := *serverURL
	if srv == "" {
		srv = os.Getenv("HOMEAGENT_SERVER")
	}
	if srv == "" {
		hostPort := c.listen
		if strings.HasPrefix(hostPort, ":") {
			hostPort = "127.0.0.1" + hostPort
		}
		srv = "http://" + hostPort
	}
	srv = strings.TrimRight(srv, "/")

	endpoint := fmt.Sprintf("%s/api/v1/devices/%s/shutdown", srv, targetID)
	reqBody := map[string]any{
		"reason":        *reason,
		"delay_seconds": int(delay.Seconds()),
		"force":         *force,
	}
	bodyBytes, _ := json.Marshal(reqBody)

	req, err := http.NewRequestWithContext(context.Background(), "POST", endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return fmt.Errorf("create shutdown request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("send shutdown request to %s: %w", srv, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("shutdown failed (%d): %s", resp.StatusCode, bytes.TrimSpace(body))
	}

	fmt.Printf("[OK] Remote shutdown command dispatched to %s\n", targetDisplayName)
	return nil
}

func selfUpgradeCommand(args []string) error {
	fs := flag.NewFlagSet("self-upgrade", flag.ContinueOnError)
	targetVer := fs.String("version", "", "Target version (e.g. v0.7.0, defaults to latest release)")
	repo := fs.String("repo", env("HOMEAGENT_GITHUB_REPO", "RokiLai/home-agent"), "GitHub repository (owner/repo)")
	mirror := fs.String("mirror", env("HOMEAGENT_GITHUB_MIRROR_PREFIX", ""), "Optional GitHub mirror/proxy prefix")
	token := fs.String("token", env("HOMEAGENT_GITHUB_TOKEN", env("GITHUB_TOKEN", "")), "GitHub personal access token for release querying")
	force := fs.Bool("force", false, "Force re-download and upgrade even if already on target version")
	checkOnly := fs.Bool("check-only", false, "Only check if a new version is available without upgrading")

	if err := fs.Parse(args); err != nil {
		return err
	}

	ghClient := githubrelease.NewClient(githubrelease.Config{
		Repo:         *repo,
		MirrorPrefix: *mirror,
		TokenFunc: func() string {
			return resolveGitHubToken(nil, *token)
		},
	})

	if *checkOnly {
		rel, err := ghClient.GetLatestComponentRelease(context.Background(), githubrelease.ComponentServer, true)
		if err != nil {
			return fmt.Errorf("failed to check latest release from GitHub (%s): %w", *repo, err)
		}
		currentVer := version.GetServer()
		cmp := githubrelease.CompareVersions(currentVer, rel.Version)
		fmt.Printf("Current Version: %s\n", currentVer)
		fmt.Printf("Latest Version:  %s\n", rel.Version)
		fmt.Printf("Published At:    %s\n", rel.PublishedAt.Format(time.RFC3339))
		fmt.Printf("Release URL:     %s\n", rel.HTMLURL)
		if cmp < 0 {
			fmt.Printf("Status:          New version available! Run 'homeagent-server self-upgrade' to update.\n")
		} else {
			fmt.Printf("Status:          Already up to date.\n")
		}
		return nil
	}

	fmt.Printf("[...] Checking and downloading server binary from GitHub (%s)...\n", *repo)
	res, err := serverupgrade.PerformServerSelfUpgrade(context.Background(), serverupgrade.Options{
		TargetVersion: *targetVer,
		Repo:          *repo,
		MirrorPrefix:  *mirror,
		Force:         *force,
		Client:        ghClient,
		RestartCallback: func() error {
			fmt.Printf("[OK] Server binary replaced successfully (%s -> %s).\n", version.GetServer(), *targetVer)
			fmt.Printf("[...] Exiting process to allow service manager (launchd/systemd) to restart server.\n")
			os.Exit(0)
			return nil
		},
	})
	if err != nil {
		return fmt.Errorf("self-upgrade failed: %w", err)
	}

	if !res.Updated {
		fmt.Printf("[OK] Server is already up to date (%s).\n", res.TargetVersion)
		return nil
	}

	fmt.Printf("[OK] Successfully upgraded server from %s to %s.\n", res.PreviousVersion, res.TargetVersion)
	return nil
}

var checkServerSupervised = func() bool {
	if os.Getenv("HOMEAGENT_SUPERVISED") != "true" {
		return false
	}
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	dir := filepath.Dir(exe)
	tmp, err := os.CreateTemp(dir, ".permcheck-*")
	if err != nil {
		return false
	}
	_ = tmp.Close()
	_ = os.Remove(tmp.Name())
	return true
}
