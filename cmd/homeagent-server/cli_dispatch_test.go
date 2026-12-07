package main

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"homeagent/internal/version"
)

func TestCLIDispatchCompatibility(t *testing.T) {
	cases := []struct {
		name     string
		args     []string
		wantCall string
		wantArgs []string
		wantExit int
		wantErr  string
	}{
		{name: "serve", args: []string{"serve", "--data-dir", "/tmp/srv"}, wantCall: "serve"},
		{name: "devices", args: []string{"devices", "--data-dir", "/tmp/srv"}, wantCall: "list"},
		{name: "rename", args: []string{"rename", "--data-dir", "/tmp/srv", "dev-1", "nas"}, wantCall: "rename", wantArgs: []string{"dev-1", "nas"}},
		{name: "alias", args: []string{"alias", "--data-dir", "/tmp/srv", "dev-1", "nas"}, wantCall: "rename", wantArgs: []string{"dev-1", "nas"}},
		{name: "sync", args: []string{"sync", "--data-dir", "/tmp/srv", "dev-1"}, wantCall: "sync", wantArgs: []string{"dev-1"}},
		{name: "ssh-test", args: []string{"ssh-test", "--data-dir", "/tmp/srv", "dev-1"}, wantCall: "sync", wantArgs: []string{"dev-1"}},
		{name: "wake", args: []string{"wake", "--data-dir", "/tmp/srv", "dev-1"}, wantCall: "wake", wantArgs: []string{"dev-1"}},
		{name: "wol", args: []string{"wol", "--data-dir", "/tmp/srv", "dev-1"}, wantCall: "wake", wantArgs: []string{"dev-1"}},
		{name: "shutdown", args: []string{"shutdown", "--data-dir", "/tmp/srv", "dev-1"}, wantCall: "shutdown", wantArgs: []string{"dev-1"}},
		{name: "poweroff", args: []string{"poweroff", "--data-dir", "/tmp/srv", "dev-1"}, wantCall: "shutdown", wantArgs: []string{"dev-1"}},
		{name: "ipv6", args: []string{"ipv6", "--data-dir", "/tmp/srv", "dev-1"}, wantCall: "ipv6", wantArgs: []string{"dev-1"}},
		{name: "upgrade", args: []string{"upgrade", "--data-dir", "/tmp/srv", "dev-1"}, wantCall: "upgrade", wantArgs: []string{"dev-1"}},
		{name: "self-upgrade", args: []string{"self-upgrade", "--version", "v1.0.0"}, wantCall: "self-upgrade", wantArgs: []string{"--version", "v1.0.0"}},
		{name: "empty args", args: nil, wantExit: 2, wantErr: serverUsageLine},
		{name: "unknown subcommand", args: []string{"unknown-cmd"}, wantExit: 2, wantErr: serverUsageLine},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var called string
			var gotCfg config
			var gotArgs []string
			handlers := cliHandlers{
				serve:       func(c config) error { called, gotCfg = "serve", c; return nil },
				list:        func(c config) error { called, gotCfg = "list", c; return nil },
				rename:      func(c config, a []string) error { called, gotCfg, gotArgs = "rename", c, a; return nil },
				sync:        func(c config, a []string) error { called, gotCfg, gotArgs = "sync", c, a; return nil },
				wake:        func(c config, a []string) error { called, gotCfg, gotArgs = "wake", c, a; return nil },
				shutdown:    func(c config, a []string) error { called, gotCfg, gotArgs = "shutdown", c, a; return nil },
				ipv6:        func(c config, a []string) error { called, gotCfg, gotArgs = "ipv6", c, a; return nil },
				upgrade:     func(c config, a []string) error { called, gotCfg, gotArgs = "upgrade", c, a; return nil },
				selfUpgrade: func(a []string) error { called, gotArgs = "self-upgrade", a; return nil },
			}

			var stdout, stderr bytes.Buffer
			code := runCLI(tc.args, &stdout, &stderr, handlers)
			if code != tc.wantExit {
				t.Fatalf("runCLI(%v) exit = %d, want %d (stderr=%q)", tc.args, code, tc.wantExit, stderr.String())
			}
			if called != tc.wantCall {
				t.Fatalf("runCLI(%v) called = %q, want %q", tc.args, called, tc.wantCall)
			}
			if tc.wantCall != "" && tc.wantCall != "self-upgrade" && gotCfg.dataDir != "/tmp/srv" {
				t.Fatalf("runCLI(%v) dataDir = %q, want /tmp/srv", tc.args, gotCfg.dataDir)
			}
			if len(tc.wantArgs) > 0 && !reflect.DeepEqual(gotArgs, tc.wantArgs) {
				t.Fatalf("runCLI(%v) rest args = %v, want %v", tc.args, gotArgs, tc.wantArgs)
			}
			if tc.wantErr != "" && !strings.Contains(stderr.String(), tc.wantErr) {
				t.Fatalf("runCLI(%v) stderr = %q, want substring %q", tc.args, stderr.String(), tc.wantErr)
			}
		})
	}

	t.Run("handler error returns exit 1", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		handlers := cliHandlers{
			list: func(config) error { return errors.New("boom") },
		}
		code := runCLI([]string{"devices", "--data-dir", t.TempDir()}, &stdout, &stderr, handlers)
		if code != 1 {
			t.Fatalf("exit = %d, want 1", code)
		}
		if !strings.Contains(stderr.String(), "homeagent-server: boom") {
			t.Fatalf("stderr = %q, want boom error", stderr.String())
		}
	})
}

