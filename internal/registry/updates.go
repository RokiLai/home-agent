package registry

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"homeagent/internal/device"
	"homeagent/internal/wol"
)

// UpdateAlias 更新指定设备的自定义别名。
func (r *Registry) UpdateAlias(id string, alias string) (device.Device, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.devices[id]
	if !ok {
		return device.Device{}, ErrNotFound
	}
	now := time.Now().UTC()
	d.Alias = strings.TrimSpace(alias)
	d.UpdatedAt = now
	old := r.devices[id]
	r.devices[id] = d
	if err := r.writeLocked(); err != nil {
		r.devices[id] = old
		return device.Device{}, err
	}
	return d, nil
}

// UpdateMAC 校验并更新指定设备的物理 MAC 地址。
func (r *Registry) UpdateMAC(id string, mac string) (device.Device, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.devices[id]
	if !ok {
		return device.Device{}, ErrNotFound
	}
	clean := strings.TrimSpace(mac)
	if clean != "" {
		_, norm, err := wol.ParseAndValidateMAC(clean)
		if err != nil {
			return device.Device{}, err
		}
		d.MAC = norm
	} else {
		d.MAC = ""
	}
	now := time.Now().UTC()
	d.UpdatedAt = now
	old := r.devices[id]
	r.devices[id] = d
	if err := r.writeLocked(); err != nil {
		r.devices[id] = old
		return device.Device{}, err
	}
	return d, nil
}

// DevicePatch 描述对受管设备可变属性的原子补丁更新。
type DevicePatch struct {
	Alias                  *string
	MAC                    *string
	GitHubSyncEnabled      *bool
	SSHPortOverride        *int
	DDNSIgnoreRouterPrefix *bool
}

// UpdateDevice 原子更新设备的别名、MAC 地址与 GitHub 同步开关。
func (r *Registry) UpdateDevice(id string, alias *string, mac *string, gitHubSyncEnabled *bool) (device.Device, error) {
	return r.UpdateDeviceWithSSHPort(id, alias, mac, gitHubSyncEnabled, nil)
}

// UpdateDeviceWithSSHPort atomically applies properties and an optional manual port.
func (r *Registry) UpdateDeviceWithSSHPort(id string, alias *string, mac *string, gitHubSyncEnabled *bool, port *int) (device.Device, error) {
	return r.PatchDevice(id, DevicePatch{
		Alias:             alias,
		MAC:               mac,
		GitHubSyncEnabled: gitHubSyncEnabled,
		SSHPortOverride:   port,
	})
}

// PatchDevice 原子应用设备属性补丁并持久化。
func (r *Registry) PatchDevice(id string, patch DevicePatch) (device.Device, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.devices[id]
	if !ok {
		return device.Device{}, ErrNotFound
	}
	if patch.SSHPortOverride != nil {
		if *patch.SSHPortOverride < 0 || *patch.SSHPortOverride > 65535 {
			return device.Device{}, fmt.Errorf("invalid ssh_port_override")
		}
		if err := device.NormalizeSSHPorts(&d); err != nil {
			return device.Device{}, err
		}
		d.SSHPortOverride = *patch.SSHPortOverride
		if err := device.NormalizeSSHPorts(&d); err != nil {
			return device.Device{}, err
		}
	}
	now := time.Now().UTC()
	if patch.Alias != nil {
		d.Alias = strings.TrimSpace(*patch.Alias)
	}
	if patch.MAC != nil {
		clean := strings.TrimSpace(*patch.MAC)
		if clean != "" {
			_, norm, err := wol.ParseAndValidateMAC(clean)
			if err != nil {
				return device.Device{}, err
			}
			d.MAC = norm
		} else {
			d.MAC = ""
		}
	}
	if patch.GitHubSyncEnabled != nil {
		d.GitHubSyncEnabled = *patch.GitHubSyncEnabled
		d.GitHubUpdatedAt = now
	}
	if patch.DDNSIgnoreRouterPrefix != nil {
		d.DDNSIgnoreRouterPrefix = *patch.DDNSIgnoreRouterPrefix
	}
	d.UpdatedAt = now
	old := r.devices[id]
	r.devices[id] = d
	if err := r.writeLocked(); err != nil {
		r.devices[id] = old
		return device.Device{}, err
	}
	return d, nil
}

// UpdateGitHubSyncEnabled 更新指定设备的 GitHub 同步开启/关闭状态。
func (r *Registry) UpdateGitHubSyncEnabled(id string, enabled bool) (device.Device, error) {
	return r.UpdateDevice(id, nil, nil, &enabled)
}

