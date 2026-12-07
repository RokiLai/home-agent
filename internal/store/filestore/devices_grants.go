package filestore

import (
	"sort"

	"homeagent/internal/auth"
	"homeagent/internal/device"
	"homeagent/internal/store"
)

// DeviceStore 实现

func (fs *FileStore) GetDevice(id string) (*device.Device, error) {
	fs.mu.RLock()
	defer fs.mu.RUnlock()

	d, ok := fs.devices[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *d
	return &cp, nil
}

func (fs *FileStore) ListDevices() ([]*device.Device, error) {
	fs.mu.RLock()
	defer fs.mu.RUnlock()

	list := make([]*device.Device, 0, len(fs.devices))
	for _, d := range fs.devices {
		cp := *d
		list = append(list, &cp)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].CreatedAt.Equal(list[j].CreatedAt) {
			return list[i].ID > list[j].ID
		}
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	return list, nil
}

func (fs *FileStore) SaveDevice(dev *device.Device) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	cp := *dev
	fs.devices[dev.ID] = &cp
	return fs.saveDevicesLocked()
}

func (fs *FileStore) DeleteDevice(id string) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	delete(fs.devices, id)
	delete(fs.grants, id)
	return fs.saveDevicesLocked()
}

func (fs *FileStore) DeleteDevicesByOwner(ownerUserID string) ([]string, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	var deleted []string
	for id, dev := range fs.devices {
		if dev.OwnerUserID == ownerUserID {
			delete(fs.devices, id)
			delete(fs.grants, id)
			deleted = append(deleted, id)
		}
	}
	if len(deleted) > 0 {
		_ = fs.saveDevicesLocked()
	}
	return deleted, nil
}

func (fs *FileStore) ListGrants(deviceID string) ([]*device.DeviceGrant, error) {
	fs.mu.RLock()
	defer fs.mu.RUnlock()

	devGrants, ok := fs.grants[deviceID]
	if !ok {
		return []*device.DeviceGrant{}, nil
	}
	list := make([]*device.DeviceGrant, 0, len(devGrants))
	for _, g := range devGrants {
		cp := *g
		list = append(list, &cp)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].CreatedAt.Equal(list[j].CreatedAt) {
			return list[i].UserID > list[j].UserID
		}
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	return list, nil
}

func (fs *FileStore) GetGrant(deviceID, userID string) (*device.DeviceGrant, error) {
	fs.mu.RLock()
	defer fs.mu.RUnlock()

	devGrants, ok := fs.grants[deviceID]
	if !ok {
		return nil, store.ErrNotFound
	}
	g, ok := devGrants[userID]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *g
	return &cp, nil
}

func (fs *FileStore) SaveGrant(grant *device.DeviceGrant) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	if _, ok := fs.grants[grant.DeviceID]; !ok {
		fs.grants[grant.DeviceID] = make(map[string]*device.DeviceGrant)
	}
	cp := *grant
	fs.grants[grant.DeviceID][grant.UserID] = &cp
	return fs.saveDevicesLocked()
}

func (fs *FileStore) DeleteGrant(deviceID, userID string) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	if devGrants, ok := fs.grants[deviceID]; ok {
		delete(devGrants, userID)
	}
	return fs.saveDevicesLocked()
}

func (fs *FileStore) DeleteGrantsByDevice(deviceID string) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	delete(fs.grants, deviceID)
	return fs.saveDevicesLocked()
}

func (fs *FileStore) DeleteGrantsByUser(userID string) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	for _, devGrants := range fs.grants {
		delete(devGrants, userID)
	}
	return fs.saveDevicesLocked()
}

// ================= EnrollmentStore 实现 =================

func (fs *FileStore) GetClaimToken(tokenHash string) (*auth.ClaimToken, error) {
	fs.mu.RLock()
	defer fs.mu.RUnlock()

	tok, ok := fs.claimTokens[tokenHash]
	if !ok {
		return nil, store.ErrNotFound
	}
	cp := *tok
	return &cp, nil
}

func (fs *FileStore) ListClaimTokens(ownerUserID string) ([]*auth.ClaimToken, error) {
	fs.mu.RLock()
	defer fs.mu.RUnlock()

	var list []*auth.ClaimToken
	for _, tok := range fs.claimTokens {
		if ownerUserID == "" || tok.OwnerUserID == ownerUserID {
			cp := *tok
			list = append(list, &cp)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].CreatedAt.Equal(list[j].CreatedAt) {
			return list[i].TokenHash > list[j].TokenHash
		}
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	return list, nil
}

func (fs *FileStore) SaveClaimToken(token *auth.ClaimToken) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	cp := *token
	fs.claimTokens[token.TokenHash] = &cp
	return nil
}

func (fs *FileStore) DeleteClaimToken(tokenHash string) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	delete(fs.claimTokens, tokenHash)
	return nil
}

// AuditStore 实现

func (fs *FileStore) Record(event auth.AuditEvent) error {
	fs.mu.Lock()
	defer fs.mu.Unlock()

	if fs.auditCap <= 0 {
		fs.auditCap = 500
	}
	if len(fs.auditEvents) >= fs.auditCap {
		fs.auditEvents = fs.auditEvents[1:]
	}
	fs.auditEvents = append(fs.auditEvents, event)
	return nil
}

func (fs *FileStore) Recent(limit int) ([]auth.AuditEvent, error) {
	fs.mu.RLock()
	defer fs.mu.RUnlock()

	if limit <= 0 || limit > len(fs.auditEvents) {
		limit = len(fs.auditEvents)
	}
	res := make([]auth.AuditEvent, limit)
	total := len(fs.auditEvents)
	for i := 0; i < limit; i++ {
		res[i] = fs.auditEvents[total-1-i]
	}
	return res, nil
}