func TestCLIVersionOutputIncludesOSArch(t *testing.T) {
	want := fmt.Sprintf("homeagent-server %s (%s/%s)\n", version.GetServer(), runtime.GOOS, runtime.GOARCH)
	for _, flagName := range []string{"version", "-v", "--version"} {
		t.Run(flagName, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runCLI([]string{flagName}, &stdout, &stderr, defaultCLIHandlers())
			if code != 0 {
				t.Fatalf("%s exit = %d, want 0 (stderr=%q)", flagName, code, stderr.String())
			}
			if stdout.String() != want {
				t.Fatalf("%s stdout = %q, want %q", flagName, stdout.String(), want)
			}
			if stderr.Len() != 0 {
				t.Fatalf("%s unexpected stderr: %q", flagName, stderr.String())
			}
		})
	}
}

func TestCLIBinaryVersionAndSubcommands(t *testing.T) {
	binName := "homeagent-server"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(t.TempDir(), binName)
	buildCmd := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, string(out))
	}

	wantVer := fmt.Sprintf("homeagent-server %s (%s/%s)\n", version.GetServer(), runtime.GOOS, runtime.GOARCH)
	for _, flagName := range []string{"--version", "-v", "version"} {
		cmd := exec.Command(binPath, flagName)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s failed: %v\n%s", flagName, err, string(out))
		}
		if string(out) != wantVer {
			t.Fatalf("%s output = %q, want %q", flagName, string(out), wantVer)
		}
	}

	dataDir := t.TempDir()
	for _, tc := range []struct {
		args       []string
		wantExit   int
		wantSubstr string
	}{
		{args: []string{"devices", "--data-dir", dataDir}, wantExit: 0, wantSubstr: "HOSTNAME"},
		{args: []string{"ssh-test", "--data-dir", dataDir}, wantExit: 0},
		{args: []string{"alias", "--data-dir", dataDir}, wantExit: 1, wantSubstr: "homeagent-server:"},
		{args: []string{"wol", "--data-dir", dataDir}, wantExit: 1, wantSubstr: "homeagent-server:"},
		{args: []string{"poweroff", "--data-dir", dataDir}, wantExit: 1, wantSubstr: "homeagent-server:"},
		{args: []string{"unknown-subcommand"}, wantExit: 2, wantSubstr: serverUsageLine},
	} {
		cmd := exec.Command(binPath, tc.args...)
		out, err := cmd.CombinedOutput()
		exitCode := 0
		if err != nil {
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("exec %v failed: %v", tc.args, err)
			}
			exitCode = exitErr.ExitCode()
		}
		if exitCode != tc.wantExit {
			t.Fatalf("exec %v exit = %d, want %d (out=%q)", tc.args, exitCode, tc.wantExit, string(out))
		}
		if tc.wantSubstr != "" && !strings.Contains(string(out), tc.wantSubstr) {
			t.Fatalf("exec %v out = %q, want substring %q", tc.args, string(out), tc.wantSubstr)
		}
	}
}
