package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homeagent/internal/api"
	"homeagent/internal/auth"
	"homeagent/internal/broker"
	"homeagent/internal/command"
	commandfile "homeagent/internal/command/file"
	"homeagent/internal/device"
	"homeagent/internal/health"
	"homeagent/internal/prefixstate"
	"homeagent/internal/registry"
	"homeagent/internal/version"
)

func TestP1_RealBinaryUpgrade_v054_ToCandidate(t *testing.T) {
	testP1RealBinaryUpgradeToCandidate(t, "70e41fb", "v0.5.4")
}

// TestP1_RealBinaryUpgrade_v062_ToCandidate freezes the current task's
// maintainer-confirmed formal baseline at commit 38c5e0c / v0.6.2.
func TestP1_RealBinaryUpgrade_v062_ToCandidate(t *testing.T) {
	testP1RealBinaryUpgradeToCandidate(t, "38c5e0c", "v0.6.2")
}

// TestP1_RealBinaryUpgrade_v063_ToCandidate freezes the current task's
// maintainer-confirmed formal baseline at commit cf3932b / v0.6.3.
func TestP1_RealBinaryUpgrade_v063_ToCandidate(t *testing.T) {
	testP1RealBinaryUpgradeToCandidate(t, "cf3932b", "v0.6.3")
}

// TestP1_RealBinaryUpgrade_v0617_ToCandidate freezes the device-domain DDNS
// phase-one formal Agent baseline at commit 7c1fa6f / v0.6.17.
func TestP1_RealBinaryUpgrade_v0617_ToCandidate(t *testing.T) {
	testP1RealBinaryUpgradeToCandidate(t, "7c1fa6f", "v0.6.17")
}

