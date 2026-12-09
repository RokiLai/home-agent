package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"homeagent/internal/broker"
	"homeagent/internal/device"
	"homeagent/internal/registry"
)

func mockBannerConn(banner string) net.Conn {
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		if banner != "" {
			_, _ = server.Write([]byte(banner))
		}
	}()
	return client
}

func TestRunConnectSelfCheckSteps(t *testing.T) {
	t.Run("domain_all_passed", func(t *testing.T) {
		deps := connectProbeDeps{
			lookupIP: func(_ context.Context, host string) ([]string, error) {
				return []string{"2409:8a00::1"}, nil
			},
			dial: func(_ context.Context, _, _ string) (net.Conn, error) {
				return mockBannerConn("SSH-2.0-OpenSSH_9.6\r\n"), nil
			},
		}
		res := runConnectSelfCheck(context.Background(), "dev-1", sshConnectEndpoint{Kind: "domain", Host: "nas.example.com"}, 2222, deps)
		if res.Overall != "passed" || res.FailedStep != "" || len(res.Steps) != 3 {
			t.Fatalf("unexpected result: %+v", res)
		}
		if res.Steps[0].Status != "passed" || res.Steps[1].Status != "passed" || res.Steps[2].Status != "passed" {
			t.Fatalf("expected all 3 steps passed: %+v", res.Steps)
		}
		if !strings.Contains(res.Steps[2].Detail, "SSH-2.0-OpenSSH_9.6") {
			t.Fatalf("missing banner detail: %+v", res.Steps[2])
		}
	})

	t.Run("dns_failure_stops_early", func(t *testing.T) {
		deps := connectProbeDeps{
			lookupIP: func(_ context.Context, _ string) ([]string, error) {
				return nil, errors.New("no such host")
			},
			dial: func(_ context.Context, _, _ string) (net.Conn, error) {
				t.Fatal("dial should not run when DNS fails")
				return nil, nil
			},
		}
		res := runConnectSelfCheck(context.Background(), "dev-1", sshConnectEndpoint{Kind: "domain", Host: "missing.example.com"}, 22, deps)
		if res.Overall != "failed" || res.FailedStep != "dns" || res.Suggestion == "" {
			t.Fatalf("unexpected dns failure result: %+v", res)
		}
		if res.Steps[0].Status != "failed" || res.Steps[1].Status != "skipped" || res.Steps[2].Status != "skipped" {
			t.Fatalf("unexpected step statuses: %+v", res.Steps)
		}
	})

	t.Run("ip_skips_dns_and_detects_non_ssh_banner", func(t *testing.T) {
		deps := connectProbeDeps{
			lookupIP: func(_ context.Context, _ string) ([]string, error) {
				t.Fatal("DNS lookup should be skipped for IP literal")
				return nil, nil
			},
			dial: func(_ context.Context, _, _ string) (net.Conn, error) {
				return mockBannerConn("HTTP/1.1 400 Bad Request\r\n"), nil
			},
		}
		res := runConnectSelfCheck(context.Background(), "dev-1", sshConnectEndpoint{Kind: "ipv4", Host: "192.168.1.50"}, 22, deps)
		if res.Overall != "failed" || res.FailedStep != "ssh_banner" {
			t.Fatalf("expected ssh_banner failure, got %+v", res)
		}
		if res.Steps[0].Status != "skipped" || res.Steps[1].Status != "passed" || res.Steps[2].Status != "failed" {
			t.Fatalf("unexpected step statuses: %+v", res.Steps)
		}
	})

	t.Run("tcp_unreachable", func(t *testing.T) {
		deps := connectProbeDeps{
			dial: func(_ context.Context, _, _ string) (net.Conn, error) {
				return nil, errors.New("connection refused")
			},
		}
		res := runConnectSelfCheck(context.Background(), "dev-1", sshConnectEndpoint{Kind: "ipv4", Host: "192.168.1.50"}, 22, deps)
		if res.Overall != "failed" || res.FailedStep != "tcp" || res.Steps[2].Status != "skipped" {
			t.Fatalf("unexpected tcp failure result: %+v", res)
		}
	})
}

func TestDeviceConnectCheckRejectsArbitraryHostSSRF(t *testing.T) {
	r, err := registry.Open(filepath.Join(t.TempDir(), "devices.json"))
	if err != nil {
		t.Fatal(err)
	}
	dev := device.Device{
		ID:        "dev-1",
		Hostname:  "nas",
		OS:        "linux",
		Arch:      "amd64",
		SSHUser:   "roki",
		SSHPort:   22,
		PublicKey: "ssh-ed25519 QUFBQQ==",
		Addresses: []string{"192.168.1.50"},
	}
	if _, err := r.Save(dev); err != nil {
		t.Fatal(err)
	}
	s := &Server{
		Registry: r,
		Broker:   broker.New(),
		Token:    "secret",
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	// Reject arbitrary host not belonging to the device
	req := httptest.NewRequest(http.MethodPost, "/api/v1/devices/dev-1/connect-check", strings.NewReader(`{"host":"169.254.169.254"}`))
	req.SetPathValue("id", "dev-1")
	w := httptest.NewRecorder()
	s.deviceConnectCheckWithDeps(w, req, connectProbeDeps{
		dial: func(_ context.Context, _, _ string) (net.Conn, error) {
			t.Fatal("must not dial arbitrary host")
			return nil, nil
		},
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unregistered host, got %d body=%s", w.Code, w.Body.String())
	}

	// Allow registered device host
	okReq := httptest.NewRequest(http.MethodPost, "/api/v1/devices/dev-1/connect-check", strings.NewReader(`{"host":"192.168.1.50"}`))
	okReq.SetPathValue("id", "dev-1")
	okW := httptest.NewRecorder()
	s.deviceConnectCheckWithDeps(okW, okReq, connectProbeDeps{
		dial: func(_ context.Context, _, _ string) (net.Conn, error) {
			return mockBannerConn("SSH-2.0-OpenSSH_9.6\r\n"), nil
		},
	})
	if okW.Code != http.StatusOK {
		t.Fatalf("expected 200 for registered host, got %d body=%s", okW.Code, okW.Body.String())
	}
	var resp connectCheckResponse
	if err := json.Unmarshal(okW.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Overall != "passed" {
		t.Fatalf("expected passed, got %+v", resp)
	}
}
