package openwrtagent

import (
	"bufio"
	"io"
	"os"
	"runtime"
	"strings"

	"homeagent/internal/device"
)

const ReleaseFile = "/etc/openwrt_release"

// Matches verifies the ABI exposed by the OpenWrt package feed and executable.
func Matches(packageArch, osName, arch string) bool {
	return osName == "linux" && (packageArch == "mips_24kc" && arch == "mips" ||
		packageArch == "mipsel_24kc" && arch == "mipsle" ||
		packageArch == "aarch64_cortex-a53" && arch == "arm64")
}

// BridgeVersion is the first Go Agent that reports the architecture's package ABI.
func BridgeVersion(osName, arch string) string {
	if osName != "linux" {
		return ""
	}
	switch arch {
	case "mips", "mipsle":
		return "v0.6.34"
	case "arm64":
		return "v0.6.35"
	default:
		return ""
	}
}

func LocalGoTarget() *device.OpenWrtAgent {
	f, err := os.Open(ReleaseFile)
	if err != nil {
		return nil
	}
	defer f.Close()
	arch := packageArchitecture(f)
	if !Matches(arch, runtime.GOOS, runtime.GOARCH) {
		return nil
	}
	return &device.OpenWrtAgent{PackageArch: arch, Kind: "go"}
}

func packageArchitecture(r io.Reader) string {
	lines := bufio.NewScanner(io.LimitReader(r, 8192))
	for lines.Scan() {
		if value, ok := strings.CutPrefix(lines.Text(), "DISTRIB_ARCH="); ok {
			value = strings.TrimSpace(value)
			if len(value) >= 2 && (value[0] == '\'' || value[0] == '"') && value[len(value)-1] == value[0] {
				return value[1 : len(value)-1]
			}
			return value
		}
	}
	return ""
}
