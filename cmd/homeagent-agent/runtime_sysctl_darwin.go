//go:build darwin

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

func managedDiskTarget() (string, string, bool) {
	executable, err := os.Executable()
	if err != nil {
		return "", "", false
	}
	if resolved, err := filepath.EvalSymlinks(executable); err == nil {
		executable = resolved
	}
	return filepath.Dir(executable), "/", true
}

func platformSysctlUint32(name string) (uint32, error) {
	return unix.SysctlUint32(name)
}

func platformSysctlUint64(name string) (uint64, error) {
	return unix.SysctlUint64(name)
}

func platformSysctlRaw(name string) ([]byte, error) {
	return unix.SysctlRaw(name)
}

func platformVMStat() ([]byte, error) {
	out, err := exec.Command("vm_stat").Output()
	if err == nil {
		return out, nil
	}
	return exec.Command("/usr/bin/vm_stat").Output()
}

func platformBootTime() (time.Time, error) {
	tv, err := unix.SysctlTimeval("kern.boottime")
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(tv.Sec, int64(tv.Usec)*1_000), nil
}
