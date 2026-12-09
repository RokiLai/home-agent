package sshsync

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

var fileMutexes sync.Map

func acquireProcessLock(path string) func() {
	clean := filepath.Clean(path)
	muVal, _ := fileMutexes.LoadOrStore(clean, &sync.Mutex{})
	mu := muVal.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func validateTargetPath(path string) error {
	if strings.TrimSpace(path) == "" || strings.ContainsRune(path, '\x00') {
		return fmt.Errorf("invalid authorized_keys path")
	}
	return nil
}

// ApplyManagedFile 将 KeySet 安全写入 authorized_keys，并返回是否发生内容变化。
// 该适配器不跟随符号链接，使用进程内与文件级并发锁，临时文件与目标位于同一目录，备份与目标替换均通过 os.Rename 原子完成。
func ApplyManagedFile(path string, keys []Key) (bool, error) {
	if err := validateTargetPath(path); err != nil {
		return false, err
	}
	if _, err := validateKeySet(keys); err != nil {
		return false, err
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return false, fmt.Errorf("refuse to follow symlink: %s", path)
		}
	} else if !os.IsNotExist(err) {
		return false, err
	}

	unlockProcess := acquireProcessLock(path)
	defer unlockProcess()

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return false, err
	}
	unlockFile, err := lockFile(path + ".homeagent.lock")
	if err != nil {
		return false, err
	}
	defer unlockFile()

	info, err := os.Lstat(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return false, err
		}
		info = nil
	}
	if info != nil && info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("refuse to follow symlink: %s", path)
	}

	var original []byte
	if info != nil {
		original, err = os.ReadFile(path)
		if err != nil {
			return false, err
		}
	}
	plan, updated, err := PlanManagedBlock(original, keys)
	if err != nil {
		return false, err
	}
	if !plan.Changed {
		return false, nil
	}

	mode := os.FileMode(0600)
	if info != nil {
		mode = info.Mode().Perm()
	}
	adminKeysOnly := strings.EqualFold(filepath.Base(path), "administrators_authorized_keys")

	if info != nil {
		if err := writeAtomicBackup(path+".homeagent.bak", original, mode, adminKeysOnly); err != nil {
			return false, err
		}
	}
	if err := writeAtomicFile(path, updated, mode, adminKeysOnly); err != nil {
		return false, err
	}
	syncDir(dir)
	return true, nil
}

func writeAtomicBackup(backupPath string, content []byte, mode os.FileMode, adminKeysOnly bool) error {
	if bakInfo, bakErr := os.Lstat(backupPath); bakErr == nil {
		if bakInfo.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refuse to follow backup symlink: %s", backupPath)
		}
	} else if !os.IsNotExist(bakErr) {
		return bakErr
	}
	return writeAtomicFile(backupPath, content, mode, adminKeysOnly)
}

func writeAtomicFile(targetPath string, content []byte, mode os.FileMode, adminKeysOnly bool) error {
	tmp, err := os.CreateTemp(filepath.Dir(targetPath), ".authorized-keys-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err = tmp.Chmod(mode); err == nil {
		_, err = tmp.Write(content)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := applyWindowsPrivateACL(tmpName, adminKeysOnly); err != nil {
		return err
	}
	return os.Rename(tmpName, targetPath)
}

func applyWindowsPrivateACL(path string, adminKeysOnly bool) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	user := os.Getenv("USERNAME")
	var cmd *exec.Cmd
	if adminKeysOnly || user == "" || strings.HasSuffix(user, "$") || strings.EqualFold(user, "SYSTEM") || strings.EqualFold(user, "Administrator") {
		cmd = exec.Command("icacls.exe", path, "/inheritance:r", "/grant:r", "SYSTEM:F", "Administrators:F")
	} else {
		cmd = exec.Command("icacls.exe", path, "/inheritance:r", "/grant:r", user+":F", "SYSTEM:F", "Administrators:F")
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("set Windows ACL: %w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}
