package qualitygate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseWorkflowContract(t *testing.T) {
	path := filepath.Join("..", "..", ".github", "workflows", "release.yml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read release workflow: %v", err)
	}
	workflow := string(raw)

	required := []string{
		"push:",
		"branches: [main]",
		"permissions:\n  contents: read",
		"pull-requests: read",
		"github.event_name == 'push'",
		"github.ref == 'refs/heads/main'",
		"scripts/release/verify_dev_merge.py",
		"github.event.before || inputs.base_sha",
		"ref: ${{ github.sha }}",
		"actions/checkout@v7",
		"fetch-depth: 0",
		"actions/setup-go@v7",
		"cache-dependency-path: go.sum",
		"go test -count=1 -race ./...",
		"actions/upload-artifact@v7",
		"actions/download-artifact@v8",
		"permissions:\n      contents: write",
		"CGO_ENABLED=0",
		"homeagent/internal/version.ServerVersion=${SERVER_VERSION}",
		"homeagent/internal/version.AgentVersion=${AGENT_VERSION}",
		"sha256sum",
		"gh release create",
		"--generate-notes",
		"--draft",
		"gh release download",
		"gh release edit",
		"--draft=false",
		"dist/homeagent-server-*",
		"dist/homeagent-agent-*",
		"steps.version.outputs.server_changed == 'true'",
		"steps.version.outputs.agent_changed == 'true'",
		"cancel-in-progress: false",
		"timeout-minutes:",
	}
	for _, fragment := range required {
		if !strings.Contains(workflow, fragment) {
			t.Errorf("release workflow missing required contract fragment %q", fragment)
		}
	}

	targets := []string{
		"server linux amd64 homeagent-server-linux-amd64",
		"server linux arm64 homeagent-server-linux-arm64",
		"server linux arm homeagent-server-linux-arm",
		"server darwin amd64 homeagent-server-darwin-amd64",
		"server darwin arm64 homeagent-server-darwin-arm64",
		"server windows amd64 homeagent-server-windows-amd64.exe",
		"server windows arm64 homeagent-server-windows-arm64.exe",
		"agent linux amd64 homeagent-agent-linux-amd64",
		"agent linux arm64 homeagent-agent-linux-arm64",
		"agent linux arm homeagent-agent-linux-arm",
		"agent linux mips homeagent-agent-linux-mips",
		"agent linux mipsle homeagent-agent-linux-mipsle",
		"agent darwin amd64 homeagent-agent-darwin-amd64",
		"agent darwin arm64 homeagent-agent-darwin-arm64",
		"agent windows amd64 homeagent-agent-windows-amd64.exe",
		"agent windows arm64 homeagent-agent-windows-arm64.exe",
	}
	for _, target := range targets {
		if strings.Count(workflow, target) != 1 {
			t.Errorf("release target %q must appear exactly once", target)
		}
	}

	forbidden := []string{
		"quality-gate.sh",
		"gh release delete",
		"docker",
		"deploy",
	}
	for _, fragment := range forbidden {
		if strings.Contains(strings.ToLower(workflow), fragment) {
			t.Errorf("release workflow contains forbidden extra action %q", fragment)
		}
	}
	if strings.Contains(workflow, "pull_request:") {
		t.Error("release workflow must trigger on push to main instead of pull_request to keep writable cache mode")
	}
	if strings.Contains(workflow, "go test -race -p 1") || strings.Contains(workflow, "go test -count=1 -race -p 1") {
		t.Error("release workflow must not force package-level test serialization with -p 1")
	}
	if got := strings.Count(workflow, "go test -count=1 -race ./..."); got != 1 {
		t.Errorf("full race regression must run exactly once, got %d", got)
	}
}

