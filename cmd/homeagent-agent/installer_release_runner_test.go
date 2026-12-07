package main

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func runInstallerCase(t *testing.T, tool, downloader string, tc installerCase, windowsPayload []byte) {
	t.Helper()
	temp := t.TempDir()
	bin := filepath.Join(temp, "bin")
	install := filepath.Join(temp, "installed")
	scratch := filepath.Join(temp, "scratch")
	for _, dir := range []string{bin, install, scratch} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	calls := filepath.Join(temp, "calls")
	payload := fmt.Sprintf("#!/bin/sh\necho \"$1\" >> '%s'\ncase \"$1\" in claim) exit %d;; service) exit %d;; esac\n", calls, tc.claimExit, tc.serviceExit)
	if windowsPayload != nil {
		payload = string(windowsPayload)
	}
	asset := "homeagent-agent-linux-amd64"
	if windowsPayload != nil {
		asset = "homeagent-agent-windows-amd64.exe"
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(payload)))
	var mu sync.Mutex
	var requests []string
	pageCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, r.URL.RequestURI())
		if r.Header.Get("Authorization") != "" {
			t.Error("enrollment credential leaked to release/download request")
		}
		if strings.Contains(r.URL.Path, "/releases?") {
			t.Error("query incorrectly included in path")
		}
		if r.URL.Path == "/repos/RokiLai/home-agent/releases" {
			pageCount++
			if tc.status != 0 {
				w.WriteHeader(tc.status)
				return
			}
			if r.URL.Query().Get("per_page") != "100" || r.URL.Query().Get("page") != fmt.Sprint(pageCount) {
				t.Error("wrong fixed pagination", r.URL)
			}
			if r.UserAgent() == "" {
				t.Error("missing User-Agent")
			}
			if link := tc.links[pageCount]; link != "" {
				w.Header().Set("Link", link)
			}
			if len(tc.pages) == 0 {
				t.Error("unexpected release discovery")
				http.Error(w, "unexpected", 500)
				return
			}
			idx := pageCount - 1
			if idx >= len(tc.pages) {
				idx = len(tc.pages) - 1
			}
			fmt.Fprint(w, tc.pages[idx])
			return
		}
		if tc.status != 0 {
			w.WriteHeader(tc.status)
			return
		}
		if tc.timeout || tc.watchdog {
			delay := 1500 * time.Millisecond
			if tc.watchdog {
				delay = 3 * time.Second
			}
			if windowsPayload != nil {
				delay = 11 * time.Second
			}
			time.Sleep(delay)
		}
		if tc.redirect {
			w.Header().Set("Location", "file:///tmp/untrusted-agent")
			w.WriteHeader(302)
			return
		}
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			if tc.checksumStatus != 0 {
				w.WriteHeader(tc.checksumStatus)
				return
			}
			switch tc.checksum {
			case "plain":
				fmt.Fprintln(w, digest)
			case "star":
				fmt.Fprintln(w, digest+" *"+asset)
			case "blank-line":
				fmt.Fprintln(w, digest+"\n")
			case "malformed":
				fmt.Fprintln(w, "not-a-digest")
			case "wrong-name":
				fmt.Fprintln(w, digest+"  other-agent")
			case "multiple":
				fmt.Fprintln(w, digest+"\n"+digest)
			case "mismatch":
				fmt.Fprintln(w, strings.Repeat("0", 64))
			default:
				fmt.Fprintln(w, digest+"  "+asset)
			}
			return
		}
		fmt.Fprint(w, payload)
	}))
	defer server.Close()
	if windowsPayload == nil {
		for _, name := range []string{"awk", "tr", "mktemp", "rm", "chmod", "dirname", "cat", "mkdir", "cp", "sh", "sleep"} {
			path, err := exec.LookPath(name)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.Symlink(path, filepath.Join(bin, name)); err != nil {
				t.Fatal(err)
			}
		}
		hashTool := "sha256sum"
		hashPath, hashErr := exec.LookPath(hashTool)
		if hashErr != nil {
			hashTool = "shasum"
			hashPath, hashErr = exec.LookPath(hashTool)
		}
		if hashErr != nil {
			t.Fatal("a real SHA256 tool is required", hashErr)
		}
		if err := os.Symlink(hashPath, filepath.Join(bin, hashTool)); err != nil {
			t.Fatal(err)
		}
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		wrapper := fmt.Sprintf("#!/bin/sh\nexec '%s' -test.run '^TestInstallerDownloaderBridge$' -- \"$@\"\n", strings.ReplaceAll(exe, "'", "'\\''"))
		for name, content := range map[string]string{tool: wrapper, "uname": "#!/bin/sh\n[ \"$1\" = -s ] && echo Linux || echo x86_64\n"} {
			if err = os.WriteFile(filepath.Join(bin, name), []byte(content), 0755); err != nil {
				t.Fatal(err)
			}
		}
	}
	binaryName := "homeagent-agent"
	if windowsPayload != nil {
		binaryName += ".exe"
	}
	dest := filepath.Join(install, binaryName)
	if err := os.WriteFile(dest, []byte("existing"), 0755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "../../scripts/install.sh")
	if tc.watchdog {
		data, err := os.ReadFile("../../scripts/install.sh")
		if err != nil {
			t.Fatal(err)
		}
		copyPath := filepath.Join(temp, "install.sh")
		if err = os.WriteFile(copyPath, []byte(strings.ReplaceAll(string(data), "sleep 120", "sleep 1")), 0600); err != nil {
			t.Fatal(err)
		}
		cmd = exec.Command("/bin/sh", copyPath)
	}
	// Supply a closed environment: inherited developer overrides must not bypass discovery.
	cmd.Env = []string{"PATH=" + bin, "LC_ALL=en_US.UTF-8", "HOME=" + temp, "TMPDIR=" + scratch, "HOMEAGENT_SERVER=https://private.example", "HOMEAGENT_INSTALL_DIR=" + install, "HOMEAGENT_AGENT_VERSION=" + tc.version, "HOMEAGENT_INSTALLER_BRIDGE=1", "HOMEAGENT_INSTALLER_DOWNLOADER=" + downloader, "HOMEAGENT_INSTALLER_HTTP=" + server.URL, "GORACE=atexit_sleep_ms=0"}
	if tc.timeout {
		cmd.Env = append(cmd.Env, "HOMEAGENT_INSTALLER_SHORT_TIMEOUT=1")
	}
	if tc.base != "" {
		cmd.Env = append(cmd.Env, "HOMEAGENT_DOWNLOAD_BASE_URL="+server.URL+tc.base)
	}
	if tc.enroll || tc.claimExit != 0 || tc.serviceExit != 0 {
		cmd.Env = append(cmd.Env, "HOMEAGENT_CLAIM_TOKEN=test-claim-secret")
	}
	if windowsPayload != nil {
		script, err := os.ReadFile("../../scripts/install.ps1")
		if err != nil {
			t.Fatal(err)
		}
		text := strings.ReplaceAll(strings.ReplaceAll(string(script), "https://api.github.com", server.URL), "https://github.com", server.URL)
		quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
		scriptPath := filepath.Join(temp, "install.ps1")
		if err = os.WriteFile(scriptPath, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		driver := filepath.Join(temp, "driver.ps1")
		driverText := "if ($PSVersionTable.PSVersion.Major -ne 5 -or $PSVersionTable.PSVersion.Minor -ne 1) { throw 'Windows PowerShell 5.1 required' }\nfunction Get-Service { @{ Status='Running' } }\nfunction Set-Service {}\n. " + quote(scriptPath) + "\n"
		if err = os.WriteFile(driver, []byte(driverText), 0600); err != nil {
			t.Fatal(err)
		}
		cmd = exec.Command(downloader, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", driver)
		cmd.Env = append(os.Environ(), "TEMP="+scratch, "TMP="+scratch, "HOMEAGENT_SERVER=https://private.example", "HOMEAGENT_INSTALL_DIR="+install, "HOMEAGENT_AGENT_VERSION="+tc.version, "HOMEAGENT_DOWNLOAD_BASE_URL=", "HOMEAGENT_CLAIM_TOKEN=", "HOMEAGENT_JOIN_TOKEN=", "HOMEAGENT_GITHUB_REPO=", "PROCESSOR_ARCHITECTURE=AMD64", "HA_TEST_CALLS="+calls, fmt.Sprintf("HA_TEST_CLAIM_EXIT=%d", tc.claimExit), fmt.Sprintf("HA_TEST_SERVICE_EXIT=%d", tc.serviceExit))
		if tc.base != "" {
			cmd.Env = append(cmd.Env, "HOMEAGENT_DOWNLOAD_BASE_URL="+server.URL+tc.base)
		}
		if tc.enroll || tc.claimExit != 0 || tc.serviceExit != 0 {
			cmd.Env = append(cmd.Env, "HOMEAGENT_CLAIM_TOKEN=test-claim-secret")
		}
	}
	started := time.Now()
	out, runErr := cmd.CombinedOutput()
	if tc.watchdog && time.Since(started) > 2500*time.Millisecond {
		t.Error("wall-clock watchdog did not terminate stalled transfer promptly")
	}
	wantFailure := tc.wantTag == "" || tc.status != 0 || tc.claimExit != 0 || tc.serviceExit != 0
	if wantFailure != (runErr != nil) {
		t.Fatalf("wantFailure=%v err=%v output=%s", wantFailure, runErr, out)
	}
	if tc.wantError != "" && !strings.Contains(string(out), tc.wantError) {
		t.Fatalf("missing error %q: %s", tc.wantError, out)
	}
	mu.Lock()
	gotPages := pageCount
	gotRequests := append([]string(nil), requests...)
	mu.Unlock()
	if gotPages != tc.wantPages {
		t.Errorf("discovery pages=%d want %d; requests=%v", gotPages, tc.wantPages, gotRequests)
	}
	if tc.wantTag != "" {
		path := "/RokiLai/home-agent/releases/download/" + tc.wantTag + "/" + asset
		if tc.wantTag == "custom" {
			path = "/custom/" + asset
		}
		if !reflect.DeepEqual(gotRequests[len(gotRequests)-2:], []string{path, path + ".sha256"}) {
			t.Errorf("wrong asset requests: %v", gotRequests)
		}
	}
	installed, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	wantInstalled := !wantFailure || tc.claimExit != 0 || tc.serviceExit != 0
	if wantInstalled && string(installed) != payload {
		t.Error("installed content does not match verified artifact")
	}
	if !wantInstalled && string(installed) != "existing" {
		t.Error("failed installation changed existing binary")
	}
	data, _ := os.ReadFile(calls)
	wantCalls := ""
	if tc.claimExit != 0 {
		wantCalls = "claim\n"
	}
	if tc.enroll || tc.serviceExit != 0 {
		wantCalls = "claim\nservice\n"
	}
	if string(data) != wantCalls {
		t.Errorf("subcommand calls=%q want %q", data, wantCalls)
	}
	if wantFailure && strings.Contains(string(out), "successfully") {
		t.Error("failed operation reported success")
	}
	entries, err := os.ReadDir(scratch)
	if err != nil || len(entries) != 0 {
		t.Errorf("temporary files remain: %v %v", entries, err)
	}
}
