package qualitygate

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func finishPipeline(opts PipelineOptions, res *PipelineResult, exitCode int, changedFiles []string, diffStat, coverageSummary string) (*PipelineResult, int, error) {
	res.FinishedAt = time.Now().UTC().Format(time.RFC3339)
	res.WorkingTreeDirty = HasWorkingTreeDirty(opts.RootDir, res.MergeBase, opts.ChangeSpecPath)

	// 计算 change_digest
	if res.MergeBase != "" {
		digest, err := CalculateChangeDigest(opts.RootDir, res.MergeBase, changedFiles, opts.ChangeSpecPath)
		if err != nil {
			res.EvidenceError = fmt.Errorf("calculate change digest failed: %w", err)
		} else {
			res.ChangeDigest = digest
		}
	}

	// 判定整体状态
	overallPassed := aggregatePipelinePassed(res.Steps, res.EvidenceError)
	if res.EvidenceError != nil {
		exitCode = 1
	}
	if overallPassed {
		res.Status = StatusPassed
	} else {
		res.Status = StatusFailed
	}

	// 写入产物文件
	if err := WriteResultFiles(opts.ResultDir, res, changedFiles, diffStat, coverageSummary); err != nil {
		return res, 2, fmt.Errorf("write quality gate evidence failed: %w", err)
	}

	// 格式化输出终端汇总
	printPipelineSummary(opts.Stdout, res, opts.ResultDir)

	return res, exitCode, nil
}

func collectChangedPackages(rootDir string, changedFiles []string) ([]string, error) {
	packages := make(map[string]struct{})
	for _, file := range changedFiles {
		if !strings.HasSuffix(file, ".go") {
			continue
		}
		dir := filepath.Dir(file)
		absDir := filepath.Join(rootDir, dir)
		info, err := os.Stat(absDir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("stat changed package directory %s failed: %w", dir, err)
		}
		if !info.IsDir() {
			continue
		}
		cmd := exec.Command("go", "list", "./"+filepath.ToSlash(dir))
		cmd.Dir = rootDir
		out, err := cmd.CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("go list ./%s failed: %w: %s", filepath.ToSlash(dir), err, strings.TrimSpace(string(out)))
		}
		pkg := strings.TrimSpace(string(out))
		if pkg == "" {
			return nil, fmt.Errorf("go list ./%s returned an empty package", filepath.ToSlash(dir))
		}
		packages[pkg] = struct{}{}
	}
	result := make([]string, 0, len(packages))
	for pkg := range packages {
		result = append(result, pkg)
	}
	sort.Strings(result)
	return result, nil
}

func commandExitCode(err error) int {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return 1
}

func aggregatePipelinePassed(steps []StepResult, evidenceErr error) bool {
	if evidenceErr != nil {
		return false
	}
	for _, step := range steps {
		if step.Status == StatusFailed || step.Status == StatusBlocked || step.Status == StatusNotRun {
			return false
		}
	}
	return true
}

func printPipelineSummary(w io.Writer, res *PipelineResult, resultDir string) {
	fmt.Fprintln(w, "\n=======================================================")
	fmt.Fprintf(w, "  HomeAgent Quality Gate Summary (Task: %s)\n", res.Task)
	fmt.Fprintln(w, "=======================================================")
	fmt.Fprintf(w, "Base Commit     : %s\n", res.BaseCommit)
	fmt.Fprintf(w, "Candidate Commit: %s\n", res.CandidateCommit)
	fmt.Fprintf(w, "Merge Base      : %s\n", res.MergeBase)
	fmt.Fprintf(w, "Working Dirty   : %v\n", res.WorkingTreeDirty)
	fmt.Fprintf(w, "Change Digest   : %s\n", res.ChangeDigest)
	fmt.Fprintln(w, "-------------------------------------------------------")
	fmt.Fprintf(w, "%-12s | %-15s | %-8s | %s\n", "STEP", "STATUS", "DURATION", "REASON")
	fmt.Fprintln(w, "-------------+-----------------+----------+--------------------")
	for _, s := range res.Steps {
		durStr := fmt.Sprintf("%dms", s.DurationMS)
		fmt.Fprintf(w, "%-12s | %-15s | %-8s | %s\n", s.ID, s.Status, durStr, s.Reason)
	}
	fmt.Fprintln(w, "-------------------------------------------------------")
	if res.Status == StatusPassed {
		fmt.Fprintf(w, "OVERALL RESULT  : \x1b[32mPASSED\x1b[0m\n")
	} else {
		fmt.Fprintf(w, "OVERALL RESULT  : \x1b[31mFAILED\x1b[0m\n")
	}
	fmt.Fprintf(w, "Artifacts Dir   : %s\n", resultDir)
	fmt.Fprintln(w, "=======================================================")
}
