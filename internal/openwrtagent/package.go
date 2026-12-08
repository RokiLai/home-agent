package openwrtagent

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"strings"
)

const MaxPackageSize = 8 << 20

// Executable reads the Agent from an OpenWrt tar-based IPK without installing
// other files or running package hooks on the device.
func Executable(r io.Reader, arch, version string) ([]byte, error) {
	outer, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	defer outer.Close()
	var control, data []byte
	files := tar.NewReader(io.LimitReader(outer, MaxPackageSize))
	for {
		h, err := files.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		var destination *[]byte
		switch strings.TrimPrefix(h.Name, "./") {
		case "control.tar.gz":
			destination = &control
		case "data.tar.gz":
			destination = &data
		default:
			continue
		}
		if *destination != nil || h.Typeflag != tar.TypeReg || h.Size < 1 || h.Size > MaxPackageSize/2 {
			return nil, fmt.Errorf("invalid IPK entry %s", h.Name)
		}
		*destination, err = io.ReadAll(files)
		if err != nil {
			return nil, err
		}
	}
	metadata, err := readEntry(control, "control", 8192)
	if err != nil {
		return nil, err
	}
	fields := make(map[string]string)
	for _, line := range strings.Split(string(metadata), "\n") {
		if key, value, ok := strings.Cut(line, ": "); ok {
			if _, duplicate := fields[key]; duplicate {
				return nil, fmt.Errorf("duplicate IPK metadata field %s", key)
			}
			fields[key] = value
		}
	}
	baseVersion, revision, ok := strings.Cut(fields["Version"], "-r")
	if fields["Package"] != "homeagent-agent-openwrt" || fields["Architecture"] != arch ||
		"v"+baseVersion != version || !ok || revision == "" ||
		strings.Trim(revision, "0123456789") != "" {
		return nil, errors.New("IPK metadata does not match the target")
	}
	return readEntry(data, "usr/sbin/homeagent-agent-openwrt", MaxPackageSize/2)
}

func readEntry(blob []byte, name string, max int64) ([]byte, error) {
	zip, err := gzip.NewReader(bytes.NewReader(blob))
	if err != nil {
		return nil, err
	}
	defer zip.Close()
	files := tar.NewReader(io.LimitReader(zip, MaxPackageSize))
	var result []byte
	for {
		h, err := files.Next()
		if errors.Is(err, io.EOF) {
			if len(result) == 0 {
				return nil, fmt.Errorf("missing IPK entry %s", name)
			}
			return result, nil
		}
		if err != nil {
			return nil, err
		}
		if strings.TrimPrefix(h.Name, "./") != name {
			continue
		}
		if result != nil || h.Typeflag != tar.TypeReg || h.Size < 1 || h.Size > max {
			return nil, fmt.Errorf("invalid IPK entry %s", name)
		}
		result, err = io.ReadAll(files)
		if err != nil {
			return nil, err
		}
	}
}
