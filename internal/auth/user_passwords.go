package auth

import (
	"errors"
	"strings"
	"time"
)

// AuthenticateUser 校验用户名与密码，成功则返回对应 User 实体
func (sm *SessionManager) AuthenticateUser(username, password string) (*User, error) {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	key := NormalizeUsernameKey(username)
	userID, ok := sm.userKeys[key]
	if !ok {
		return nil, ErrUnauthorized
	}

	u, ok := sm.users[userID]
	if !ok || u.Status != UserStatusActive || u.PasswordHash == "" {
		return nil, ErrUnauthorized
	}

	if !CheckPassword(u.PasswordHash, password) {
		return nil, ErrUnauthorized
	}

	userCopy := *u
	return &userCopy, nil
}

// AuthenticateAdmin 兼容旧版管理员密码校验
func (sm *SessionManager) AuthenticateAdmin(username, password string) error {
	_, err := sm.AuthenticateUser(username, password)
	return err
}

// UpdateAdminPassword 验证旧密码后更新管理员密码（兼容方法）
func (sm *SessionManager) UpdateAdminPassword(username, oldPassword, newPassword string) error {
	sm.mu.RLock()
	key := NormalizeUsernameKey(username)
	userID, ok := sm.userKeys[key]
	sm.mu.RUnlock()

	if !ok {
		return ErrUnauthorized
	}
	return sm.UpdateUserPassword(userID, oldPassword, newPassword)
}

// UpdateUserPassword 验证旧密码后更新指定用户的密码，并使该用户其它旧 Session 失效
func (sm *SessionManager) UpdateUserPassword(userID, oldPassword, newPassword string) error {
	if strings.TrimSpace(newPassword) == "" {
		return errors.New("new password cannot be empty")
	}
	if len(newPassword) < 6 {
		return ErrPasswordTooShort
	}

	sm.mu.Lock()
	defer sm.mu.Unlock()

	u, ok := sm.users[userID]
	if !ok {
		return ErrUserNotFound
	}
	if !CheckPassword(u.PasswordHash, oldPassword) {
		return errors.New("current password is incorrect")
	}

	hash, err := HashPassword(newPassword)
	if err != nil {
		return err
	}

	now := time.Now().UTC()
	updated := *u
	updated.PasswordHash = hash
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

	// 清理该用户除当前操作外的所有旧 Session（由 SessionVersion 保证）
	for hash, sess := range sm.sessions {
		if sess.UserID == userID {
			delete(sm.sessions, hash)
		}
	}

	return sm.saveLocked()
}

// ResetUserPassword 管理员重置他人密码，并递增 SessionVersion 吊销其全部会话
func (sm *SessionManager) ResetUserPassword(userID, newPassword string) error {
	if len(newPassword) < 6 {
		return ErrPasswordTooShort
	}

	sm.mu.Lock()
	defer sm.mu.Unlock()

	u, ok := sm.users[userID]
	if !ok {
		return ErrUserNotFound
	}

	hash, err := HashPassword(newPassword)
	if err != nil {
		return err
	}

	now := time.Now().UTC()
	updated := *u
	updated.PasswordHash = hash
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
