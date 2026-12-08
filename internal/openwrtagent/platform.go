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
		packageArch == "mipsel_24kc" && arch == "mipsle")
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
