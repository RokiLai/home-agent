package ui

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBrowserLayoutAndAccessibility(t *testing.T) {
	t.Parallel()
	var authMu sync.Mutex
	isLoggedIn := false

	mux := http.NewServeMux()
	uiHandler := Handler()

	mux.HandleFunc("/api/v1/auth/me", func(w http.ResponseWriter, r *http.Request) {
		authMu.Lock()
		defer authMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if !isLoggedIn {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		w.Write([]byte(`{"user_id":"usr-owner","username":"admin","role":"owner","permissions":["instance.settings.manage"]}`))
	})

	mux.HandleFunc("/api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) {
		authMu.Lock()
		isLoggedIn = true
		authMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"success":true,"username":"admin"}`))
	})

	mux.HandleFunc("/api/v1/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		authMu.Lock()
		isLoggedIn = false
		authMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"success":true}`))
	})

	mux.HandleFunc("/api/v1/devices", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mockDevices := map[string]interface{}{
			"server_hash": "a1b2c3d4e5f6",
			"devices": []map[string]interface{}{
				{
					"id":                  "dev-test-1",
					"hostname":            "MacBook-Pro-Test",
					"alias":               "开发主力机",
					"mac":                 "02:00:00:00:00:01",
					"agent_version":       "v0.7.0",
					"os":                  "darwin",
					"arch":                "arm64",
					"ssh_user":            "admin",
					"ssh_port":            22,
					"addresses":           []string{"192.168.1.100", "192.168.1.101", "2001:db8:8207::1"},
					"ddns_domain":         "mac.home.internal",
					"sync_status":         "synced",
					"applied_hash":        "a1b2c3d4e5f6",
					"sync_updated_at":     time.Now().Format(time.RFC3339),
					"github_sync_enabled": true,
					"github_status":       "synced",
					"connected":           true,
					"health": map[string]interface{}{
						"status":  "healthy",
						"reasons": []interface{}{},
						"facts": map[string]interface{}{
							"observed_at":            time.Now().Format(time.RFC3339),
							"uptime_seconds":         7200,
							"logical_cpu_count":      8,
							"memory_total_bytes":     17179869184,
							"memory_available_bytes": 4294967296,
							"disk_total_bytes":       107374182400,
							"disk_available_bytes":   53687091200,
							"disk_mount":             "/",
						},
					},
				},
				{
					"id":                  "dev-test-2",
					"hostname":            "Debian-Server-NAS",
					"alias":               "存储服务器",
					"mac":                 "aa:bb:cc:dd:ee:ff",
					"agent_version":       "v0.7.0",
					"os":                  "linux",
					"arch":                "amd64",
					"ssh_user":            "root",
					"ssh_port":            2222,
					"addresses":           []string{"192.168.1.200"},
					"sync_status":         "synced",
					"applied_hash":        "a1b2c3d4e5f6",
					"sync_updated_at":     time.Now().Format(time.RFC3339),
					"github_sync_enabled": false,
					"github_status":       "disconnected",
					"connected":           true,
					"health": map[string]interface{}{
						"status": "degraded",
						"facts": map[string]interface{}{
							"observed_at":       time.Now().Format(time.RFC3339),
							"uptime_seconds":    3600,
							"logical_cpu_count": 4,
						},
						"reasons": []map[string]interface{}{
							{
								"code":     "disk_warning",
								"severity": "warning",
								"summary":  "磁盘剩余空间低于 15%",
							},
						},
					},
				},
				{
					"id":            "dev-test-3",
					"hostname":      "Offline-Backup",
					"alias":         "离线备份机",
					"mac":           "02:00:00:00:00:03",
					"agent_version": "v0.7.0",
					"os":            "linux",
					"arch":          "amd64",
					"ssh_user":      "backup",
					"ssh_port":      22,
					"addresses":     []string{"192.168.1.250"},
					"sync_status":   "pending",
					"connected":     false,
					"health": map[string]interface{}{
						"status": "offline",
						"reasons": []map[string]interface{}{
							{
								"code":     "heartbeat_stale",
								"severity": "critical",
								"summary":  "设备心跳超时",
							},
						},
					},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(mockDevices)
	})

	mux.HandleFunc("/api/v1/onboarding/claim-token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"token":      "claim-token-123456",
			"expires_at": time.Now().Add(15 * time.Minute).Format(time.RFC3339),
		})
	})

	mux.HandleFunc("/api/v1/github/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"connected": true,
			"user": map[string]interface{}{
				"login":      "octocat",
				"avatar_url": "https://avatars.githubusercontent.com/u/583231",
			},
			"token_preview":        "ghp_test...",
			"synced_devices_count": 1,
			"total_devices_count":  2,
		})
	})

	mux.HandleFunc("/api/v1/commands", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"commands": []map[string]interface{}{
				{
					"id":            "cmd-001",
					"device_id":     "dev-test-1",
					"kind":          "ssh_keys",
					"status":        "succeeded",
					"created_at":    time.Now().Format(time.RFC3339),
					"error_message": "",
				},
				{
					"id":            "cmd-002",
					"device_id":     "dev-test-2",
					"kind":          "upgrade",
					"status":        "succeeded",
					"created_at":    time.Now().Format(time.RFC3339),
					"error_message": "",
				},
			},
		})
	})

	var filesMu sync.Mutex
	fileUploaded := false
	mux.HandleFunc("/api/v1/files", func(w http.ResponseWriter, r *http.Request) {
		filesMu.Lock()
		defer filesMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			_, _ = io.Copy(io.Discard, r.Body)
			time.Sleep(250 * time.Millisecond)
			fileUploaded = true
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"id":"file-uploaded","name":"browser-upload.txt","size":14,"sha256":"abc","created_at":"2026-09-15T10:00:00Z","expires_at":"2026-09-22T10:00:00Z"}`))
			return
		}
		if fileUploaded {
			w.Write([]byte(`{"files":[{"id":"file-uploaded","name":"browser-upload.txt","size":14,"sha256":"abc","created_at":"2026-09-15T10:00:00Z","expires_at":"2026-09-22T10:00:00Z"},{"id":"file-browser-1","name":"家庭共享资料.zip","size":1048576,"sha256":"0123456789abcdef","created_at":"2026-09-15T10:00:00Z","expires_at":"2026-09-22T10:00:00Z"}],"quota_bytes":21474836480,"used_bytes":1048590,"reserved_bytes":0}`))
			return
		}
		w.Write([]byte(`{"files":[{"id":"file-browser-1","name":"家庭共享资料.zip","size":1048576,"sha256":"0123456789abcdef","created_at":"2026-09-15T10:00:00Z","expires_at":"2026-09-22T10:00:00Z"}],"quota_bytes":21474836480,"used_bytes":1048576,"reserved_bytes":0}`))
	})
	mux.HandleFunc("/api/v1/files/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/links") {
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusCreated)
				w.Write([]byte(`{"id":"link-browser-1","download_url":"https://home.test/api/v1/public/files/file-browser-1/download?token=secret","expires_at":"2026-09-16T10:00:00Z"}`))
				return
			}
			w.Write([]byte(`{"links":[]}`))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/api/v1/files/settings", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"retention_days":7,"revision":1,"quota_bytes":21474836480,"used_bytes":1048576,"reserved_bytes":0}`))
	})

	mux.HandleFunc("/api/v1/batch/sync", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"success":true,"accepted":true}`))
	})

	mux.HandleFunc("/api/v1/batch/upgrade", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"success":true,"accepted":true}`))
	})

	mux.HandleFunc("/api/v1/server/network/candidates", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"detection_id":"detection-test","status":"ready","resolved_interface":"en0","resolved_address":"240e:390:1::100","record_candidates":[{"record":"home.example.com","source":"server_url","saved":false,"selected":false,"rejected":false}]}`))
	})
	mux.HandleFunc("/api/v1/server/network/validate", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"validation_status":"valid","validation_token":"validation-test","planned_address":"240e:390:1::100"}`))
	})
	mux.HandleFunc("/api/v1/server/network", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"configured":true,"enabled":false,"records":[],"status":"disabled","config_version":1,"resolved_interface":"en0","resolved_address":"240e:390:1::100"}`))
	})

	mux.HandleFunc("/api/v1/devices/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/health/events") {
			w.Write([]byte(`{"events":[]}`))
			return
		}
		w.Write([]byte(`{}`))
	})

	// Fallback to embedded UI
	mux.Handle("/static/", http.StripPrefix("/static/", uiHandler))
	mux.Handle("/", uiHandler)

	server := httptest.NewServer(mux)
	defer server.Close()

	cmd := exec.Command("node", "--test", "testdata/browser-layout.test.mjs")
	cmd.Env = append(os.Environ(), "TEST_SERVER_URL="+server.URL)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("browser layout and accessibility tests failed: %v\n%s", err, output)
	}
}
