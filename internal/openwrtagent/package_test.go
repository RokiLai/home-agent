package openwrtagent

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"strings"
	"testing"
)

func archive(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zip := gzip.NewWriter(&buf)
	out := tar.NewWriter(zip)
	for name, value := range entries {
		if err := out.WriteHeader(&tar.Header{Name: "./" + name, Mode: 0755, Size: int64(len(value))}); err != nil {
			t.Fatal(err)
		}
		if _, err := out.Write(value); err != nil {
			t.Fatal(err)
		}
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zip.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestOpenWrtExecutable(t *testing.T) {
	control := archive(t, map[string][]byte{"control": []byte("Package: homeagent-agent-openwrt\nVersion: 0.6.35-r1\nArchitecture: mipsel_24kc\n")})
	data := archive(t, map[string][]byte{"usr/sbin/homeagent-agent-openwrt": []byte("binary"), "etc/init.d/untrusted": []byte("ignored")})
	pkg := archive(t, map[string][]byte{"control.tar.gz": control, "data.tar.gz": data})
	got, err := Executable(bytes.NewReader(pkg), "mipsel_24kc", "v0.6.35")
	if err != nil || string(got) != "binary" {
		t.Fatalf("Executable = %q, %v", got, err)
	}
	if _, err := Executable(bytes.NewReader(pkg), "mips_24kc", "v0.6.35"); err == nil {
		t.Fatal("wrong package ABI accepted")
	}
	if _, err := Executable(bytes.NewReader(pkg), "mipsel_24kc", "v0.6.36"); err == nil {
		t.Fatal("wrong package version accepted")
	}
}

func TestOpenWrtPlatformMatchesArchitecture(t *testing.T) {
	arch := packageArchitecture(strings.NewReader("DISTRIB_ID='OpenWrt'\nDISTRIB_ARCH='mipsel_24kc'\n"))
	if !Matches(arch, "linux", "mipsle") || Matches(arch, "linux", "mips") || Matches(arch, "darwin", "mipsle") {
		t.Fatalf("unexpected match for architecture %q", arch)
	}
}

func TestImmortalWrtFilogicPlatform(t *testing.T) {
	arch := packageArchitecture(strings.NewReader("DISTRIB_ID='ImmortalWrt'\nDISTRIB_ARCH='aarch64_cortex-a53'\n"))
	if arch != "aarch64_cortex-a53" || !Matches(arch, "linux", "arm64") ||
		Matches("aarch64_generic", "linux", "arm64") || Matches(arch, "linux", "mipsle") {
		t.Fatalf("unexpected ImmortalWrt ABI match for %q", arch)
	}
	if BridgeVersion("linux", "arm64") != "v0.6.35" || BridgeVersion("linux", "mipsle") != "v0.6.34" {
		t.Fatal("incorrect bridge version per architecture")
	}
}
