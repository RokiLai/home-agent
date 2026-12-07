package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Execute the real downloader against a local HTTP server, without adding a
// production endpoint override or passing enrollment credentials to GitHub.
func TestInstallerDownloaderBridge(t *testing.T) {
	if os.Getenv("HOMEAGENT_INSTALLER_BRIDGE") != "1" {
		return
	}
	args := os.Args
	for len(args) > 0 && args[0] != "--" {
		args = args[1:]
	}
	args = args[1:]
	required := map[string]string{"--connect-timeout": "10", "--max-time": "120", "-A": "HomeAgent-Installer"}
	if strings.Contains(filepath.Base(os.Getenv("HOMEAGENT_INSTALLER_DOWNLOADER")), "wget") {
		required = map[string]string{"-T": "10", "-U": "HomeAgent-Installer"}
	}
	for flag, value := range required {
		found := false
		for i := 0; i+1 < len(args); i++ {
			if args[i] == flag && args[i+1] == value {
				found = true
				if os.Getenv("HOMEAGENT_INSTALLER_SHORT_TIMEOUT") == "1" && (flag == "--max-time" || flag == "-T") {
					args[i+1] = "1"
				}
			}
		}
		if !found {
			fmt.Fprintln(os.Stderr, "missing required downloader bound or user agent", flag)
			os.Exit(1)
		}
	}
	for i, arg := range args {
		if strings.HasPrefix(arg, "https://api.github.com/") || strings.HasPrefix(arg, "https://github.com/") {
			u, err := url.Parse(arg)
			if err != nil {
				panic(err)
			}
			args[i] = os.Getenv("HOMEAGENT_INSTALLER_HTTP") + u.RequestURI()
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if os.Getenv("HOMEAGENT_INSTALLER_SHORT_TIMEOUT") == "1" {
		var shortCancel context.CancelFunc
		ctx, shortCancel = context.WithTimeout(ctx, 2*time.Second)
		defer shortCancel()
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	go func() {
		select {
		case <-signals:
			cancel()
		case <-ctx.Done():
		}
	}()
	cmd := exec.CommandContext(ctx, os.Getenv("HOMEAGENT_INSTALLER_DOWNLOADER"), args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			os.Exit(e.ExitCode())
		}
		os.Exit(1)
	}
	os.Exit(0)
}

type installerCase struct {
	name                    string
	pages                   []string
	links                   map[int]string
	version, base, checksum string
	status                  int
	enroll                  bool
	redirect                bool
	timeout                 bool
	watchdog                bool
	checksumStatus          int
	claimExit, serviceExit  int
	wantTag, wantError      string
	wantPages               int
}

func installerReleaseCases(t *testing.T) []installerCase {
	t.Helper()
	fixtureBytes, err := os.ReadFile("testdata/安装发布响应.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Release map[string]any `json:"release"`
	}
	if err = json.Unmarshal(fixtureBytes, &fixture); err != nil {
		t.Fatal(err)
	}
	release := func(tag string, modify func(map[string]any)) string {
		b, _ := json.Marshal(fixture.Release)
		var r map[string]any
		_ = json.Unmarshal(b, &r)
		r["tag_name"] = tag
		if modify != nil {
			modify(r)
		}
		b, _ = json.Marshal(r)
		return string(b)
	}
	good := release("agent-v0.6.24", nil)
	array := func(items ...string) string { return "[" + strings.Join(items, ",") + "]" }
	full := make([]string, 100)
	for i := range full {
		full[i] = release("server-v9.0.0", nil)
	}
	full[30] = release("agent-v0.6.9", nil)
	cases := []installerCase{
		{name: "highest stable agent with nested escaped decoys", pages: []string{array(release("agent-v0.6.9", nil), good, release("server-v9.0.0", nil), release("agent-v9.0.0", func(r map[string]any) { r["draft"] = true }), release("agent-v8.0.0", func(r map[string]any) { r["prerelease"] = true }), release("agent-v7.0.0-rc.1", nil), release("agent-v0.6.2", func(r map[string]any) {
			r["body"] = "escaped \"tag_name\":\"agent-v999.0.0\"\\\n雪😀"
			r["author"] = map[string]any{"tag_name": "agent-v999.0.0"}
		}))}, wantTag: "agent-v0.6.24", wantPages: 1},
		{name: "full page without link", pages: []string{array(full...), array(good)}, wantTag: "agent-v0.6.24", wantPages: 2},
		{name: "empty terminal page", pages: []string{array(append(full[:99], good)...), "[]"}, wantTag: "agent-v0.6.24", wantPages: 2},
		{name: "link follows fixed next page", pages: []string{array(release("agent-v0.6.9", nil)), array(good)}, links: map[int]string{1: `<https://untrusted.invalid/anything>; rel="next"`}, wantTag: "agent-v0.6.24", wantPages: 2},
		{name: "explicit agent tag", version: "agent-v0.6.24", wantTag: "agent-v0.6.24"},
		{name: "legacy exact tag", version: "v0.6.15", wantTag: "v0.6.15"},
		{name: "explicit source overrides version", base: "/custom", version: "server-invalid", wantTag: "custom"},
		{name: "invalid version", version: "server-v0.6.24", wantError: "invalid"},
		{name: "multiline version", version: "agent-v0.6.24\ninvalid", wantError: "invalid"},
		{name: "trailing newline version", version: "agent-v0.6.24\n", wantError: "invalid"},
		{name: "leading zero", version: "agent-v00.6.24", wantError: "invalid"},
		{name: "injection", version: "agent-v0.6.24/../bad", wantError: "invalid"},
		{name: "no candidate", pages: []string{array(release("server-v9.0.0", nil))}, wantError: "no stable Agent", wantPages: 1},
		{name: "incomplete scan", pages: []string{array(full...)}, wantError: "incomplete", wantPages: 10},
		{name: "invalid utf8", pages: []string{array(strings.Replace(good, `"draft":false`, `"body":"`+string([]byte{0xff})+`","draft":false`, 1))}, wantError: "invalid", wantPages: 1},
		{name: "invalid json", pages: []string{`[{"tag_name":`}, wantError: "invalid", wantPages: 1},
		{name: "top level object", pages: []string{good}, wantError: "invalid", wantPages: 1},
		{name: "duplicate field", pages: []string{array(strings.Replace(good, `"draft":false`, `"draft":true,"draft":false`, 1))}, wantError: "invalid", wantPages: 1},
		{name: "escaped duplicate field", pages: []string{array(strings.Replace(good, `"draft":false`, `"dr\u0061ft":true,"draft":false`, 1))}, wantError: "invalid", wantPages: 1},
		{name: "wrong boolean type", pages: []string{array(release("agent-v0.6.24", func(r map[string]any) { r["draft"] = "false" }))}, wantError: "invalid", wantPages: 1},
		{name: "missing critical field", pages: []string{array(release("agent-v0.6.24", func(r map[string]any) { delete(r, "prerelease") }))}, wantError: "invalid", wantPages: 1},
		{name: "wrong assets type", pages: []string{array(release("agent-v0.6.24", func(r map[string]any) { r["assets"] = true }))}, wantError: "invalid", wantPages: 1},
		{name: "missing asset no fallback", pages: []string{array(release("agent-v0.6.23", nil), release("agent-v0.6.24", func(r map[string]any) { r["assets"] = []any{} }))}, wantError: "assets", wantPages: 1},
		{name: "missing binary", pages: []string{array(release("agent-v0.6.24", func(r map[string]any) {
			r["assets"] = []any{map[string]any{"name": "homeagent-agent-linux-amd64.sha256"}, map[string]any{"name": "homeagent-agent-windows-amd64.exe.sha256"}}
		}))}, wantError: "assets", wantPages: 1},
		{name: "missing checksum asset", pages: []string{array(release("agent-v0.6.24", func(r map[string]any) {
			r["assets"] = []any{map[string]any{"name": "homeagent-agent-linux-amd64"}, map[string]any{"name": "homeagent-agent-windows-amd64.exe"}}
		}))}, wantError: "assets", wantPages: 1},
		{name: "duplicate asset", pages: []string{array(release("agent-v0.6.24", func(r map[string]any) {
			r["assets"] = []any{map[string]any{"name": "homeagent-agent-linux-amd64"}, map[string]any{"name": "homeagent-agent-linux-amd64"}, map[string]any{"name": "homeagent-agent-linux-amd64.sha256"}, map[string]any{"name": "homeagent-agent-windows-amd64.exe"}, map[string]any{"name": "homeagent-agent-windows-amd64.exe"}, map[string]any{"name": "homeagent-agent-windows-amd64.exe.sha256"}}
		}))}, wantError: "assets", wantPages: 1},
		{name: "rate limited", status: 429, wantError: "", wantPages: 1},
		{name: "download missing", version: "agent-v0.6.24", status: 404, wantError: ""},
		{name: "abnormal redirect", base: "/custom", redirect: true},
		{name: "download timeout", base: "/custom", timeout: true},
		{name: "missing checksum", base: "/custom", checksumStatus: 404},
		{name: "plain digest", base: "/custom", checksum: "plain", wantTag: "custom"},
		{name: "binary checksum marker", base: "/custom", checksum: "star", wantTag: "custom"},
		{name: "blank extra checksum line", base: "/custom", checksum: "blank-line", wantError: "checksum"},
		{name: "malformed checksum", base: "/custom", checksum: "malformed", wantError: "checksum"},
		{name: "wrong checksum filename", base: "/custom", checksum: "wrong-name", wantError: "checksum"},
		{name: "multiple checksums", base: "/custom", checksum: "multiple", wantError: "checksum"},
		{name: "checksum mismatch", base: "/custom", checksum: "mismatch", wantError: "checksum"},
		{name: "successful enrollment", base: "/custom", enroll: true, wantTag: "custom"},
		{name: "claim failure", base: "/custom", claimExit: 7, wantError: ""},
		{name: "service failure", base: "/custom", serviceExit: 8, wantError: ""},
	}
	return cases
}

func TestInstallerReleaseContract(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX installer is covered on POSIX hosts")
	}
	for _, tool := range []string{"curl", "wget"} {
		t.Run(tool, func(t *testing.T) {
			downloader, err := exec.LookPath(tool)
			if err != nil {
				t.Fatalf("real %s is required for installer acceptance: %v", tool, err)
			}
			for _, tc := range installerReleaseCases(t) {
				t.Run(tc.name, func(t *testing.T) { runInstallerCase(t, tool, downloader, tc, nil) })
			}
		})
	}
}

// This test executes the complete Windows script with a real native .exe stub.
// It must be run on Windows PowerShell 5.1, not satisfied by source assertions.
func TestInstallerReleaseWindowsContract(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires a real Windows PowerShell 5.1 host")
	}
	powershell, err := exec.LookPath("powershell.exe")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "agent.go")
	binary := filepath.Join(dir, "agent.exe")
	program := `package main
import("os";"strconv")
func main(){f,e:=os.OpenFile(os.Getenv("HA_TEST_CALLS"),os.O_CREATE|os.O_APPEND|os.O_WRONLY,0600);if e!=nil{panic(e)};defer f.Close();f.WriteString(os.Args[1]+"\n");code:=0;if os.Args[1]=="claim"{code,_=strconv.Atoi(os.Getenv("HA_TEST_CLAIM_EXIT"))}else{code,_=strconv.Atoi(os.Getenv("HA_TEST_SERVICE_EXIT"))};os.Exit(code)}
`
	if err = os.WriteFile(source, []byte(program), 0600); err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "build", "-o", binary, source)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("stub build: %v %s", err, out)
	}
	payload, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range installerReleaseCases(t) {
		t.Run(tc.name, func(t *testing.T) { runInstallerCase(t, "powershell", powershell, tc, payload) })
	}
}

func TestInstallerWgetWallDeadline(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX watchdog")
	}
	wget, err := exec.LookPath("wget")
	if err != nil {
		t.Fatal(err)
	}
	runInstallerCase(t, "wget", wget, installerCase{name: "wall deadline", base: "/custom", watchdog: true}, nil)
}
