package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"homeagent/internal/auth"
)

const mysqlUsersBackfillMarkerFile = "mysql-users-backfill.migrated"

type mysqlUserSyncBackend interface {
	auth.UserPersistenceBackend
	ListUsers() ([]*auth.User, error)
}

type mysqlUsersBackfillMarker struct {
	SchemaVersion int       `json:"schema_version"`
	CompletedAt   time.Time `json:"completed_at"`
}

func isMySQLUsersBackfillCompleted(dataDir string) bool {
	markerData, err := os.ReadFile(filepath.Join(dataDir, mysqlUsersBackfillMarkerFile))
	if err != nil {
		return false
	}
	var marker mysqlUsersBackfillMarker
	if err := json.Unmarshal(markerData, &marker); err != nil {
		return false
	}
	return marker.SchemaVersion == 1
}

func markMySQLUsersBackfillCompleted(dataDir string) error {
	marker, err := json.Marshal(mysqlUsersBackfillMarker{
		SchemaVersion: 1,
		CompletedAt:   time.Now().UTC(),
	})
	if err != nil {
		return err
	}
	return atomicWritePrivateFile(filepath.Join(dataDir, mysqlUsersBackfillMarkerFile), marker)
}

// syncMySQLUsers 在首次启用 MySQL 用户持久化时将本地 auth.json 存量用户一次性回填至 MySQL，
// 之后以 MySQL 为权威数据源同步到本地镜像并绑定写回通道。
func syncMySQLUsers(dataDir string, sessionMgr *auth.SessionManager, backend mysqlUserSyncBackend, logger *slog.Logger) error {
	dbUsers, err := backend.ListUsers()
	if err != nil {
		return fmt.Errorf("load users from mysql: %w", err)
	}

	if !isMySQLUsersBackfillCompleted(dataDir) {
		localUsers := sessionMgr.ExportUsers()
		byID := make(map[string]*auth.User, len(dbUsers))
		byKey := make(map[string]*auth.User, len(dbUsers))
		for _, u := range dbUsers {
			if u == nil || u.ID == "" {
				continue
			}
			byID[u.ID] = u
			byKey[normalizedUserKey(u)] = u
		}

		backfilled := 0
		for _, local := range localUsers {
			if local == nil || local.ID == "" {
				continue
			}
			key := normalizedUserKey(local)
			dbByID, idExists := byID[local.ID]
			dbByKey, keyExists := byKey[key]

			shouldSave := false
			switch {
			case !idExists && !keyExists:
				shouldSave = true
			case idExists && local.UpdatedAt.After(dbByID.UpdatedAt) && (!keyExists || dbByKey.ID == local.ID):
				shouldSave = true
			}
			if !shouldSave {
				continue
			}

			cp := *local
			cp.UsernameKey = key
			if err := backend.SaveUser(&cp); err != nil {
				return fmt.Errorf("backfill user %s to mysql: %w", local.ID, err)
			}
			if idExists {
				oldKey := normalizedUserKey(dbByID)
				if oldKey != key {
					delete(byKey, oldKey)
				}
			}
			byID[cp.ID] = &cp
			byKey[key] = &cp
			backfilled++
		}

		dbUsers, err = backend.ListUsers()
		if err != nil {
			return fmt.Errorf("reload users from mysql: %w", err)
		}
		if err := markMySQLUsersBackfillCompleted(dataDir); err != nil {
			return fmt.Errorf("finalize mysql user backfill: %w", err)
		}
		if logger != nil {
			logger.Info("mysql_users_backfill_completed", "backfilled", backfilled, "total", len(dbUsers))
		}
	}

	if len(dbUsers) > 0 {
		if err := sessionMgr.ReplaceUsers(dbUsers); err != nil {
			return fmt.Errorf("sync users from mysql: %w", err)
		}
	}
	sessionMgr.SetUserBackend(backend)
	return nil
}

func normalizedUserKey(u *auth.User) string {
	if u.UsernameKey != "" {
		return u.UsernameKey
	}
	return auth.NormalizeUsernameKey(u.Username)
}