func TestReleaseWorkflowVersionExtraction(t *testing.T) {
	path := filepath.Join("..", "..", ".github", "workflows", "release.yml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read release workflow: %v", err)
	}
	workflow := string(raw)

	requiredFragments := []string{
		"Read component versions",
		"defaultServerVersion",
		"defaultAgentVersion",
		"Server and Agent versions must be non-empty",
		"base_server_version",
		"base_agent_version",
		`echo "server_changed=${server_changed}" >> "$GITHUB_OUTPUT"`,
		`echo "agent_changed=${agent_changed}" >> "$GITHUB_OUTPUT"`,
	}
	for _, frag := range requiredFragments {
		if !strings.Contains(workflow, frag) {
			t.Errorf("release workflow missing required version extraction fragment %q", frag)
		}
	}

	versionGoPath := filepath.Join("..", "..", "internal", "version", "version.go")
	versionGoContent, err := os.ReadFile(versionGoPath)
	if err != nil {
		t.Fatalf("read version.go: %v", err)
	}

	for _, constName := range []string{"defaultServerVersion", "defaultAgentVersion"} {
		extracted := extractConstFromContent(string(versionGoContent), constName)
		if extracted == "" || !strings.HasPrefix(extracted, "v") {
			t.Fatalf("expected valid semantic version for %s starting with 'v', got %q", constName, extracted)
		}
	}

	corrupted := "package version\nvar other = 123\n"
	for _, constName := range []string{"defaultServerVersion", "defaultAgentVersion"} {
		if bad := extractConstFromContent(corrupted, constName); bad != "" {
			t.Fatalf("expected empty version for corrupted %s content, got %q", constName, bad)
		}
	}
}

func TestReleaseWorkflowUsesSharedRegressionAndIndependentComponentJobs(t *testing.T) {
	path := filepath.Join("..", "..", ".github", "workflows", "release.yml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read release workflow: %v", err)
	}
	workflow := string(raw)

	for _, job := range []struct {
		name     string
		required []string
	}{
		{"test:", []string{"needs: prepare", "go test -count=1 -race ./..."}},
		{"build-server:", []string{"needs: prepare", "needs.prepare.outputs.server_changed == 'true'", "actions/upload-artifact@v7"}},
		{"build-agent:", []string{"needs: prepare", "needs.prepare.outputs.agent_changed == 'true'", "actions/upload-artifact@v7"}},
		{"release-server:", []string{"needs: [prepare, test, build-server]", "needs.test.result == 'success'", "needs.build-server.result == 'success'", "actions/download-artifact@v8"}},
		{"release-agent:", []string{"needs: [prepare, test, build-agent]", "needs.test.result == 'success'", "needs.build-agent.result == 'success'", "actions/download-artifact@v8", "--draft=false --latest=false"}},
	} {
		rest := releaseWorkflowJobBlock(workflow, job.name)
		if rest == "" {
			t.Errorf("release workflow missing job %q", job.name)
			continue
		}
		for _, fragment := range job.required {
			if !strings.Contains(rest, fragment) {
				t.Errorf("job %q missing contract fragment %q", job.name, fragment)
			}
		}
	}
}

func TestReleaseWorkflowChecksTagConflictsBeforeExpensiveJobs(t *testing.T) {
	path := filepath.Join("..", "..", ".github", "workflows", "release.yml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read release workflow: %v", err)
	}
	workflow := string(raw)

	prepare := strings.Index(workflow, "\n  prepare:")
	testJob := strings.Index(workflow, "\n  test:")
	if prepare < 0 || testJob < 0 || prepare >= testJob {
		t.Fatal("prepare job with release preflight must precede the test job")
	}
	prepareBlock := workflow[prepare:testJob]
	for _, fragment := range []string{
		"github.ref == 'refs/heads/main'",
		"Check release tag conflicts",
		"server-${SERVER_VERSION}",
		"agent-${AGENT_VERSION}",
		"gh api -i",
		"/releases/tags/",
	} {
		if !strings.Contains(prepareBlock, fragment) {
			t.Errorf("prepare job missing early tag-conflict contract %q", fragment)
		}
	}
	for _, fragment := range []string{"target:", "type: choice", "- all", "- server", "- agent", "- c-agent"} {
		if !strings.Contains(workflow[:prepare], fragment) {
			t.Errorf("workflow_dispatch missing target option %q", fragment)
		}
	}
}

