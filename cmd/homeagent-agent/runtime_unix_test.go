//go:build darwin || linux

package main

import (
	"encoding/binary"
	"errors"
	"math"
	"runtime"
	"testing"
	"time"

	"homeagent/internal/device"
)

func TestGetSystemRuntimeFactsReportsDarwinUptime(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Darwin runtime observation")
	}
	facts := getSystemRuntimeFacts()
	if facts.UptimeSeconds <= 0 {
		t.Fatalf("UptimeSeconds = %d, want positive Darwin system uptime", facts.UptimeSeconds)
	}
	if facts.MemoryTotalBytes < 1<<30 {
		t.Fatalf("MemoryTotalBytes = %d, want >= 1GiB real host RAM", facts.MemoryTotalBytes)
	}
	if facts.MemoryAvailableBytes == 0 || facts.MemoryAvailableBytes > facts.MemoryTotalBytes {
		t.Fatalf("MemoryAvailableBytes = %d (total=%d), want in (0, total]", facts.MemoryAvailableBytes, facts.MemoryTotalBytes)
	}
	if facts.Load1 == nil || *facts.Load1 < 0 {
		t.Fatalf("Load1 = %v, want non-nil non-negative load average", facts.Load1)
	}
}

func TestParseLinuxUptime(t *testing.T) {
	tests := []struct {
		name string
		raw  []byte
		want int64
		ok   bool
	}{
		{name: "valid", raw: []byte("86400.75 123.00\n"), want: 86400, ok: true},
		{name: "subsecond is absent", raw: []byte("0.75 0.10\n")},
		{name: "zero is absent", raw: []byte("0 0\n")},
		{name: "negative is absent", raw: []byte("-1.0 0\n")},
		{name: "invalid is absent", raw: []byte("not-a-number\n")},
		{name: "empty is absent", raw: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseLinuxUptime(tt.raw)
			if got != tt.want || ok != tt.ok {
				t.Fatalf("parseLinuxUptime(%q) = (%d, %v), want (%d, %v)", tt.raw, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestPopulateDarwinUptime(t *testing.T) {
	now := time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		bootTime time.Time
		err      error
		want     int64
	}{
		{name: "valid", bootTime: now.Add(-49*time.Hour - 1500*time.Millisecond), want: 176401},
		{name: "equal is absent", bootTime: now},
		{name: "future is absent", bootTime: now.Add(time.Second)},
		{name: "read failure is isolated", err: errors.New("sysctl failed")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			facts := &device.RuntimeFacts{LogicalCPUCount: 8}
			populateDarwinUptime(facts, now, func() (time.Time, error) {
				return tt.bootTime, tt.err
			})
			if facts.UptimeSeconds != tt.want {
				t.Fatalf("uptime = %d, want %d", facts.UptimeSeconds, tt.want)
			}
			if facts.LogicalCPUCount != 8 {
				t.Fatalf("uptime failure changed unrelated facts: %+v", facts)
			}
		})
	}
}

func TestParseDarwinVMStat(t *testing.T) {
	sample := []byte(`Mach Virtual Memory Statistics: (page size of 16384 bytes)
Pages free:                                     9001.
Pages active:                                 316562.
Pages inactive:                               315443.
Pages speculative:                               422.
Pages wired down:                             144452.
`)
	got, ok := parseDarwinVMStat(sample, 4096)
	want := uint64(9001+315443+422) * 16384
	if !ok || got != want {
		t.Fatalf("parseDarwinVMStat(sample) = (%d, %v), want (%d, true)", got, ok, want)
	}

	noHeader := []byte("Pages free: 100.\nPages inactive: 50.\n")
	gotNoHdr, ok := parseDarwinVMStat(noHeader, 4096)
	if !ok || gotNoHdr != 150*4096 {
		t.Fatalf("parseDarwinVMStat(noHeader) = (%d, %v), want (%d, true)", gotNoHdr, ok, 150*4096)
	}

	if _, ok := parseDarwinVMStat([]byte("garbage output\n"), 4096); ok {
		t.Fatal("expected parse failure for invalid vm_stat output")
	}
}

func TestParseDarwinLoadAvg(t *testing.T) {
	buf24 := make([]byte, 24)
	binary.LittleEndian.PutUint32(buf24[0:4], 3133) // ~1.53 * 2048
	binary.LittleEndian.PutUint64(buf24[16:24], 2048)
	got24, ok := parseDarwinLoadAvgRaw(buf24)
	if !ok || math.Abs(got24-3133.0/2048.0) > 1e-6 {
		t.Fatalf("parseDarwinLoadAvgRaw(24) = (%v, %v), want (%v, true)", got24, ok, 3133.0/2048.0)
	}

	buf16 := make([]byte, 16)
	binary.LittleEndian.PutUint32(buf16[0:4], 4096)
	binary.LittleEndian.PutUint32(buf16[12:16], 2048)
	got16, ok := parseDarwinLoadAvgRaw(buf16)
	if !ok || got16 != 2.0 {
		t.Fatalf("parseDarwinLoadAvgRaw(16) = (%v, %v), want (2.0, true)", got16, ok)
	}

	binary.LittleEndian.PutUint64(buf24[16:24], 0)
	if _, ok := parseDarwinLoadAvgRaw(buf24); ok {
		t.Fatal("expected failure when fscale == 0")
	}
	if _, ok := parseDarwinLoadAvgRaw([]byte("short")); ok {
		t.Fatal("expected failure on unexpected raw length")
	}

	gotText, ok := parseDarwinLoadAvgText([]byte("{ 1.53 1.79 1.87 }\n"))
	if !ok || math.Abs(gotText-1.53) > 1e-6 {
		t.Fatalf("parseDarwinLoadAvgText = (%v, %v), want (1.53, true)", gotText, ok)
	}
	if _, ok := parseDarwinLoadAvgText([]byte("-1.0 0.0 0.0")); ok {
		t.Fatal("expected failure on negative load")
	}
}
