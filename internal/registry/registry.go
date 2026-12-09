// Package registry 提供设备信息的持久化注册表管理、原子文件读写、共享授权与所有权转移能力。
package registry

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"homeagent/internal/device"
	"homeagent/internal/store"
	"homeagent/internal/wol"
)

// ErrNotFound 当在注册表中查询不存在的设备 ID 时返回此错误。
var ErrNotFound = errors.New("device not found")

type fileData struct {
	Devices []device.Device      `json:"devices"`
	Grants  []device.DeviceGrant `json:"grants,omitempty"`
}

// Registry 维护内存中的设备与共享授权列表，并通过线程安全的互斥锁提供持久化 JSON 文件的原子读写操作。
type Registry struct {
	mu                  sync.RWMutex
	path                string
	devices             map[string]device.Device
	grants              map[string]map[string]*device.DeviceGrant // deviceID -> userID -> DeviceGrant
	userGrants          map[string]map[string]*device.DeviceGrant // userID -> deviceID -> DeviceGrant
	defaultOwnerID      string
	legacyJoinTokenHash string
	tokenHashCounts     map[string]int
	controlPlane        *store.ControlPlaneService
}

// Open 从指定的 JSON 文件路径加载设备与授权注册表；若文件不存在则初始化空注册表。
func Open(path string) (*Registry, error) {
	r := &Registry{
		path:       path,
		devices:    map[string]device.Device{},
		grants:     map[string]map[string]*device.DeviceGrant{},
		userGrants: map[string]map[string]*device.DeviceGrant{},
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return nil, err
	}
	var data fileData
	if err := json.Unmarshal(b, &data); err != nil {
		return nil, fmt.Errorf("decode registry: %w", err)
	}
	for _, d := range data.Devices {
		if err := device.NormalizeSSHPorts(&d); err != nil {
			return nil, err
		}
		d.Addresses = device.FilterAndSortAddresses(d.Addresses)
		r.setDeviceLocked(d.ID, d)
	}
	for _, g := range data.Grants {
		gCopy := g
		r.addGrantIndexLocked(&gCopy)
	}
	// Loading must preserve legacy bytes until migration verifies its backup.
	// Normalized ports are persisted by subsequent business writes.
	return r, nil
}

// SetDefaultOwnerID 设置首选 Owner ID 用于存量设备向后兼容归属绑定
func (r *Registry) SetDefaultOwnerID(ownerID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.defaultOwnerID = strings.TrimSpace(ownerID)
	// 若存量设备没有 OwnerUserID，自动绑定
	if r.defaultOwnerID != "" {
		changed := false
		for id, d := range r.devices {
			if d.OwnerUserID == "" {
				d.OwnerUserID = r.defaultOwnerID
				r.setDeviceLocked(id, d)
				changed = true
			}
		}
		if changed {
			_ = r.writeLocked()
		}
	}
}

// Save 校验并持久化保存设备信息。
func (r *Registry) Save(d device.Device) (device.Device, error) {
	report := d.SSHPort
	return r.SaveWithSSHPortReport(d, &report)
}

