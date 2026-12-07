package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadConfigRequiresPrivateListenerAndSeparateCredentials(t *testing.T) {
	valid := `{"listen":"192.168.31.1:9443","tls_cert":"router.crt","tls_key":"router.key","router_token":"router-only","cloudflare_token":"cloudflare-only","cloudflare_zone_id":"zone","records":["mac.rokilai.online"]}`
	tests := []struct {
		name string
		body string
		want bool
	}{
		{"private", valid, true},
		{"wildcard", strings.Replace(valid, "192.168.31.1", "0.0.0.0", 1), false},
		{"public", strings.Replace(valid, "192.168.31.1", "203.0.113.10", 1), false},
		{"reused secret", strings.Replace(valid, "router-only", "cloudflare-only", 1), false},
		{"missing TLS key", strings.Replace(valid, "router.key", "", 1), false},
		{"trailing content", valid + "{}", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := loadConfig(path)
			if (err == nil) != tc.want {
				t.Fatalf("loadConfig returned %v, success expected: %v", err, tc.want)
			}
		})
	}
}
