package qualitygate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeLineTestFile(t *testing.T, root, rel string, lines int) {
	t.Helper()
	abs := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for i := 0; i < lines; i++ {
		b.WriteString("// line\n")
	}
	if err := os.WriteFile(abs, []byte(b.String()), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestCheckFileLinesPassesAtLimitAndIgnoresNonCodeOrVendor(t *testing.T) {
	repoDir := initTestGitRepo(t)
	writeLineTestFile(t, repoDir, "pkg/ok.go", 500)
	writeLineTestFile(t, repoDir, "web/ok.js", 500)
	writeLineTestFile(t, repoDir, "web/ok.css", 500)
	writeLineTestFile(t, repoDir, "web/ok.html", 500)
	writeLineTestFile(t, repoDir, "docs/long.md", 800)
	writeLineTestFile(t, repoDir, "config/big.json", 800)
	writeLineTestFile(t, repoDir, "vendor/dep/big.go", 800)

	runGitInDir(t, repoDir, "add", ".")
	runGitInDir(t, repoDir, "commit", "-m", "add files within limit")

	res, err := CheckFileLines(repoDir, MaxCodeFileLines)
	if err != nil {
		t.Fatalf("CheckFileLines unexpected error: %v", err)
	}
	if !res.Passed || len(res.Violations) != 0 {
		t.Fatalf("expected pass, got passed=%v violations=%v", res.Passed, res.Violations)
	}
	if res.Checked != 4 {
		t.Fatalf("checked = %d, want 4", res.Checked)
	}
}

func TestCheckFileLinesCatchesTrackedAndUntrackedOversizedCodeFiles(t *testing.T) {
	repoDir := initTestGitRepo(t)
	writeLineTestFile(t, repoDir, "pkg/tracked_over.go", 501)
	writeLineTestFile(t, repoDir, "web/style.css", 502)
	runGitInDir(t, repoDir, "add", ".")
	runGitInDir(t, repoDir, "commit", "-m", "add oversized tracked files")

	writeLineTestFile(t, repoDir, "web/untracked.html", 503)

	res, err := CheckFileLines(repoDir, MaxCodeFileLines)
	if err != nil {
		t.Fatalf("CheckFileLines unexpected error: %v", err)
	}
	if res.Passed {
		t.Fatal("expected CheckFileLines to fail")
	}
	joined := strings.Join(res.Violations, "\n")
	for _, want := range []string{
		"pkg/tracked_over.go has 501 lines (limit 500)",
		"web/style.css has 502 lines (limit 500)",
		"web/untracked.html has 503 lines (limit 500)",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing violation %q in:\n%s", want, joined)
		}
	}
}

func TestCheckFileLinesCountsPartialLastLine(t *testing.T) {
	repoDir := initTestGitRepo(t)
	abs := filepath.Join(repoDir, "pkg", "no_trailing_nl.go")
	if err := os.MkdirAll(filepath.Dir(abs), 0755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for i := 0; i < 500; i++ {
		b.WriteString("// line\n")
	}
	b.WriteString("// final partial line")
	if err := os.WriteFile(abs, []byte(b.String()), 0644); err != nil {
		t.Fatal(err)
	}
	res, err := CheckFileLines(repoDir, MaxCodeFileLines)
	if err != nil {
		t.Fatalf("CheckFileLines unexpected error: %v", err)
	}
	if res.Passed || len(res.Violations) != 1 || !strings.Contains(res.Violations[0], "501 lines") {
		t.Fatalf("expected 501 line violation, got passed=%v violations=%v", res.Passed, res.Violations)
	}
}

func TestCheckFileLinesInPipelineFailsStaticStep(t *testing.T) {
	repoDir := initTestGitRepo(t)
	_ = os.WriteFile(filepath.Join(repoDir, "go.mod"), []byte("module testpkg\n\ngo 1.26\n"), 0644)
	_ = os.MkdirAll(filepath.Join(repoDir, "changes"), 0755)
	specPath := filepath.Join(repoDir, "changes", "overlimit.yaml")
	_ = os.WriteFile(specPath, []byte("task: overlimit\ndescription: test\nallowed_paths:\n  - changes/overlimit.yaml\n  - pkg/**\n"), 0644)
	_ = os.MkdirAll(filepath.Join(repoDir, "internal", "version"), 0755)
	_ = os.WriteFile(filepath.Join(repoDir, "internal", "version", "version.go"), []byte("package version\nvar Version = \"v1.0.0\"\nfunc Get() string {\n\treturn \"v1.0.0\"\n}\n"), 0644)
	_ = os.MkdirAll(filepath.Join(repoDir, "cmd", "homeagent-agent"), 0755)
	_ = os.WriteFile(filepath.Join(repoDir, "cmd", "homeagent-agent", "main.go"), []byte("package main\nfunc main() {}\n"), 0644)
	runGitInDir(t, repoDir, "add", ".")
	runGitInDir(t, repoDir, "commit", "-m", "base")
	base := runGitInDir(t, repoDir, "rev-parse", "HEAD")

	writeLineTestFile(t, repoDir, "pkg/over.go", 505)

	res, exitCode, err := RunPipeline(PipelineOptions{
		RootDir:                repoDir,
		ChangeSpecPath:         specPath,
		BaseRef:                base,
		DiffCoverageThreshold:  60,
		ResultDir:              t.TempDir(),
		SkipRegressionForTests: true,
	})
	if err != nil {
		t.Fatalf("RunPipeline error: %v", err)
	}
	if exitCode != 1 || res.Status != StatusFailed {
		t.Fatalf("expected pipeline failure, exit=%d status=%s", exitCode, res.Status)
	}
	if res.Steps[2].ID != "static" || res.Steps[2].Status != StatusFailed {
		t.Fatalf("expected static step failed, got %+v", res.Steps[2])
	}
}
