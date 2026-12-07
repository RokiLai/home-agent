package auth

import (
	"errors"
	"sort"
	"strings"
	"time"
)

// CreateUser 创建新用户
func (sm *SessionManager) CreateUser(username, password string, role Role, createdBy string) (*User, error) {
	if err := ValidateUsernameFormat(username); err != nil {
		return nil, err
	}
	if len(password) < 6 {
		return nil, ErrPasswordTooShort
	}
	if !IsValidRole(role) {
		return nil, ErrInvalidRole
	}

	sm.mu.Lock()
	defer sm.mu.Unlock()

	key := NormalizeUsernameKey(username)
	if _, exists := sm.userKeys[key]; exists {
		return nil, ErrUsernameConflict
	}

	hash, err := HashPassword(password)
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	userID := GenerateUserID()
	user := &User{
		ID:             userID,
		Username:       strings.TrimSpace(username),
		UsernameKey:    key,
		PasswordHash:   hash,
		Role:           role,
		Status:         UserStatusActive,
		SessionVersion: 1,
		CreatedBy:      createdBy,
		CreatedAt:      now,
		UpdatedAt:      now,
		Revision:       1,
	}

	if sm.userBackend != nil {
		uCopy := *user
		if err := sm.userBackend.SaveUser(&uCopy); err != nil {
			return nil, err
		}
	}

	sm.users[userID] = user
	sm.userKeys[key] = userID

	if err := sm.saveLocked(); err != nil {
		delete(sm.users, userID)
		delete(sm.userKeys, key)
		return nil, err
	}

	userCopy := *user
	return &userCopy, nil
}

// UpdateUserRole 修改用户角色（若降级最后一个活跃 owner 则安全拒绝）
func (sm *SessionManager) UpdateUserRole(userID string, newRole Role) error {
	if !IsValidRole(newRole) {
		return ErrInvalidRole
	}

	sm.mu.Lock()
	defer sm.mu.Unlock()

	u, ok := sm.users[userID]
	if !ok {
		return ErrUserNotFound
	}

	if u.Role == RoleOwner && newRole != RoleOwner {
		if sm.countActiveOwnersLocked() <= 1 {
			return ErrLastOwnerRequired
		}
	}

	now := time.Now().UTC()
	updated := *u
	updated.Role = newRole
	updated.SessionVersion++
	updated.UpdatedAt = now
	updated.Revision++

	if sm.userBackend != nil {
		uCopy := updated
		if err := sm.userBackend.SaveUser(&uCopy); err != nil {
			return err
		}
	}
	*u = updated

	for hash, sess := range sm.sessions {
		if sess.UserID == userID {
			delete(sm.sessions, hash)
		}
	}

	return sm.saveLocked()
}

// DisableUser 禁用用户账号（若禁用最后一个活跃 owner 则安全拒绝）
func (sm *SessionManager) DisableUser(userID string) error {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	u, ok := sm.users[userID]
	if !ok {
		return ErrUserNotFound
	}
	if u.Status == UserStatusDisabled {
		return nil
	}

	if u.Role == RoleOwner {
		if sm.countActiveOwnersLocked() <= 1 {
			return ErrLastOwnerRequired
		}
	}

	now := time.Now().UTC()
	updated := *u
	updated.Status = UserStatusDisabled
	updated.DisabledAt = &now
	updated.SessionVersion++
	updated.UpdatedAt = now
	updated.Revision++

	if sm.userBackend != nil {
		uCopy := updated
		if err := sm.userBackend.SaveUser(&uCopy); err != nil {
			return err
		}
	}
	*u = updated

	for hash, sess := range sm.sessions {
		if sess.UserID == userID {
			delete(sm.sessions, hash)
		}
	}

	return sm.saveLocked()
}

