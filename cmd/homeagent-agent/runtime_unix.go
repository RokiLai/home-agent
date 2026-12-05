//go:build darwin || linux

package main

import (
	"encoding/binary"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"homeagent/internal/device"
)

func populatePlatformRuntimeFacts(facts *device.RuntimeFacts) {
	// 只采集受管运行目录所在的可写文件系统，避免把只读固件分区误判为磁盘已满。
	if diskPath, diskMount, ok := managedDiskTarget(); ok {
		var stat syscall.Statfs_t
		if err := syscall.Statfs(diskPath, &stat); err == nil {
			facts.DiskMount = diskMount
			facts.DiskTotalBytes = uint64(stat.Blocks) * uint64(stat.Bsize)
			facts.DiskAvailableBytes = uint64(stat.Bavail) * uint64(stat.Bsize)
		}
	}

	if runtime.GOOS == "linux" {
		populateLinuxFacts(facts)
	} else if runtime.GOOS == "darwin" {
		populateDarwinFacts(facts)
	}
}

func populateLinuxFacts(facts *device.RuntimeFacts) {
	// 1. Uptime
	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		if seconds, ok := parseLinuxUptime(b); ok {
			facts.UptimeSeconds = seconds
		}
	}

	// 2. Load
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		fields := strings.Fields(string(b))
		if len(fields) > 0 {
			if l1, err := strconv.ParseFloat(fields[0], 64); err == nil {
				facts.Load1 = &l1
			}
		}
	}

	// 3. Memory
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		lines := strings.Split(string(b), "\n")
		for _, line := range lines {
			parts := strings.Fields(line)
			if len(parts) >= 2 {
				if parts[0] == "MemTotal:" {
					if kb, err := strconv.ParseUint(parts[1], 10, 64); err == nil {
						facts.MemoryTotalBytes = kb * 1024
					}
				} else if parts[0] == "MemAvailable:" {
					if kb, err := strconv.ParseUint(parts[1], 10, 64); err == nil {
						facts.MemoryAvailableBytes = kb * 1024
					}
				}
			}
		}
	}
}

func populateDarwinFacts(facts *device.RuntimeFacts) {
	// 1. Memory: hw.memsize (64-bit) with sysctl CLI fallback, plus vm_stat available memory.
	if total, err := platformSysctlUint64("hw.memsize"); err == nil && total > 0 {
		facts.MemoryTotalBytes = total
	} else {
		for _, bin := range []string{"sysctl", "/usr/sbin/sysctl"} {
			if out, err := exec.Command(bin, "-n", "hw.memsize").Output(); err == nil {
				if num, err := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64); err == nil && num > 0 {
					facts.MemoryTotalBytes = num
					break
				}
			}
		}
	}
	if facts.MemoryTotalBytes > 0 {
		var fallbackPageSize uint64
		if ps, err := platformSysctlUint32("hw.pagesize"); err == nil && ps > 0 {
			fallbackPageSize = uint64(ps)
		}
		availSet := false
		if out, err := platformVMStat(); err == nil {
			if avail, ok := parseDarwinVMStat(out, fallbackPageSize); ok {
				if avail > facts.MemoryTotalBytes {
					avail = facts.MemoryTotalBytes
				}
				facts.MemoryAvailableBytes = avail
				availSet = true
			}
		}
		if !availSet {
			facts.MemoryAvailableBytes = facts.MemoryTotalBytes / 2
		}
	}

	populateDarwinUptime(facts, time.Now(), platformBootTime)

	// 2. Load: vm.loadavg binary struct with sysctl CLI text fallback.
	if raw, err := platformSysctlRaw("vm.loadavg"); err == nil {
		if l1, ok := parseDarwinLoadAvgRaw(raw); ok {
			facts.Load1 = &l1
		}
	}
	if facts.Load1 == nil {
		for _, bin := range []string{"sysctl", "/usr/sbin/sysctl"} {
			if out, err := exec.Command(bin, "-n", "vm.loadavg").Output(); err == nil {
				if l1, ok := parseDarwinLoadAvgText(out); ok {
					facts.Load1 = &l1
					break
				}
			}
		}
	}
}

func parseDarwinVMStat(raw []byte, fallbackPageSize uint64) (uint64, bool) {
	pageSize := fallbackPageSize
	var freePages, inactivePages, speculativePages uint64
	var matched bool

	lines := strings.Split(string(raw), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if _, rest, ok := strings.Cut(line, "page size of "); ok {
			if numStr, _, ok := strings.Cut(rest, " bytes"); ok {
				if n, err := strconv.ParseUint(strings.TrimSpace(numStr), 10, 64); err == nil && n > 0 {
					pageSize = n
				}
			}
			continue
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		valStr := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(val), "."))
		pages, err := strconv.ParseUint(valStr, 10, 64)
		if err != nil {
			continue
		}
		switch strings.TrimSpace(key) {
		case "Pages free":
			freePages = pages
			matched = true
		case "Pages inactive":
			inactivePages = pages
			matched = true
		case "Pages speculative":
			speculativePages = pages
			matched = true
		}
	}
	if !matched {
		return 0, false
	}
	if pageSize == 0 {
		if osPS := os.Getpagesize(); osPS > 0 {
			pageSize = uint64(osPS)
		}
	}
	if pageSize == 0 {
		return 0, false
	}
	return (freePages + inactivePages + speculativePages) * pageSize, true
}

func parseDarwinLoadAvgRaw(raw []byte) (float64, bool) {
	switch len(raw) {
	case 24:
		ld0 := binary.LittleEndian.Uint32(raw[0:4])
		fscale := binary.LittleEndian.Uint64(raw[16:24])
		if fscale == 0 {
			return 0, false
		}
		return float64(ld0) / float64(fscale), true
	case 16:
		ld0 := binary.LittleEndian.Uint32(raw[0:4])
		fscale := binary.LittleEndian.Uint32(raw[12:16])
		if fscale == 0 {
			return 0, false
		}
		return float64(ld0) / float64(fscale), true
	default:
		return 0, false
	}
}

func parseDarwinLoadAvgText(raw []byte) (float64, bool) {
	clean := strings.Trim(strings.TrimSpace(string(raw)), "{ }")
	fields := strings.Fields(clean)
	if len(fields) == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || v < 0 {
		return 0, false
	}
	return v, true
}

func parseLinuxUptime(raw []byte) (int64, bool) {
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return 0, false
	}
	seconds, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || seconds < 1 {
		return 0, false
	}
	return int64(seconds), true
}

func populateDarwinUptime(facts *device.RuntimeFacts, now time.Time, bootTime func() (time.Time, error)) {
	bootedAt, err := bootTime()
	if err != nil || !now.After(bootedAt) {
		return
	}
	if seconds := int64(now.Sub(bootedAt) / time.Second); seconds > 0 {
		facts.UptimeSeconds = seconds
	}
}
