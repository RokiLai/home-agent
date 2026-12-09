//go:build windows

package sshsync

import (
	"fmt"
	"os"
	"time"
)

func lockFile(lockPath string) (func(), error) {
	deadline := time.Now().Add(10 * time.Second)
	for {
		if info, err := os.Lstat(lockPath); err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return nil, fmt.Errorf("refuse to follow lock symlink: %s", lockPath)
			}
		} else if !os.IsNotExist(err) {
			return nil, err
		}
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			_ = f.Close()
			return func() {
				_ = os.Remove(lockPath)
			}, nil
		}
		if !os.IsExist(err) {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timeout waiting for file lock %s", lockPath)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func syncDir(_ string) {}