// testP1RealBinaryUpgradeToCandidate runs a real baseline process, dispatches
// the public upgrade command over HTTP, verifies atomic replacement, and then
// starts the candidate process to observe its autonomous Facts report.
func testP1RealBinaryUpgradeToCandidate(t *testing.T, baselineCommit, baselineVersion string) {
	if testing.Short() {
		t.Skip("skipping real binary upgrade test in short mode")
	}
	candidateVersion := version.GetAgent()

	tempDir := t.TempDir()
	srcDir := filepath.Join(tempDir, baselineVersion+"-src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}

	// 1. 从冻结的 Git 提交提取源码并编译真实基线二进制制品。
	checkCmd := exec.Command("git", "-C", "../..", "cat-file", "-e", baselineCommit+"^{commit}")
	checkCmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	if err := checkCmd.Run(); err != nil {
		t.Skipf("skipping real binary upgrade test: baseline commit %s not present in repository", baselineCommit)
	}

	archiveCmd := exec.Command("git", "-C", "../..", "archive", baselineCommit)
	archiveCmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	tarCmd := exec.Command("tar", "-x", "-C", srcDir)
	r, w := io.Pipe()
	archiveCmd.Stdout = w
	tarCmd.Stdin = r
	if err := archiveCmd.Start(); err != nil {
		t.Fatalf("git archive failed: %v", err)
	}
	if err := tarCmd.Start(); err != nil {
		t.Fatalf("tar start failed: %v", err)
	}
	_ = archiveCmd.Wait()
	_ = w.Close()
	if err := tarCmd.Wait(); err != nil {
		t.Fatalf("tar extract failed: %v", err)
	}

	binDir := filepath.Join(tempDir, "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	targetExe := filepath.Join(binDir, "homeagent-agent")
	buildBaseline := exec.Command("go", "build", "-o", targetExe, "./cmd/homeagent-agent")
	buildBaseline.Dir = srcDir
	if out, err := buildBaseline.CombinedOutput(); err != nil {
		t.Fatalf("build %s binary failed: %v, output: %s", baselineVersion, err, string(out))
	}

	// 验证初始二进制执行 info 输出确实为冻结的基线版本。
	baselineInfo, err := exec.Command(targetExe, "info").CombinedOutput()
	if err != nil {
		t.Fatalf("%s info command failed: %v, output: %s", baselineVersion, err, string(baselineInfo))
	}
	if !strings.Contains(string(baselineInfo), `"agent_version":"`+baselineVersion+`"`) {
		t.Fatalf("expected %s in info output, got: %s", baselineVersion, string(baselineInfo))
	}
	var devInfo map[string]any
	if err := json.Unmarshal(baselineInfo, &devInfo); err != nil {
		t.Fatalf("unmarshal %s info failed: %v", baselineVersion, err)
	}
	devID := devInfo["id"].(string)
	pubKey := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKxGyiG2Z6ev9ku+gjk4d2qt70STlaT1pT1lAFuw7MXQ"
	if pk, ok := devInfo["public_key"].(string); ok && pk != "" {
		pubKey = pk
	}

	// 2. 编译当前分支的候选版本 Agent 二进制并启动本地 HTTP 文件服务
	candDir := filepath.Join(tempDir, "candidate")
	if err := os.MkdirAll(candDir, 0755); err != nil {
		t.Fatal(err)
	}
	candidateBin := filepath.Join(candDir, "homeagent-agent")
	buildCandidate := exec.Command("go", "build", "-o", candidateBin, "homeagent/cmd/homeagent-agent")
	if out, err := buildCandidate.CombinedOutput(); err != nil {
		t.Fatalf("build %s candidate binary failed: %v, output: %s", candidateVersion, err, string(out))
	}

	candidateBytes, err := os.ReadFile(candidateBin)
	if err != nil {
		t.Fatal(err)
	}
	hasher := sha256.New()
	hasher.Write(candidateBytes)
	candidateSHA := hex.EncodeToString(hasher.Sum(nil))

	downloadServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(candidateBytes)
	}))
	defer downloadServer.Close()

	// 3. 启动 Server 控制平面（集成 Registry, Broker, Command Engine, Health Service）
	reg, _ := registry.Open(filepath.Join(tempDir, "devices.json"))
	devToken := "dev-token-secret-12345"
	if _, err := reg.Save(device.Device{
		ID:               devID,
		Hostname:         devInfo["hostname"].(string),
		AgentVersion:     baselineVersion,
		OS:               devInfo["os"].(string),
		Arch:             devInfo["arch"].(string),
		SSHUser:          "root",
		SSHPort:          22,
		PublicKey:        pubKey,
		DeviceTokenHash:  auth.HashToken(devToken),
		ControlProtocols: []int{1},
		LastSeenAt:       time.Now().UTC(),
	}); err != nil {
		t.Fatalf("reg.Save device failed: %v", err)
	}

	cmdRepo, _ := commandfile.Open(filepath.Join(tempDir, "commands.json"))
	cmdSvc := command.NewService(cmdRepo, nil)
	b := broker.New()
	healthRepo, _ := health.NewFileRepository(filepath.Join(tempDir, "health"))
	adapters := &serverHealthAdapters{reg: reg}
	healthSvc := health.NewService(health.ServiceConfig{
		Config:    health.DefaultEvaluatorConfig(),
		Repo:      healthRepo,
		FactsPort: adapters,
	})
	apiServer := &api.Server{
		Registry:               reg,
		Broker:                 b,
		Token:                  "admin-token",
		Commands:               cmdSvc,
		Health:                 healthSvc,
		HardwareFingerprintKey: bytes.Repeat([]byte{7}, 32),
	}
	server := httptest.NewServer(apiServer.Handler())
	defer server.Close()

	cfgPath := filepath.Join(tempDir, "device.json")
	authKeysPath := filepath.Join(tempDir, "authorized_keys")
	_ = os.WriteFile(authKeysPath, []byte(""), 0600)
	devCfgData := map[string]any{
		"server_url":   server.URL,
		"device_id":    devID,
		"device_token": devToken,
	}
	cfgBytes, _ := json.MarshalIndent(devCfgData, "", "  ")
	_ = os.WriteFile(cfgPath, cfgBytes, 0600)

	// 4. 以独立操作系统子进程形式启动真实基线 Agent daemon 守护进程。
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	agentCmd1 := exec.CommandContext(ctx1, targetExe, "daemon",
		"--server="+server.URL,
		"--token="+devToken,
		"--device-id="+devID,
		"--config="+cfgPath,
		"--authorized-keys="+authKeysPath,
		"--ipv6-report=false",
	)
	var baselineOutput bytes.Buffer
	agentCmd1.Stdout = &baselineOutput
	agentCmd1.Stderr = &baselineOutput
	if err := agentCmd1.Start(); err != nil {
		t.Fatalf("start %s agent daemon failed: %v", baselineVersion, err)
	}

	// 等待基线 Agent 建立 SSE 长连接。
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b.IsConnected(devID) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !b.IsConnected(devID) {
		t.Fatalf("timed out waiting for %s agent to establish SSE connection to server", baselineVersion)
	}

	// 5. 服务端通过真实管理 API 发起升级指令 (POST /api/v1/devices/{id}/upgrade)
	upgradeReq := map[string]any{
		"target_version": candidateVersion,
		"url":            downloadServer.URL + "/homeagent-agent",
		"sha256":         candidateSHA,
		"force":          true,
	}
	reqBody, _ := json.Marshal(upgradeReq)
	req, _ := http.NewRequest("POST", server.URL+"/api/v1/devices/"+devID+"/upgrade", bytes.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer admin-token")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("dispatch upgrade request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200 OK from upgrade API, got %d: %s", resp.StatusCode, string(body))
	}

	// 6. 等待基线 Agent 进程自行完成下载、冒烟、就地替换并退出。
	doneChan := make(chan error, 1)
	go func() {
		doneChan <- agentCmd1.Wait()
	}()
	select {
	case err := <-doneChan:
		if err != nil {
			t.Logf("agent %s process exited: %v", baselineVersion, err)
		}
	case <-time.After(10 * time.Second):
		cancel1()
		<-doneChan
		t.Fatalf("timed out waiting for %s agent to finish self-upgrade and exit; output=%s", baselineVersion, baselineOutput.String())
	}

	// 7. 验证磁盘上的 targetExe 文件已完成原子就地替换，执行 info 验证版本跃迁为当前候选版本
	upgradedInfo, err := exec.Command(targetExe, "info").CombinedOutput()
	if err != nil {
		t.Fatalf("upgraded binary info execution failed: %v, output: %s", err, string(upgradedInfo))
	}
	if !strings.Contains(string(upgradedInfo), `"agent_version":"`+candidateVersion+`"`) {
		t.Fatalf("expected upgraded binary on disk to report %s, got: %s", candidateVersion, string(upgradedInfo))
	}

	// 8. 启动就地替换后的候选 Agent 守护进程，验证其自主采集并上报 RuntimeFacts
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	agentCmd2 := exec.CommandContext(ctx2, targetExe, "daemon",
		"--server="+server.URL,
		"--token="+devToken,
		"--device-id="+devID,
		"--config="+cfgPath,
		"--authorized-keys="+authKeysPath,
		"--ipv6-report=false",
	)
	if err := agentCmd2.Start(); err != nil {
		t.Fatalf("start upgraded %s agent daemon failed: %v", candidateVersion, err)
	}

	// 等待并断言服务端自动接收到候选 Agent 上报的 RuntimeFacts
	var updatedDev device.Device
	factDeadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(factDeadline) {
		d, err := reg.Get(devID)
		if err == nil && d.AgentVersion == candidateVersion && d.RuntimeFacts != nil {
			updatedDev = d
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	cancel2()
	_ = agentCmd2.Wait()

	if updatedDev.RuntimeFacts == nil {
		t.Fatalf("timed out waiting for upgraded %s agent to automatically report RuntimeFacts to server", candidateVersion)
	}
	if updatedDev.RuntimeFacts.MemoryTotalBytes == 0 {
		t.Fatalf("expected non-zero MemoryTotalBytes reported by real %s agent, got %+v", candidateVersion, updatedDev.RuntimeFacts)
	}

	// 9. 服务端对升级并上报真实 RuntimeFacts 的设备执行健康评估
	snap, err := healthSvc.EvaluateDevice(context.Background(), devID)
	if err != nil {
		t.Fatalf("EvaluateDevice failed on upgraded device: %v", err)
	}
	if snap.Status != health.StatusHealthy {
		t.Fatalf("expected evaluated status Healthy for upgraded agent, got %s (reasons: %+v)", snap.Status, snap.Reasons)
	}
}

// 5. 跨版本双向兼容矩阵测试：v0.6.3 Agent -> v0.6.4 Server (结构化 409 安全返回)
func TestP1_CrossVersion_v063AgentToCandidateServer(t *testing.T) {
	tempDir := t.TempDir()
	reg, err := registry.Open(filepath.Join(tempDir, "devices.json"))
	if err != nil {
		t.Fatal(err)
	}

	routerID := "router-v063"
	routerToken := "tok-v063"
	if _, err := reg.Save(device.Device{
		ID:              routerID,
		Hostname:        "router-v063",
		OS:              "linux",
		Arch:            "mipsle",
		AgentVersion:    "v0.6.3",
		SSHUser:         "root",
		SSHPort:         22,
		PublicKey:       "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIRouterKeyv063",
		DeviceTokenHash: auth.HashToken(routerToken),
		LastSeenAt:      time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	prefixSvc := prefixstate.NewService(nil)
	apiServer := &api.Server{
		Registry:           reg,
		Token:              "admin-token",
		PrefixStateService: prefixSvc,
	}
	server := httptest.NewServer(apiServer.Handler())
	defer server.Close()

	// v0.6.3 Agent 先上报 revision 5
	p1Payload := `{"network_id":"home","revision":5,"observed_at":"2026-08-27T00:00:00Z","prefixes":[{"prefix":"2001:db8:1::/64"}]}`
	req1, _ := http.NewRequest(http.MethodPut, server.URL+"/api/v1/devices/"+routerID+"/network-prefixes", strings.NewReader(p1Payload))
	req1.Header.Set("Authorization", "Bearer "+routerToken)
	req1.Header.Set("Content-Type", "application/json")
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil || resp1.StatusCode != http.StatusOK {
		t.Fatalf("v0.6.3 first report failed: %v, %v", resp1, err)
	}
	_ = resp1.Body.Close()

	// v0.6.3 Agent 重启后发送 revision 1 -> 得到 409 JSON，旧 Agent 将其作为普通失败重试，不发生崩溃
	p2Payload := `{"network_id":"home","revision":1,"observed_at":"2026-08-27T00:01:00Z","prefixes":[{"prefix":"2001:db8:1::/64"}]}`
	req2, _ := http.NewRequest(http.MethodPut, server.URL+"/api/v1/devices/"+routerID+"/network-prefixes", strings.NewReader(p2Payload))
	req2.Header.Set("Authorization", "Bearer "+routerToken)
	req2.Header.Set("Content-Type", "application/json")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 from candidate server, got %d", resp2.StatusCode)
	}
	ct := resp2.Header.Get("Content-Type")
	if !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("expected application/json content-type, got %s", ct)
	}
}
