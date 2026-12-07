package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var (
	// ErrUnauthorized 表示鉴权失败或凭据无效
	ErrUnauthorized = errors.New("unauthorized")
	// ErrSessionExpired 表示会话已过期或已被吊销
	ErrSessionExpired = errors.New("session expired")
	// ErrAdminAlreadyExists 表示已存在用户，禁止 Bootstrap 初始化覆盖
	ErrAdminAlreadyExists = errors.New("admin user already exists")
)

const (
	// SessionDurationRememberMe 勾选“记住我”时的会话有效期（7天）
	SessionDurationRememberMe = 7 * 24 * time.Hour
	// SessionDurationDefault 默认会话有效期（24小时）
	SessionDurationDefault = 24 * time.Hour
)

// AdminUser 为向后兼容旧测试及旧数据反序列化保留的结构
type AdminUser struct {
	Username     string    `json:"username"`
	PasswordHash string    `json:"password_hash"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// Session 保存用户会话的哈希、所属用户与版本状态
type Session struct {
	TokenHash        string    `json:"token_hash"`
	UserID           string    `json:"user_id"`
	Username         string    `json:"username,omitempty"`
	Role             string    `json:"role,omitempty"`
	IssuedSessionVer uint64    `json:"issued_session_ver"`
	CreatedAt        time.Time `json:"created_at"`
	LastSeenAt       time.Time `json:"last_seen_at,omitempty"`
	ExpiresAt        time.Time `json:"expires_at"`
	RememberMe       bool      `json:"remember_me"`
}

// UserPersistenceBackend 抽象外部数据库对用户的写删持久化。
type UserPersistenceBackend interface {
	SaveUser(user *User) error
	DeleteUser(id string) error
}

// SessionManager 线程安全地管理多用户账户、会话生命周期、SessionVersion 失效与原子持久化
type SessionManager struct {
	mu            sync.RWMutex
	storePath     string
	schemaVersion int
	users         map[string]*User    // key: user_id
	userKeys      map[string]string   // key: username_key -> user_id
	sessions      map[string]*Session // key: token_hash
	userBackend   UserPersistenceBackend
}

// SetUserBackend 绑定外部用户持久化后端（如 MySQLStore）。
func (sm *SessionManager) SetUserBackend(backend UserPersistenceBackend) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	sm.userBackend = backend
}

// ReplaceUsers 用外部存储加载的用户全集替换内存用户状态并同步到本地镜像，不触发后端回写。
func (sm *SessionManager) ReplaceUsers(users []*User) error {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	nextUsers := make(map[string]*User, len(users))
	nextUserKeys := make(map[string]string, len(users))
	for _, u := range users {
		if u == nil || u.ID == "" {
			continue
		}
		cp := cloneUser(u)
		if cp.UsernameKey == "" {
			cp.UsernameKey = NormalizeUsernameKey(cp.Username)
		}
		nextUsers[cp.ID] = cp
		nextUserKeys[cp.UsernameKey] = cp.ID
	}
	sm.users = nextUsers
	sm.userKeys = nextUserKeys
	for tokenHash, sess := range sm.sessions {
		if _, exists := sm.users[sess.UserID]; !exists {
			delete(sm.sessions, tokenHash)
		}
	}
	return sm.saveLocked()
}

// NewSessionManager 初始化会话管理器；若提供 storePath 则自动加载已有状态并支持向后兼容平滑迁移
func NewSessionManager(storePath string) (*SessionManager, error) {
	sm := &SessionManager{
		storePath:     storePath,
		schemaVersion: CurrentSchemaVersion,
		users:         make(map[string]*User),
		userKeys:      make(map[string]string),
		sessions:      make(map[string]*Session),
	}
	if storePath == "" {
		return sm, nil
	}

	b, err := os.ReadFile(storePath)
	if errors.Is(err, os.ErrNotExist) {
		return sm, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read auth store: %w", err)
	}

	migratedData, migrated, err := MigrateAuthStoreData(b, storePath)
	if err != nil {
		return nil, fmt.Errorf("migrate auth store: %w", err)
	}

	sm.schemaVersion = migratedData.SchemaVersion
	sm.users = migratedData.Users
	sm.sessions = migratedData.Sessions

	// 建立 username_key -> user_id 索引
	for _, u := range sm.users {
		if u.UsernameKey == "" {
			u.UsernameKey = NormalizeUsernameKey(u.Username)
		}
		sm.userKeys[u.UsernameKey] = u.ID
	}

	sm.cleanExpiredLocked()
	if migrated {
		_ = sm.saveLocked()
	}
	return sm, nil
}

// HasAdmin 判断是否已配置至少一个活跃的管理员/Owner 账号
func (sm *SessionManager) HasAdmin() bool {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	for _, u := range sm.users {
		if u.Status == UserStatusActive && (u.Role == RoleOwner || u.Role == RoleAdmin) {
			return true
		}
	}
	return false
}

// GetAdminUsername 获取当前首个配置的活跃管理员/Owner 用户名
func (sm *SessionManager) GetAdminUsername() string {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	for _, u := range sm.users {
		if u.Status == UserStatusActive && u.Role == RoleOwner {
			return u.Username
		}
	}
	for _, u := range sm.users {
		if u.Status == UserStatusActive && u.Role == RoleAdmin {
			return u.Username
		}
	}
	return ""
}

// InitAdminBootstrap 仅在系统首次初始化且不存在任何用户时设置首个 Owner 账号
func (sm *SessionManager) InitAdminBootstrap(username, password string) (bool, error) {
	if strings.TrimSpace(username) == "" || strings.TrimSpace(password) == "" {
		return false, errors.New("username and password cannot be empty")
	}

	sm.mu.Lock()
	defer sm.mu.Unlock()

	// 若已存在任何用户，绝对不自动覆盖已有密码
	if len(sm.users) > 0 {
		return false, nil
	}

	if err := ValidateUsernameFormat(username); err != nil {
		return false, err
	}
	if len(password) < 6 {
		return false, ErrPasswordTooShort
	}

	hash, err := HashPassword(password)
	if err != nil {
		return false, err
	}

	now := time.Now().UTC()
	userID := GenerateUserID()
	key := NormalizeUsernameKey(username)

	owner := &User{
		ID:             userID,
		Username:       strings.TrimSpace(username),
		UsernameKey:    key,
		PasswordHash:   hash,
		Role:           RoleOwner,
		Status:         UserStatusActive,
		SessionVersion: 1,
		CreatedBy:      "bootstrap",
		CreatedAt:      now,
		UpdatedAt:      now,
		Revision:       1,
	}

	if sm.userBackend != nil {
		ownerCopy := *owner
		if err := sm.userBackend.SaveUser(&ownerCopy); err != nil {
			return false, err
		}
	}

	sm.users[userID] = owner
	sm.userKeys[key] = userID

	if err := sm.saveLocked(); err != nil {
		delete(sm.users, userID)
		delete(sm.userKeys, key)
		return false, err
	}
	return true, nil
}

// CreateUserSession 为指定用户创建新 Session，返回明文 Session Token 与 Session 元数据
func (sm *SessionManager) CreateUserSession(userID string, rememberMe bool) (string, *Session, error) {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	u, ok := sm.users[userID]
	if !ok || u.Status != UserStatusActive {
		return "", nil, ErrUnauthorized
	}

	rawToken, err := GenerateSecureToken("agt_sess_", 32)
	if err != nil {
		return "", nil, err
	}
	tokenHash := HashToken(rawToken)

	duration := SessionDurationDefault
	if rememberMe {
		duration = SessionDurationRememberMe
	}

	now := time.Now().UTC()
	session := &Session{
		TokenHash:        tokenHash,
		UserID:           u.ID,
		Username:         u.Username,
		Role:             string(u.Role),
		IssuedSessionVer: u.SessionVersion,
		CreatedAt:        now,
		LastSeenAt:       now,
		ExpiresAt:        now.Add(duration),
		RememberMe:       rememberMe,
	}

	sm.cleanExpiredLocked()
	sm.sessions[tokenHash] = session
	previousLastLoginAt := u.LastLoginAt
	u.LastLoginAt = &now
	if err := sm.saveLocked(); err != nil {
		delete(sm.sessions, tokenHash)
		u.LastLoginAt = previousLastLoginAt
		return "", nil, err
	}

	return rawToken, session, nil
}

// CreateSession 兼容按用户名创建会话
func (sm *SessionManager) CreateSession(username, role string, rememberMe bool) (string, *Session, error) {
	sm.mu.RLock()
	key := NormalizeUsernameKey(username)
	userID, ok := sm.userKeys[key]
	sm.mu.RUnlock()

	if !ok {
		return "", nil, ErrUserNotFound
	}
	return sm.CreateUserSession(userID, rememberMe)
}

// ValidateSession 校验明文 Token 对应的会话合法性，并实时加载用户状态与 SessionVersion
func (sm *SessionManager) ValidateSession(rawToken string) (*Session, error) {
	if strings.TrimSpace(rawToken) == "" {
		return nil, ErrUnauthorized
	}
	tokenHash := HashToken(rawToken)

	sm.mu.Lock()
	defer sm.mu.Unlock()

	sess, ok := sm.sessions[tokenHash]
	if !ok {
		return nil, ErrUnauthorized
	}

	now := time.Now().UTC()
	if now.After(sess.ExpiresAt) {
		delete(sm.sessions, tokenHash)
		_ = sm.saveLocked()
		return nil, ErrSessionExpired
	}

	u, ok := sm.users[sess.UserID]
	if !ok || u.Status != UserStatusActive || sess.IssuedSessionVer != u.SessionVersion {
		delete(sm.sessions, tokenHash)
		_ = sm.saveLocked()
		return nil, ErrSessionExpired
	}

	sess.LastSeenAt = now
	sess.Username = u.Username
	sess.Role = string(u.Role)

	sessCopy := *sess
	return &sessCopy, nil
}

// RevokeSession 立即作废指定的 Session Token
func (sm *SessionManager) RevokeSession(rawToken string) error {
	if strings.TrimSpace(rawToken) == "" {
		return nil
	}
	tokenHash := HashToken(rawToken)

	sm.mu.Lock()
	defer sm.mu.Unlock()

	delete(sm.sessions, tokenHash)
	return sm.saveLocked()
}

// RevokeAllSessions 作废所有活跃会话
func (sm *SessionManager) RevokeAllSessions() error {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	sm.sessions = make(map[string]*Session)
	return sm.saveLocked()
}

// RevokeUserSessions 立即递增用户 SessionVersion 并作废该用户全部会话
func (sm *SessionManager) RevokeUserSessions(userID string) error {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	u, ok := sm.users[userID]
	if !ok {
		return ErrUserNotFound
	}

	u.SessionVersion++
	u.UpdatedAt = time.Now().UTC()

	for hash, sess := range sm.sessions {
		if sess.UserID == userID {
			delete(sm.sessions, hash)
		}
	}

	return sm.saveLocked()
}

func (sm *SessionManager) cleanExpiredLocked() {
	now := time.Now().UTC()
	for hash, sess := range sm.sessions {
		if now.After(sess.ExpiresAt) {
			delete(sm.sessions, hash)
		}
	}
}

func (sm *SessionManager) saveLocked() error {
	if sm.storePath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(sm.storePath), 0700); err != nil {
		return err
	}

	data := authStoreDataV2{
		SchemaVersion: sm.schemaVersion,
		Users:         sm.users,
		Sessions:      sm.sessions,
	}

	b, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}

	tmpPath := sm.storePath + ".tmp"
	if err := os.WriteFile(tmpPath, b, 0600); err != nil {
		return err
	}
	return os.Rename(tmpPath, sm.storePath)
}