// EnableUser 启用已禁用的用户账号
func (sm *SessionManager) EnableUser(userID string) error {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	u, ok := sm.users[userID]
	if !ok {
		return ErrUserNotFound
	}
	if u.Status == UserStatusActive {
		return nil
	}

	now := time.Now().UTC()
	updated := *u
	updated.Status = UserStatusActive
	updated.DisabledAt = nil
	updated.UpdatedAt = now
	updated.Revision++

	if sm.userBackend != nil {
		uCopy := updated
		if err := sm.userBackend.SaveUser(&uCopy); err != nil {
			return err
		}
	}
	*u = updated

	return sm.saveLocked()
}

// DeleteUser 删除用户（若删除最后一个活跃 owner 则安全拒绝）
func (sm *SessionManager) DeleteUser(userID string) error {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	u, ok := sm.users[userID]
	if !ok {
		return ErrUserNotFound
	}

	if u.Role == RoleOwner && u.Status == UserStatusActive {
		if sm.countActiveOwnersLocked() <= 1 {
			return ErrLastOwnerRequired
		}
	}

	if sm.userBackend != nil {
		if err := sm.userBackend.DeleteUser(userID); err != nil {
			return err
		}
	}

	delete(sm.users, userID)
	delete(sm.userKeys, u.UsernameKey)

	for hash, sess := range sm.sessions {
		if sess.UserID == userID {
			delete(sm.sessions, hash)
		}
	}

	return sm.saveLocked()
}

// UpsertUser 将外部用户记录原子同步/导入至 SessionManager 内存与索引中
func (sm *SessionManager) UpsertUser(u *User) error {
	if u == nil || u.ID == "" {
		return errors.New("invalid user")
	}
	sm.mu.Lock()
	defer sm.mu.Unlock()

	key := u.UsernameKey
	if key == "" {
		key = NormalizeUsernameKey(u.Username)
	}
	cp := *u
	sm.users[u.ID] = &cp
	sm.userKeys[key] = u.ID
	return nil
}

// GetUser 获取指定用户详情副本
func (sm *SessionManager) GetUser(userID string) (*User, error) {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	u, ok := sm.users[userID]
	if !ok {
		return nil, ErrUserNotFound
	}
	userCopy := *u
	return &userCopy, nil
}

// GetUserByUsername 根据用户名查找用户
func (sm *SessionManager) GetUserByUsername(username string) (*User, error) {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	key := NormalizeUsernameKey(username)
	userID, ok := sm.userKeys[key]
	if !ok {
		return nil, ErrUserNotFound
	}

	u, ok := sm.users[userID]
	if !ok {
		return nil, ErrUserNotFound
	}
	userCopy := *u
	return &userCopy, nil
}

// ListUsers 获取所有用户列表
func (sm *SessionManager) ListUsers() []*User {
	return sm.snapshotUsers(true)
}

// ExportUsers 导出当前用户的完整深拷贝快照（保留 PasswordHash，用于受控迁移回填）。
func (sm *SessionManager) ExportUsers() []*User {
	return sm.snapshotUsers(false)
}

func (sm *SessionManager) snapshotUsers(stripPassword bool) []*User {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	list := make([]*User, 0, len(sm.users))
	for _, u := range sm.users {
		cp := cloneUser(u)
		if cp == nil {
			continue
		}
		if stripPassword {
			// 移除敏感密码哈希后返回摘要
			cp.PasswordHash = ""
		}
		list = append(list, cp)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].CreatedAt.Equal(list[j].CreatedAt) {
			return list[i].ID > list[j].ID
		}
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	return list
}

func cloneUser(u *User) *User {
	if u == nil {
		return nil
	}
	cp := *u
	if u.LastLoginAt != nil {
		t := *u.LastLoginAt
		cp.LastLoginAt = &t
	}
	if u.DisabledAt != nil {
		t := *u.DisabledAt
		cp.DisabledAt = &t
	}
	return &cp
}

// CountActiveOwners 返回当前活跃状态的 Owner 数量
func (sm *SessionManager) CountActiveOwners() int {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	return sm.countActiveOwnersLocked()
}

func (sm *SessionManager) countActiveOwnersLocked() int {
	count := 0
	for _, u := range sm.users {
		if u.Status == UserStatusActive && u.Role == RoleOwner {
			count++
		}
	}
	return count
}