// UpdateGitHubStatus 更新指定设备的 GitHub SSH 密钥注册状态、公钥 ID 及指纹。
func (r *Registry) UpdateGitHubStatus(id string, status string, keyID int64, fingerprint string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.devices[id]
	if !ok {
		return ErrNotFound
	}
	now := time.Now().UTC()
	d.GitHubStatus = status
	if keyID > 0 {
		d.GitHubKeyID = keyID
	}
	if fingerprint != "" {
		d.GitHubFingerprint = fingerprint
	}
	d.GitHubUpdatedAt = now
	d.UpdatedAt = now
	old := r.devices[id]
	r.devices[id] = d
	if err := r.writeLocked(); err != nil {
		r.devices[id] = old
		return err
	}
	return nil
}

// UpdateAgentVersion 记录 Agent 上报的当前运行版本号并刷新 LastSeenAt。
func (r *Registry) UpdateAgentVersion(id string, agentVersion string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.devices[id]
	if !ok {
		return ErrNotFound
	}
	clean := strings.TrimSpace(agentVersion)
	if clean != "" {
		d.AgentVersion = clean
	}
	now := time.Now().UTC()
	d.UpdatedAt = now
	d.LastSeenAt = now
	old := r.devices[id]
	r.devices[id] = d
	if err := r.writeLocked(); err != nil {
		r.devices[id] = old
		return err
	}
	return nil
}

// TouchLastSeen 更新指定设备的活跃时间 LastSeenAt 与 UpdatedAt。
func (r *Registry) TouchLastSeen(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.devices[id]
	if !ok {
		return ErrNotFound
	}
	now := time.Now().UTC()
	d.UpdatedAt = now
	d.LastSeenAt = now
	old := r.devices[id]
	r.devices[id] = d
	if err := r.writeLocked(); err != nil {
		r.devices[id] = old
		return err
	}
	return nil
}

// UpdateSyncStatus 记录 Agent 状态 ACK 回执（同步状态、版本号、哈希、错误信息及最新活跃时间）。
func (r *Registry) UpdateSyncStatus(id string, status string, version int64, hash string, errMsg string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.devices[id]
	if !ok {
		return ErrNotFound
	}
	now := time.Now().UTC()
	d.SyncStatus = status
	d.AppliedVersion = version
	d.AppliedHash = hash
	d.SyncError = errMsg
	d.SyncUpdatedAt = now
	d.LastSeenAt = now
	old := r.devices[id]
	r.devices[id] = d
	if err := r.writeLocked(); err != nil {
		r.devices[id] = old
		return err
	}
	return nil
}

func (r *Registry) writeLocked() error {
	if r.controlPlane != nil {
		devices := make([]device.Device, 0, len(r.devices))
		for _, item := range r.devices {
			devices = append(devices, item)
		}
		grants := make([]device.DeviceGrant, 0)
		for _, deviceGrants := range r.grants {
			for _, grant := range deviceGrants {
				grants = append(grants, *grant)
			}
		}
		return r.controlPlane.ReplaceRegistryState(context.Background(), devices, grants)
	}
	if err := os.MkdirAll(filepath.Dir(r.path), 0700); err != nil {
		return err
	}

	devicesList := make([]device.Device, 0, len(r.devices))
	for _, d := range r.devices {
		devicesList = append(devicesList, d)
	}
	sort.Slice(devicesList, func(i, j int) bool { return devicesList[i].ID < devicesList[j].ID })

	grantsList := make([]device.DeviceGrant, 0)
	for _, devGrants := range r.grants {
		for _, g := range devGrants {
			grantsList = append(grantsList, *g)
		}
	}
	sort.Slice(grantsList, func(i, j int) bool { return grantsList[i].ID < grantsList[j].ID })

	data := fileData{
		Devices: devicesList,
		Grants:  grantsList,
	}

	b, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(r.path), ".devices-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		tmp.Close()
		if !ok {
			os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0600); err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, r.path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(r.path))
	if err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	ok = true
	return nil
}

// setDeviceLocked keeps the hash index consistent with all token-bearing writes.
func (r *Registry) setDeviceLocked(id string, value device.Device) {
	if r.tokenHashCounts == nil {
		r.tokenHashCounts = make(map[string]int)
	}
	if old, ok := r.devices[id]; ok {
		r.removeTokenHashLocked(old.DeviceTokenHash)
	}
	r.devices[id] = value
	if value.DeviceTokenHash != "" {
		r.tokenHashCounts[value.DeviceTokenHash]++
	}
}

func (r *Registry) removeTokenHashLocked(hash string) {
	if r.tokenHashCounts[hash] > 1 {
		r.tokenHashCounts[hash]--
	} else {
		delete(r.tokenHashCounts, hash)
	}
}

func (r *Registry) deleteDeviceLocked(id string) {
	if old, ok := r.devices[id]; ok {
		r.removeTokenHashLocked(old.DeviceTokenHash)
	}
	delete(r.devices, id)
}
