package mysqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"homeagent/internal/auth"
	"homeagent/internal/store"
)

// Config 定义 MySQL 连接池与配置
type Config struct {
	DSN             string        `json:"dsn" yaml:"dsn"`
	MaxOpenConns    int           `json:"max_open_conns" yaml:"max_open_conns"`
	MaxIdleConns    int           `json:"max_idle_conns" yaml:"max_idle_conns"`
	ConnMaxLifetime time.Duration `json:"conn_max_lifetime" yaml:"conn_max_lifetime"`
}

// MySQLStore 实现 store.UserStore, store.SessionStore, store.DeviceStore, store.AuditStore
type MySQLStore struct {
	db *sql.DB
}

// NewMySQLStore 创建 MySQL 存储实例并自动执行建表
func NewMySQLStore(cfg Config) (*MySQLStore, error) {
	if cfg.DSN == "" {
		return nil, errors.New("mysql: DSN cannot be empty")
	}

	db, err := sql.Open("mysql", cfg.DSN)
	if err != nil {
		return nil, fmt.Errorf("mysql open: %w", err)
	}

	maxOpen := cfg.MaxOpenConns
	if maxOpen <= 0 {
		maxOpen = 25
	}
	maxIdle := cfg.MaxIdleConns
	if maxIdle <= 0 {
		maxIdle = 5
	}
	maxLife := cfg.ConnMaxLifetime
	if maxLife <= 0 {
		maxLife = 5 * time.Minute
	}

	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(maxIdle)
	db.SetConnMaxLifetime(maxLife)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("mysql ping failed: %w", err)
	}

	if err := AutoMigrate(ctx, db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("mysql auto migrate failed: %w", err)
	}

	return &MySQLStore{db: db}, nil
}

// DB 返回底层 sql.DB 句柄
func (s *MySQLStore) DB() *sql.DB {
	return s.db
}

// Close 关闭数据库连接
func (s *MySQLStore) Close() error {
	return s.db.Close()
}

// ================= UserStore 实现 =================

func (s *MySQLStore) GetUser(id string) (*auth.User, error) {
	query := `SELECT id, username, username_key, password_hash, role, status, session_version, created_by, created_at, updated_at FROM users WHERE id = ? LIMIT 1`
	row := s.db.QueryRow(query, id)

	var u auth.User
	var createdBy sql.NullString
	err := row.Scan(&u.ID, &u.Username, &u.UsernameKey, &u.PasswordHash, &u.Role, &u.Status, &u.SessionVersion, &createdBy, &u.CreatedAt, &u.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	u.CreatedBy = createdBy.String
	return &u, nil
}

func (s *MySQLStore) GetUserByUsernameKey(key string) (*auth.User, error) {
	query := `SELECT id, username, username_key, password_hash, role, status, session_version, created_by, created_at, updated_at FROM users WHERE username_key = ? LIMIT 1`
	row := s.db.QueryRow(query, key)

	var u auth.User
	var createdBy sql.NullString
	err := row.Scan(&u.ID, &u.Username, &u.UsernameKey, &u.PasswordHash, &u.Role, &u.Status, &u.SessionVersion, &createdBy, &u.CreatedAt, &u.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	u.CreatedBy = createdBy.String
	return &u, nil
}

func (s *MySQLStore) ListUsers() ([]*auth.User, error) {
	query := `SELECT id, username, username_key, password_hash, role, status, session_version, created_by, created_at, updated_at FROM users ORDER BY created_at DESC, id DESC`
	rows, err := s.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []*auth.User
	for rows.Next() {
		var u auth.User
		var createdBy sql.NullString
		if err := rows.Scan(&u.ID, &u.Username, &u.UsernameKey, &u.PasswordHash, &u.Role, &u.Status, &u.SessionVersion, &createdBy, &u.CreatedAt, &u.UpdatedAt); err != nil {
			return nil, err
		}
		u.CreatedBy = createdBy.String
		list = append(list, &u)
	}
	return list, nil
}

func (s *MySQLStore) SaveUser(user *auth.User) error {
	if user.ID == "" {
		user.ID = auth.GenerateUserID()
	}
	if user.UsernameKey == "" {
		user.UsernameKey = auth.NormalizeUsernameKey(user.Username)
	}
	if user.CreatedAt.IsZero() {
		user.CreatedAt = time.Now().UTC()
	}
	user.UpdatedAt = time.Now().UTC()

	query := `INSERT INTO users (id, username, username_key, password_hash, role, status, session_version, created_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE
		username = VALUES(username),
		username_key = VALUES(username_key),
		password_hash = VALUES(password_hash),
		role = VALUES(role),
		status = VALUES(status),
		session_version = VALUES(session_version),
		created_by = VALUES(created_by),
		updated_at = VALUES(updated_at)`

	_, err := s.db.Exec(query, user.ID, user.Username, user.UsernameKey, user.PasswordHash, string(user.Role), string(user.Status), user.SessionVersion, user.CreatedBy, user.CreatedAt, user.UpdatedAt)
	if err != nil {
		if strings.Contains(err.Error(), "Duplicate entry") {
			return store.ErrConflict
		}
		return err
	}
	return nil
}

func (s *MySQLStore) DeleteUser(id string) error {
	res, err := s.db.Exec(`DELETE FROM users WHERE id = ?`, id)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *MySQLStore) CountActiveOwners() (int, error) {
	var count int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM users WHERE status = 'active' AND role = 'owner'`).Scan(&count)
	return count, err
}

// ================= SessionStore 实现 =================

func (s *MySQLStore) GetSession(tokenHash string) (*auth.Session, error) {
	query := `SELECT token_hash, user_id, username, role, issued_session_ver, expires_at, created_at, last_seen_at, remember_me FROM sessions WHERE token_hash = ? LIMIT 1`
	row := s.db.QueryRow(query, tokenHash)

	var sess auth.Session
	var remMe int
	err := row.Scan(&sess.TokenHash, &sess.UserID, &sess.Username, &sess.Role, &sess.IssuedSessionVer, &sess.ExpiresAt, &sess.CreatedAt, &sess.LastSeenAt, &remMe)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	sess.RememberMe = remMe == 1
	if time.Now().UTC().After(sess.ExpiresAt) {
		return nil, store.ErrNotFound
	}
	return &sess, nil
}

func (s *MySQLStore) SaveSession(session *auth.Session) error {
	query := `INSERT INTO sessions (token_hash, user_id, username, role, issued_session_ver, expires_at, created_at, last_seen_at, remember_me)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE
		expires_at = VALUES(expires_at),
		last_seen_at = VALUES(last_seen_at)`

	rem := 0
	if session.RememberMe {
		rem = 1
	}
	_, err := s.db.Exec(query, session.TokenHash, session.UserID, session.Username, session.Role, session.IssuedSessionVer, session.ExpiresAt, session.CreatedAt, session.LastSeenAt, rem)
	return err
}

func (s *MySQLStore) DeleteSession(tokenHash string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}

func (s *MySQLStore) DeleteSessionsByUser(userID string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE user_id = ?`, userID)
	return err
}

func (s *MySQLStore) CleanExpired() error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE expires_at < ?`, time.Now().UTC())
	return err
}
