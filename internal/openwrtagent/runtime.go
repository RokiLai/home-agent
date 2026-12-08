package openwrtagent

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// EnsureRuntime installs missing libraries from the router's configured package feeds.
func EnsureRuntime(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	return installMissingRuntime(func(args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, "opkg", args...).Output()
	})
}

func installMissingRuntime(run func(...string) ([]byte, error)) error {
	missing := []string{"install"}
	for _, name := range []string{"libcurl4", "libjson-c5", "ca-bundle"} {
		status, err := run("status", name)
		if err != nil {
			return fmt.Errorf("read %s installation status: %w", name, err)
		}
		if !installed(status) {
			missing = append(missing, name)
		}
	}
	if len(missing) == 1 {
		return nil
	}
	if _, err := run(missing...); err == nil {
		return nil
	}
	if _, err := run("update"); err != nil {
		return fmt.Errorf("refresh the configured OpenWrt package feeds: %w", err)
	}
	if _, err := run(missing...); err != nil {
		return fmt.Errorf("install the missing OpenWrt runtime libraries: %w", err)
	}
	return nil
}

func installed(status []byte) bool {
	for _, line := range strings.Split(string(status), "\n") {
		if value, ok := strings.CutPrefix(line, "Status:"); ok {
			words := strings.Fields(value)
			return len(words) > 0 && words[len(words)-1] == "installed"
		}
	}
	return false
}