func releaseWorkflowJobBlock(workflow, jobName string) string {
	lines := strings.Split(workflow, "\n")
	start := -1
	for index, line := range lines {
		if line == "  "+jobName {
			start = index
			continue
		}
		if start >= 0 && strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "    ") && strings.HasSuffix(line, ":") {
			return strings.Join(lines[start:index], "\n")
		}
	}
	if start >= 0 {
		return strings.Join(lines[start:], "\n")
	}
	return ""
}

func extractConstFromContent(content, constName string) string {
	prefix := "const " + constName + " = \""
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, prefix) {
			parts := strings.Split(line, "\"")
			if len(parts) >= 2 {
				return parts[1]
			}
		}
	}
	return ""
}

func TestReleaseWorkflowSSHPortEnvironmentAndRecovery(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	workflow := string(raw)
	block := releaseWorkflowJobBlock(workflow, "test:")
	for _, fragment := range []string{"mysql:8.0", "13306:3306", "MYSQL_DATABASE: homeagent_test", "--health-cmd", "CHROME_BIN: /usr/bin/google-chrome", "actions/setup-node@v7", "node-version: '22'", "sudo ip link add homeagent-test0 type dummy", "sudo ip addr add 192.0.2.10/32 dev homeagent-test0", "sudo ip link set homeagent-test0 up", "Cleanup real SSH test interface", "if: always()", "sudo ip link delete homeagent-test0"} {
		if !strings.Contains(block, fragment) {
			t.Errorf("missing real test environment: %s", fragment)
		}
	}
	for _, fragment := range []string{"workflow_dispatch:", "base_sha:", "required: true", "ref: ${{ github.sha }}", "github.event.before || inputs.base_sha"} {
		if !strings.Contains(workflow, fragment) {
			t.Errorf("missing guarded release recovery: %s", fragment)
		}
	}
	for _, job := range []string{"release-server:", "release-agent:"} {
		if !strings.Contains(releaseWorkflowJobBlock(workflow, job), "needs.test.result == 'success'") {
			t.Errorf("%s can publish without regression", job)
		}
	}
}

func TestReleaseWorkflowUsesIndependentCAgentMatrix(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for job, fragments := range map[string][]string{
		"prepare-c-agent:": {
			"github.event_name == 'push'",
			"scripts/release/verify_dev_merge.py",
			"steps.gate.outputs.authorized == 'true'",
			`steps.plan.outputs.matrix || '{"include":[]}'`,
			`steps.plan.outputs.build_matrix || '{"include":[]}'`,
			`EVENT_NAME" != "workflow_dispatch"`,
			"fetch-depth: 0", "release.py plan", "release.py shards", "release.py filter",
			"gh api -i", "/releases/tags/", "steps.plan.outputs.matrix",
			"steps.plan.outputs.build_matrix", "github.ref == 'refs/heads/main'",
		},
		"test-c-agent:": {
			"name: test-c-agent", "needs: prepare-c-agent", `!= '{"include":[]}'`,
			"fromJSON(needs.prepare-c-agent.outputs.matrix)", "unittest discover", "--test-only",
		},
		"build-c-agent:": {
			"name: build-c-agent", "needs: prepare-c-agent",
			`needs.prepare-c-agent.outputs.build_matrix != '{"include":[]}'`,
			"fromJSON(needs.prepare-c-agent.outputs.build_matrix)", "actions/cache@v6",
			"--cache-key", "--skip-tests --arch", "release.py seal",
			"retention-days: 1", "if-no-files-found: error",
		},
		"release-c-agent:": {
			"name: release-c-agent", "needs: [prepare-c-agent, test-c-agent, build-c-agent]",
			"needs.test-c-agent.result == 'success'", "needs.build-c-agent.result == 'success'",
			"fromJSON(needs.prepare-c-agent.outputs.matrix)", "actions/download-artifact@v8",
			"merge-multiple: true", "matrix.tag", "release.py verify", "cmp",
			"--draft", "--draft=false --latest=false",
		},
	} {
		block := releaseWorkflowJobBlock(string(raw), job)
		for _, fragment := range fragments {
			if !strings.Contains(block, fragment) {
				t.Errorf("job %s missing contract fragment %q", job, fragment)
			}
		}
	}
}
