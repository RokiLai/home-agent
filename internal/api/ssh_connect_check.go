package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

type connectCheckRequest struct {
	Host string `json:"host,omitempty"`
}

type connectCheckStep struct {
	Name       string `json:"name"`   // dns | tcp | ssh_banner
	Label      string `json:"label"`
	Status     string `json:"status"` // passed | failed | skipped
	Detail     string `json:"detail"`
	DurationMs int64  `json:"duration_ms"`
}

type connectCheckResponse struct {
	DeviceID   string             `json:"device_id"`
	Host       string             `json:"host"`
	Kind       string             `json:"kind"`
	Port       int                `json:"port"`
	Overall    string             `json:"overall"` // passed | failed
	FailedStep string             `json:"failed_step,omitempty"`
	Suggestion string             `json:"suggestion,omitempty"`
	Steps      []connectCheckStep `json:"steps"`
}

type connectProbeDeps struct {
	lookupIP func(ctx context.Context, host string) ([]string, error)
	dial     func(ctx context.Context, network, address string) (net.Conn, error)
}

func defaultConnectProbeDeps() connectProbeDeps {
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	return connectProbeDeps{
		lookupIP: func(ctx context.Context, host string) ([]string, error) {
			addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			out := make([]string, 0, len(addrs))
			for _, a := range addrs {
				out = append(out, a.IP.String())
			}
			return out, nil
		},
		dial: dialer.DialContext,
	}
}

func (s *Server) deviceConnectCheck(w http.ResponseWriter, r *http.Request) {
	s.deviceConnectCheckWithDeps(w, r, defaultConnectProbeDeps())
}