// SaveWithSSHPortReport protects settings from stale facts; nil retains the latest report.
func (r *Registry) SaveWithSSHPortReport(d device.Device, report *int) (device.Device, error) {
	if err := device.Validate(d); err != nil {
		return device.Device{}, err
	}
	if strings.TrimSpace(d.MAC) != "" {
		_, norm, err := wol.ParseAndValidateMAC(d.MAC)
		if err != nil {
			return device.Device{}, err
		}
		d.MAC = norm
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UTC()
	if old, ok := r.devices[d.ID]; ok {
		d.SSHPortOverride = old.SSHPortOverride
		d.SSHPortReported = old.SSHPortReported
		d.DDNSIgnoreRouterPrefix = old.DDNSIgnoreRouterPrefix
		if d.SSHPortReported == 0 {
			d.SSHPortReported = old.SSHPort
		}
	} else {
		d.SSHPortOverride = 0
		d.SSHPortReported = d.SSHPort
	}
	if report != nil {
		d.SSHPortReported = *report
	}
	if err := device.NormalizeSSHPorts(&d); err != nil {
		return device.Device{}, err
	}
	if old, ok := r.devices[d.ID]; ok {
		d.CreatedAt = old.CreatedAt
		if d.OwnerUserID == "" {
			d.OwnerUserID = old.OwnerUserID
		}
		if d.Alias == "" {
			d.Alias = old.Alias
		}
		if d.MAC == "" {
			d.MAC = old.MAC
		}
		if d.AgentVersion == "" {
			d.AgentVersion = old.AgentVersion
		}
		if d.SyncStatus == "" {
			d.SyncStatus = old.SyncStatus
		}
		if d.AppliedVersion == 0 {
			d.AppliedVersion = old.AppliedVersion
		}
		if d.AppliedHash == "" {
			d.AppliedHash = old.AppliedHash
		}
		if d.SyncError == "" {
			d.SyncError = old.SyncError
		}
		if d.SyncUpdatedAt.IsZero() {
			d.SyncUpdatedAt = old.SyncUpdatedAt
		}
		if !d.GitHubSyncEnabled && old.GitHubSyncEnabled {
			d.GitHubSyncEnabled = old.GitHubSyncEnabled
		}
		if d.GitHubStatus == "" {
			d.GitHubStatus = old.GitHubStatus
		}
		if d.GitHubKeyID == 0 {
			d.GitHubKeyID = old.GitHubKeyID
		}
		if d.GitHubFingerprint == "" {
			d.GitHubFingerprint = old.GitHubFingerprint
		}
		if d.GitHubUpdatedAt.IsZero() {
			d.GitHubUpdatedAt = old.GitHubUpdatedAt
		}
		if d.DeviceTokenHash == "" {
			d.DeviceTokenHash = old.DeviceTokenHash
		}
		if d.ControlProtocols == nil {
			d.ControlProtocols = old.ControlProtocols
		}
	} else {
		d.CreatedAt = now
		if d.OwnerUserID == "" && r.defaultOwnerID != "" {
			d.OwnerUserID = r.defaultOwnerID
		}
	}
	d.Addresses = device.FilterAndSortAddresses(d.Addresses)
	d.UpdatedAt, d.LastSeenAt = now, now
	old, existed := r.devices[d.ID]
	r.setDeviceLocked(d.ID, d)
	if err := r.writeLocked(); err != nil {
		if existed {
			r.setDeviceLocked(d.ID, old)
		} else {
			r.deleteDeviceLocked(d.ID)
		}
		return device.Device{}, err
	}
	return d, nil
}

// List 返回所有已注册设备的切片快照。
func (r *Registry) List() []device.Device {
	r.mu.RLock()
	defer r.mu.RUnlock()
	list := make([]device.Device, 0, len(r.devices))
	for _, d := range r.devices {
		list = append(list, d)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].CreatedAt.Equal(list[j].CreatedAt) {
			return list[i].ID > list[j].ID
		}
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	return list
}

func (r *Registry) ReplaceDevicesFromControlPlane(devices []device.Device) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.devices = make(map[string]device.Device, len(devices))
	r.tokenHashCounts = make(map[string]int)
	for _, item := range devices {
		r.setDeviceLocked(item.ID, item)
	}
}

func (r *Registry) AttachControlPlane(service *store.ControlPlaneService, devices []device.Device, grants []device.DeviceGrant) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.controlPlane = service
	r.devices = make(map[string]device.Device, len(devices))
	r.tokenHashCounts = make(map[string]int)
	r.grants = make(map[string]map[string]*device.DeviceGrant)
	r.userGrants = make(map[string]map[string]*device.DeviceGrant)
	for _, item := range devices {
		r.setDeviceLocked(item.ID, item)
	}
	for index := range grants {
		copy := grants[index]
		r.addGrantIndexLocked(&copy)
	}
}

func (r *Registry) ApplyCommittedDevice(item device.Device) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setDeviceLocked(item.ID, item)
}

// Get 根据设备 ID 获取设备详情；若不存在则返回 ErrNotFound。
func (r *Registry) Get(id string) (device.Device, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	d, ok := r.devices[id]
	if !ok {
		return device.Device{}, ErrNotFound
	}
	return d, nil
}

// Delete 从注册表中删除指定设备，并原子级联清理其所有共享授权记录。
func (r *Registry) Delete(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	old, ok := r.devices[id]
	if !ok {
		return ErrNotFound
	}
	r.deleteDeviceLocked(id)
	// 级联清理该设备的全部 Grant
	if devGrants, ok := r.grants[id]; ok {
		for uID := range devGrants {
			if ug, exists := r.userGrants[uID]; exists {
				delete(ug, id)
			}
		}
		delete(r.grants, id)
	}

	if err := r.writeLocked(); err != nil {
		r.setDeviceLocked(id, old)
		return err
	}
	return nil
}

// DeleteDevicesByOwner 级联物理删除指定用户所拥有的全部设备及授权（支持用户删除时物理级联清理）
func (r *Registry) DeleteDevicesByOwner(ownerUserID string) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	var deletedIDs []string
	for id, d := range r.devices {
		if d.OwnerUserID == ownerUserID {
			deletedIDs = append(deletedIDs, id)
			r.deleteDeviceLocked(id)
			if devGrants, ok := r.grants[id]; ok {
				for uID := range devGrants {
					if ug, exists := r.userGrants[uID]; exists {
						delete(ug, id)
					}
				}
				delete(r.grants, id)
			}
		}
	}

	if len(deletedIDs) > 0 {
		if err := r.writeLocked(); err != nil {
			return nil, err
		}
	}
	return deletedIDs, nil
}
