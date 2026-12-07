package registry

import (
	"sort"
	"strings"
	"time"

	"homeagent/internal/auth"
	"homeagent/internal/device"
)

func (r *Registry) AllGrants() []device.DeviceGrant {
	r.mu.RLock()
	defer r.mu.RUnlock()
	result := []device.DeviceGrant{}
	for _, grants := range r.grants {
		for _, grant := range grants {
			result = append(result, *grant)
		}
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].CreatedAt.Equal(result[j].CreatedAt) {
			if result[i].DeviceID == result[j].DeviceID {
				return result[i].UserID > result[j].UserID
			}
			return result[i].DeviceID > result[j].DeviceID
		}
		return result[i].CreatedAt.After(result[j].CreatedAt)
	})
	return result
}

// FilterDevicesForUser 返回对指定用户可见的所有设备列表快照
func (r *Registry) FilterDevicesForUser(userID string, isOwnerRole bool) []device.Device {
	r.mu.RLock()
	defer r.mu.RUnlock()

	list := make([]device.Device, 0, len(r.devices))
	for _, d := range r.devices {
		if isOwnerRole || d.OwnerUserID == userID || r.hasUserGrantLocked(userID, d.ID) {
			list = append(list, d)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].CreatedAt.Equal(list[j].CreatedAt) {
			return list[i].ID > list[j].ID
		}
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	return list
}

// SetGrant 创建或更新单台设备的共享授权，禁止向设备所有者创建冗余授权
func (r *Registry) SetGrant(deviceID, userID string, level device.GrantLevel, grantedBy string) (*device.DeviceGrant, error) {
	if !device.IsValidGrantLevel(level) {
		return nil, device.ErrInvalidGrantLevel
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	d, ok := r.devices[deviceID]
	if !ok {
		return nil, ErrNotFound
	}
	if d.OwnerUserID == userID {
		return nil, device.ErrGrantToOwner
	}

	now := time.Now().UTC()
	var g *device.DeviceGrant
	if devGrants, exists := r.grants[deviceID]; exists {
		if existing, found := devGrants[userID]; found {
			existing.Level = level
			existing.GrantedBy = grantedBy
			existing.UpdatedAt = now
			existing.Revision++
			g = existing
		}
	}

	if g == nil {
		g = &device.DeviceGrant{
			ID:        device.GenerateGrantID(),
			DeviceID:  deviceID,
			UserID:    userID,
			Level:     level,
			GrantedBy: grantedBy,
			CreatedAt: now,
			UpdatedAt: now,
			Revision:  1,
		}
		r.addGrantIndexLocked(g)
	}

	if err := r.writeLocked(); err != nil {
		return nil, err
	}

	gCopy := *g
	return &gCopy, nil
}

// RevokeGrant 撤销指定用户的设备共享授权
func (r *Registry) RevokeGrant(deviceID, userID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, ok := r.devices[deviceID]; !ok {
		return ErrNotFound
	}

	if devGrants, ok := r.grants[deviceID]; ok {
		delete(devGrants, userID)
	}
	if uGrants, ok := r.userGrants[userID]; ok {
		delete(uGrants, deviceID)
	}

	return r.writeLocked()
}

// ListGrants 列出指定设备的所有共享授权
func (r *Registry) ListGrants(deviceID string) []*device.DeviceGrant {
	r.mu.RLock()
	defer r.mu.RUnlock()

	var list []*device.DeviceGrant
	if devGrants, ok := r.grants[deviceID]; ok {
		for _, g := range devGrants {
			gCopy := *g
			list = append(list, &gCopy)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].CreatedAt.Equal(list[j].CreatedAt) {
			return list[i].UserID > list[j].UserID
		}
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	return list
}

// GetUserGrants 列出指定用户获得的所有设备授权
func (r *Registry) GetUserGrants(userID string) []*device.DeviceGrant {
	r.mu.RLock()
	defer r.mu.RUnlock()

	var list []*device.DeviceGrant
	if uGrants, ok := r.userGrants[userID]; ok {
		for _, g := range uGrants {
			gCopy := *g
			list = append(list, &gCopy)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].CreatedAt.Equal(list[j].CreatedAt) {
			return list[i].DeviceID > list[j].DeviceID
		}
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	return list
}

// TransferOwnership 原子转移设备所有权，清理新所有者冗余 Grant，并可选择为旧所有者保留共享权限
func (r *Registry) TransferOwnership(deviceID, newOwnerID, currentActorID string, retainLevel *device.GrantLevel) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	d, ok := r.devices[deviceID]
	if !ok {
		return ErrNotFound
	}

	oldOwnerID := d.OwnerUserID
	d.OwnerUserID = newOwnerID
	d.UpdatedAt = time.Now().UTC()
	r.devices[deviceID] = d

	// 清除新 Owner 的原有 Grant（因为 Owner 自动获得全量权限）
	if devGrants, ok := r.grants[deviceID]; ok {
		delete(devGrants, newOwnerID)
	}
	if uGrants, ok := r.userGrants[newOwnerID]; ok {
		delete(uGrants, deviceID)
	}

	// 若显式指定为旧 Owner 保留权限
	if retainLevel != nil && device.IsValidGrantLevel(*retainLevel) && oldOwnerID != "" && oldOwnerID != newOwnerID {
		now := time.Now().UTC()
		g := &device.DeviceGrant{
			ID:        device.GenerateGrantID(),
			DeviceID:  deviceID,
			UserID:    oldOwnerID,
			Level:     *retainLevel,
			GrantedBy: currentActorID,
			CreatedAt: now,
			UpdatedAt: now,
			Revision:  1,
		}
		r.addGrantIndexLocked(g)
	} else if oldOwnerID != "" {
		// 默认切断旧 Owner 的所有访问权限
		if devGrants, ok := r.grants[deviceID]; ok {
			delete(devGrants, oldOwnerID)
		}
		if uGrants, ok := r.userGrants[oldOwnerID]; ok {
			delete(uGrants, deviceID)
		}
	}

	return r.writeLocked()
}

// addGrantIndexLocked 将 Grant 记录加入内存双向索引
func (r *Registry) addGrantIndexLocked(g *device.DeviceGrant) {
	if _, ok := r.grants[g.DeviceID]; !ok {
		r.grants[g.DeviceID] = make(map[string]*device.DeviceGrant)
	}
	r.grants[g.DeviceID][g.UserID] = g

	if _, ok := r.userGrants[g.UserID]; !ok {
		r.userGrants[g.UserID] = make(map[string]*device.DeviceGrant)
	}
	r.userGrants[g.UserID][g.DeviceID] = g
}

func (r *Registry) hasUserGrantLocked(userID, deviceID string) bool {
	if devGrants, ok := r.grants[deviceID]; ok {
		_, found := devGrants[userID]
		return found
	}
	return false
}

// ---------- 实现 auth.DeviceScopeResolver 接口 ----------

// IsDeviceVisible 判定设备是否存在且对该用户是否可见（属于其所有或获得共享授权）
func (r *Registry) IsDeviceVisible(userID string, deviceID string) (visible bool, exists bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	d, ok := r.devices[deviceID]
	if !ok {
		return false, false
	}
	if d.OwnerUserID == userID || r.hasUserGrantLocked(userID, deviceID) {
		return true, true
	}
	return false, true
}

// IsDeviceOwner 判定指定用户是否为该设备的所有者
func (r *Registry) IsDeviceOwner(userID string, deviceID string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()

	d, ok := r.devices[deviceID]
	if !ok {
		return false
	}
	return d.OwnerUserID == userID
}

// HasDevicePermission 判定指定用户对该设备是否具备特定操作权限（基于设备授权级别）
func (r *Registry) HasDevicePermission(userID string, deviceID string, perm auth.Permission) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()

	d, ok := r.devices[deviceID]
	if !ok {
		return false
	}
	if d.OwnerUserID == userID {
		return true
	}

	devGrants, ok := r.grants[deviceID]
	if !ok {
		return false
	}
	g, ok := devGrants[userID]
	if !ok {
		return false
	}

	switch perm {
	case auth.PermDevicesRead, auth.PermCommandsRead, auth.PermHealthRead, auth.PermAlertsRead:
		return true
	case auth.PermDevicesSync, auth.PermDevicesWake, auth.PermDevicesShutdown, auth.PermDevicesUpgrade, auth.PermCommandsCancel:
		return g.Level == device.GrantLevelOperate || g.Level == device.GrantLevelManage
	case auth.PermDevicesUpdate, auth.PermAlertsManage:
		return g.Level == device.GrantLevelManage
	default:
		return false
	}
}

// SetLegacyJoinToken 设置旧版兼容凭据（仅用于平滑迁移，无管理员权限）
func (r *Registry) SetLegacyJoinToken(token string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.legacyJoinTokenHash = ""
	if token = strings.TrimSpace(token); token != "" {
		r.legacyJoinTokenHash = auth.HashToken(token)
	}
}

// AuthorizeDevice 校验设备专用 Token 并防范跨设备越权（IDOR）
func (r *Registry) AuthorizeDevice(rawToken, deviceID string) error {
	if rawToken == "" || deviceID == "" {
		return auth.ErrDeviceNotFound
	}
	r.mu.RLock()
	defer r.mu.RUnlock()

	reqDev, ok := r.devices[deviceID]
	if !ok {
		return auth.ErrDeviceNotFound
	}

	tokenHash := auth.HashToken(rawToken)

	// 1. 若目标设备已绑定专用 DeviceTokenHash
	if reqDev.DeviceTokenHash != "" {
		if auth.SecureCompareHash(reqDev.DeviceTokenHash, tokenHash) {
			return nil
		}
		// The target hash has already failed comparison; any indexed match belongs elsewhere.
		if r.tokenHashCounts[tokenHash] > 0 {
			return auth.ErrDeviceMismatch
		}
		return auth.ErrUnauthorized
	}

	// 2. 若目标设备未绑定 Token（存量旧设备），且配置了 legacyJoinToken 且比对成功
	if auth.SecureCompareHash(r.legacyJoinTokenHash, tokenHash) {
		return nil
	}

	return auth.ErrUnauthorized
}
