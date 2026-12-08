package openwrtagent

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestOpenWrtInstallsOnlyMissingLibrariesAndRefreshesStaleFeeds(t *testing.T) {
	var calls []string
	err := installMissingRuntime(func(args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		if args[0] == "status" && args[1] != "libcurl4" {
			return []byte("Status: install user installed\n"), nil
		}
		if args[0] == "install" && len(calls) == 4 {
			return nil, errors.New("missing feed index")
		}
		return nil, nil
	})
	want := []string{"status libcurl4", "status libjson-c5", "status ca-bundle", "install libcurl4", "update", "install libcurl4"}
	if err != nil || !reflect.DeepEqual(calls, want) {
		t.Fatalf("commands = %v, error = %v", calls, err)
	}
}