func (s *Server) deviceConnectCheckWithDeps(w http.ResponseWriter, r *http.Request, deps connectProbeDeps) {
	deviceID := r.PathValue("id")
	dev, err := s.Registry.Get(deviceID)
	if err != nil {
		statusError(w, err)
		return
	}

	var req connectCheckRequest
	if r.Body != nil {
		defer r.Body.Close()
		body, err := io.ReadAll(io.LimitReader(r.Body, 4096))
		if err != nil {
			http.Error(w, "read request failed", http.StatusBadRequest)
			return
		}
		if len(strings.TrimSpace(string(body))) > 0 {
			if err := json.Unmarshal(body, &req); err != nil {
				http.Error(w, "invalid JSON request", http.StatusBadRequest)
				return
			}
		}
	}

	info := s.buildDeviceConnectInfo(r.Context(), dev, sanitizeSSHHostAlias(preferredDeviceAlias(dev), dev.ID))
	target := info.Recommended
	if requested := strings.TrimSpace(req.Host); requested != "" {
		matched := false
		for _, ep := range info.Endpoints {
			if strings.EqualFold(ep.Host, requested) {
				target = ep
				matched = true
				break
			}
		}
		if !matched {
			http.Error(w, "requested host is not a registered endpoint of this device", http.StatusBadRequest)
			return
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	resp := runConnectSelfCheck(ctx, dev.ID, target, info.SSHPort, deps)
	writeJSON(w, http.StatusOK, resp)
}

func runConnectSelfCheck(ctx context.Context, deviceID string, target sshConnectEndpoint, port int, deps connectProbeDeps) connectCheckResponse {
	resp := connectCheckResponse{
		DeviceID: deviceID,
		Host:     target.Host,
		Kind:     target.Kind,
		Port:     port,
		Overall:  "passed",
		Steps:    make([]connectCheckStep, 0, 3),
	}

	// Step 1: DNS resolution
	dialHosts := []string{target.Host}
	if _, err := netip.ParseAddr(target.Host); err == nil {
		resp.Steps = append(resp.Steps, connectCheckStep{
			Name:   "dns",
			Label:  "DNS 解析",
			Status: "skipped",
			Detail: "目标为 IP 地址，无需 DNS 解析",
		})
	} else {
		dnsStart := time.Now()
		dnsCtx, dnsCancel := context.WithTimeout(ctx, 2*time.Second)
		resolved, err := deps.lookupIP(dnsCtx, target.Host)
		dnsCancel()
		dnsMs := time.Since(dnsStart).Milliseconds()
		if err != nil || len(resolved) == 0 {
			detail := "DNS 未返回解析记录"
			if err != nil {
				detail = err.Error()
			}
			resp.Overall = "failed"
			resp.FailedStep = "dns"
			resp.Suggestion = "请检查 DDNS 域名绑定状态与 DNS 传播，或切换至公网 IPv6 / 内网 IPv4 连接。"
			resp.Steps = append(resp.Steps,
				connectCheckStep{Name: "dns", Label: "DNS 解析", Status: "failed", Detail: detail, DurationMs: dnsMs},
				connectCheckStep{Name: "tcp", Label: "SSH 端口连通", Status: "skipped", Detail: "DNS 解析失败，已跳过"},
				connectCheckStep{Name: "ssh_banner", Label: "SSH 协议握手", Status: "skipped", Detail: "前置步骤失败，已跳过"},
			)
			return resp
		}
		dialHosts = resolved
		summary := strings.Join(resolved, ", ")
		if len(resolved) > 3 {
			summary = strings.Join(resolved[:3], ", ") + fmt.Sprintf(" 等 %d 个地址", len(resolved))
		}
		resp.Steps = append(resp.Steps, connectCheckStep{
			Name:       "dns",
			Label:      "DNS 解析",
			Status:     "passed",
			Detail:     "解析成功：" + summary,
			DurationMs: dnsMs,
		})
	}

	// Step 2: TCP reachability
	tcpStart := time.Now()
	var conn net.Conn
	var dialErr error
	var dialedIP string
	for _, h := range dialHosts {
		dialCtx, dialCancel := context.WithTimeout(ctx, 2*time.Second)
		c, err := deps.dial(dialCtx, "tcp", net.JoinHostPort(h, strconv.Itoa(port)))
		dialCancel()
		if err == nil {
			conn = c
			dialedIP = h
			dialErr = nil
			break
		}
		dialErr = err
	}
	tcpMs := time.Since(tcpStart).Milliseconds()
	if dialErr != nil || conn == nil {
		detail := "无法建立 TCP 连接"
		if dialErr != nil {
			detail = dialErr.Error()
		}
		resp.Overall = "failed"
		resp.FailedStep = "tcp"
		resp.Suggestion = "请确认设备在线（可先尝试网络唤醒）、sshd 正在监听该端口，并检查防火墙或路由器端口转发规则。"
		resp.Steps = append(resp.Steps,
			connectCheckStep{Name: "tcp", Label: "SSH 端口连通", Status: "failed", Detail: detail, DurationMs: tcpMs},
			connectCheckStep{Name: "ssh_banner", Label: "SSH 协议握手", Status: "skipped", Detail: "端口未连通，已跳过"},
		)
		return resp
	}
	defer conn.Close()

	resp.Steps = append(resp.Steps, connectCheckStep{
		Name:       "tcp",
		Label:      "SSH 端口连通",
		Status:     "passed",
		Detail:     fmt.Sprintf("已连通 %s:%d", dialedIP, port),
		DurationMs: tcpMs,
	})

	// Step 3: SSH protocol banner handshake
	bannerStart := time.Now()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	banner, err := readSSHBanner(conn)
	bannerMs := time.Since(bannerStart).Milliseconds()
	if err != nil {
		resp.Overall = "failed"
		resp.FailedStep = "ssh_banner"
		resp.Suggestion = "TCP 端口已开放但未收到合法 SSH 协议头，请核对 SSH 端口设置或确认未被其他服务占用。"
		resp.Steps = append(resp.Steps, connectCheckStep{
			Name:       "ssh_banner",
			Label:      "SSH 协议握手",
			Status:     "failed",
			Detail:     err.Error(),
			DurationMs: bannerMs,
		})
		return resp
	}

	resp.Steps = append(resp.Steps, connectCheckStep{
		Name:       "ssh_banner",
		Label:      "SSH 协议握手",
		Status:     "passed",
		Detail:     "收到协议头：" + banner,
		DurationMs: bannerMs,
	})
	return resp
}

func readSSHBanner(r io.Reader) (string, error) {
	br := bufio.NewReader(io.LimitReader(r, 1024))
	for i := 0; i < 4; i++ {
		line, err := br.ReadString('\n')
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "SSH-") {
			if len(trimmed) > 80 {
				trimmed = trimmed[:80]
			}
			return trimmed, nil
		}
		if err != nil {
			if errors.Is(err, io.EOF) && trimmed == "" {
				return "", fmt.Errorf("连接关闭前未收到 SSH 协议头")
			}
			if trimmed != "" {
				return "", fmt.Errorf("收到非 SSH 响应：%s", truncateBanner(trimmed))
			}
			return "", fmt.Errorf("读取 SSH 协议头失败：%w", err)
		}
	}
	return "", fmt.Errorf("未在响应前 4 行中发现 SSH- 协议头")
}

func truncateBanner(s string) string {
	if len(s) > 40 {
		return s[:40] + "..."
	}
	return s
}
