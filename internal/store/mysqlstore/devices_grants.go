package mysqlstore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"homeagent/internal/auth"
	"homeagent/internal/device"
	"homeagent/internal/store"
)

// ================= DeviceStore 实现 =================

func (s *MySQLStore) GetDevice(id string) (*device.Device, error) {
	query := `SELECT id, owner_user_id, hostname, alias, os, arch, ssh_user, ssh_port, ssh_port_reported, ssh_port_override, mac, public_key, addresses_json, agent_version, applied_hash, sync_status, created_at, updated_at FROM devices WHERE id = ? LIMIT 1`
	row := s.db.QueryRow(query, id)

	var d device.Device
	var addrJSON sql.NullString
	err := row.Scan(&d.ID, &d.OwnerUserID, &d.Hostname, &d.Alias, &d.OS, &d.Arch, &d.SSHUser, &d.SSHPort, &d.SSHPortReported, &d.SSHPortOverride, &d.MAC, &d.PublicKey, &addrJSON, &d.AgentVersion, &d.AppliedHash, &d.SyncStatus, &d.CreatedAt, &d.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	if err := device.NormalizeSSHPorts(&d); err != nil {
		return nil, err
	}
	if addrJSON.Valid && addrJSON.String != "" {
		_ = json.Unmarshal([]byte(addrJSON.String), &d.Addresses)
	}
	return &d, nil
}

func (s *MySQLStore) ListDevices() ([]*device.Device, error) {
	query := `SELECT id, owner_user_id, hostname, alias, os, arch, ssh_user, ssh_port, ssh_port_reported, ssh_port_override, mac, public_key, addresses_json, agent_version, applied_hash, sync_status, created_at, updated_at FROM devices ORDER BY created_at DESC, id DESC`
	rows, err := s.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []*device.Device
	for rows.Next() {
		var d device.Device
		var addrJSON sql.NullString
		if err := rows.Scan(&d.ID, &d.OwnerUserID, &d.Hostname, &d.Alias, &d.OS, &d.Arch, &d.SSHUser, &d.SSHPort, &d.SSHPortReported, &d.SSHPortOverride, &d.MAC, &d.PublicKey, &addrJSON, &d.AgentVersion, &d.AppliedHash, &d.SyncStatus, &d.CreatedAt, &d.UpdatedAt); err != nil {
			return nil, err
		}
		if err := device.NormalizeSSHPorts(&d); err != nil {
			return nil, err
		}
		if addrJSON.Valid && addrJSON.String != "" {
			_ = json.Unmarshal([]byte(addrJSON.String), &d.Addresses)
		}
		list = append(list, &d)
	}
	return list, nil
}

func (s *MySQLStore) SaveDevice(dev *device.Device) error {
	if err := device.NormalizeSSHPorts(dev); err != nil {
		return err
	}
	addrBytes, _ := json.Marshal(dev.Addresses)
	query := `INSERT INTO devices (id, owner_user_id, hostname, alias, os, arch, ssh_user, ssh_port, ssh_port_reported, ssh_port_override, mac, public_key, addresses_json, agent_version, applied_hash, sync_status, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE
		owner_user_id = VALUES(owner_user_id),
		hostname = VALUES(hostname),
		alias = VALUES(alias),
		os = VALUES(os),
		arch = VALUES(arch),
		ssh_user = VALUES(ssh_user),
		ssh_port = VALUES(ssh_port),
		ssh_port_reported = VALUES(ssh_port_reported),
		ssh_port_override = VALUES(ssh_port_override),
		mac = VALUES(mac),
		public_key = VALUES(public_key),
		addresses_json = VALUES(addresses_json),
		agent_version = VALUES(agent_version),
		applied_hash = VALUES(applied_hash),
		sync_status = VALUES(sync_status),
		updated_at = VALUES(updated_at)`

	if dev.CreatedAt.IsZero() {
		dev.CreatedAt = time.Now().UTC()
	}
	dev.UpdatedAt = time.Now().UTC()

	_, err := s.db.Exec(query, dev.ID, dev.OwnerUserID, dev.Hostname, dev.Alias, dev.OS, dev.Arch, dev.SSHUser, dev.SSHPort, dev.SSHPortReported, dev.SSHPortOverride, dev.MAC, dev.PublicKey, string(addrBytes), dev.AgentVersion, dev.AppliedHash, dev.SyncStatus, dev.CreatedAt, dev.UpdatedAt)
	return err
}

func (s *MySQLStore) DeleteDevice(id string) error {
	res, err := s.db.Exec(`DELETE FROM devices WHERE id = ?`, id)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *MySQLStore) DeleteDevicesByOwner(ownerUserID string) ([]string, error) {
	rows, err := s.db.Query(`SELECT id FROM devices WHERE owner_user_id = ?`, ownerUserID)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()

	if len(ids) > 0 {
		_, err = s.db.Exec(`DELETE FROM devices WHERE owner_user_id = ?`, ownerUserID)
		if err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// Grants
func (s *MySQLStore) ListGrants(deviceID string) ([]*device.DeviceGrant, error) {
	query := `SELECT device_id, user_id, level, granted_by, created_at, updated_at FROM device_grants WHERE device_id = ? ORDER BY created_at DESC, user_id DESC`
	rows, err := s.db.Query(query, deviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []*device.DeviceGrant
	for rows.Next() {
		var g device.DeviceGrant
		if err := rows.Scan(&g.DeviceID, &g.UserID, &g.Level, &g.GrantedBy, &g.CreatedAt, &g.UpdatedAt); err != nil {
			return nil, err
		}
		list = append(list, &g)
	}
	return list, nil
}

func (s *MySQLStore) GetGrant(deviceID, userID string) (*device.DeviceGrant, error) {
	query := `SELECT device_id, user_id, level, granted_by, created_at, updated_at FROM device_grants WHERE device_id = ? AND user_id = ? LIMIT 1`
	row := s.db.QueryRow(query, deviceID, userID)

	var g device.DeviceGrant
	if err := row.Scan(&g.DeviceID, &g.UserID, &g.Level, &g.GrantedBy, &g.CreatedAt, &g.UpdatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	return &g, nil
}

func (s *MySQLStore) SaveGrant(grant *device.DeviceGrant) error {
	query := `INSERT INTO device_grants (device_id, user_id, level, granted_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE
		level = VALUES(level),
		granted_by = VALUES(granted_by),
		updated_at = VALUES(updated_at)`

	if grant.CreatedAt.IsZero() {
		grant.CreatedAt = time.Now().UTC()
	}
	grant.UpdatedAt = time.Now().UTC()

	_, err := s.db.Exec(query, grant.DeviceID, grant.UserID, string(grant.Level), grant.GrantedBy, grant.CreatedAt, grant.UpdatedAt)
	return err
}

func (s *MySQLStore) DeleteGrant(deviceID, userID string) error {
	_, err := s.db.Exec(`DELETE FROM device_grants WHERE device_id = ? AND user_id = ?`, deviceID, userID)
	return err
}

func (s *MySQLStore) DeleteGrantsByDevice(deviceID string) error {
	_, err := s.db.Exec(`DELETE FROM device_grants WHERE device_id = ?`, deviceID)
	return err
}

func (s *MySQLStore) DeleteGrantsByUser(userID string) error {
	_, err := s.db.Exec(`DELETE FROM device_grants WHERE user_id = ?`, userID)
	return err
}

// ================= EnrollmentStore 实现 =================

func (s *MySQLStore) GetClaimToken(tokenHash string) (*auth.ClaimToken, error) {
	query := `SELECT token_hash, owner_user_id, created_by, description, ttl_seconds, max_uses, used_count, expires_at, created_at FROM claim_tokens WHERE token_hash = ? LIMIT 1`
	row := s.db.QueryRow(query, tokenHash)

	var tok auth.ClaimToken
	var desc sql.NullString
	var ttlSec, maxUses, usedCount int
	err := row.Scan(&tok.TokenHash, &tok.OwnerUserID, &tok.CreatedByUserID, &desc, &ttlSec, &maxUses, &usedCount, &tok.ExpiresAt, &tok.CreatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.ErrNotFound
		}
		return nil, err
	}
	tok.Description = desc.String
	tok.MaxUses = maxUses
	tok.RemainingUses = maxUses - usedCount
	if tok.RemainingUses < 0 {
		tok.RemainingUses = 0
	}
	return &tok, nil
}

func (s *MySQLStore) ListClaimTokens(ownerUserID string) ([]*auth.ClaimToken, error) {
	var query string
	var args []any
	if ownerUserID != "" {
		query = `SELECT token_hash, owner_user_id, created_by, description, ttl_seconds, max_uses, used_count, expires_at, created_at FROM claim_tokens WHERE owner_user_id = ? ORDER BY created_at DESC, token_hash DESC`
		args = append(args, ownerUserID)
	} else {
		query = `SELECT token_hash, owner_user_id, created_by, description, ttl_seconds, max_uses, used_count, expires_at, created_at FROM claim_tokens ORDER BY created_at DESC, token_hash DESC`
	}

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []*auth.ClaimToken
	for rows.Next() {
		var tok auth.ClaimToken
		var desc sql.NullString
		var ttlSec, maxUses, usedCount int
		if err := rows.Scan(&tok.TokenHash, &tok.OwnerUserID, &tok.CreatedByUserID, &desc, &ttlSec, &maxUses, &usedCount, &tok.ExpiresAt, &tok.CreatedAt); err != nil {
			return nil, err
		}
		tok.Description = desc.String
		tok.MaxUses = maxUses
		tok.RemainingUses = maxUses - usedCount
		if tok.RemainingUses < 0 {
			tok.RemainingUses = 0
		}
		list = append(list, &tok)
	}
	return list, nil
}

func (s *MySQLStore) SaveClaimToken(token *auth.ClaimToken) error {
	query := `INSERT INTO claim_tokens (token_hash, owner_user_id, created_by, description, ttl_seconds, max_uses, used_count, expires_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE
		description = VALUES(description),
		used_count = VALUES(used_count),
		expires_at = VALUES(expires_at)`

	usedCount := token.MaxUses - token.RemainingUses
	if usedCount < 0 {
		usedCount = 0
	}
	ttlSec := int(token.ExpiresAt.Sub(token.CreatedAt).Seconds())
	if ttlSec <= 0 {
		ttlSec = 900
	}

	_, err := s.db.Exec(query, token.TokenHash, token.OwnerUserID, token.CreatedByUserID, token.Description, ttlSec, token.MaxUses, usedCount, token.ExpiresAt, token.CreatedAt)
	return err
}

func (s *MySQLStore) DeleteClaimToken(tokenHash string) error {
	_, err := s.db.Exec(`DELETE FROM claim_tokens WHERE token_hash = ?`, tokenHash)
	return err
}

// ================= AuditStore 实现 =================

func (s *MySQLStore) Record(event auth.AuditEvent) error {
	query := `INSERT INTO audit_logs (actor_user_id, actor_role, action, resource_type, resource_id, client_ip, status, detail, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`

	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now().UTC()
	}

	_, err := s.db.Exec(query, event.ActorUserID, string(event.ActorRole), event.Action, event.ResourceType, event.ResourceID, event.ClientIP, event.Status, event.Detail, event.Timestamp)
	return err
}

func (s *MySQLStore) Recent(limit int) ([]auth.AuditEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	query := `SELECT actor_user_id, actor_role, action, resource_type, resource_id, client_ip, status, detail, created_at FROM audit_logs ORDER BY created_at DESC, id DESC LIMIT ?`
	rows, err := s.db.Query(query, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var events []auth.AuditEvent
	for rows.Next() {
		var e auth.AuditEvent
		var actorRole, action string
		var detail sql.NullString
		if err := rows.Scan(&e.ActorUserID, &actorRole, &action, &e.ResourceType, &e.ResourceID, &e.ClientIP, &e.Status, &detail, &e.Timestamp); err != nil {
			return nil, err
		}
		e.ActorRole = auth.Role(actorRole)
		e.Action = action
		e.Detail = detail.String
		events = append(events, e)
	}
	return events, nil
}

type mysqlAuditLoggerAdapter struct {
	store *MySQLStore
}

func (a *mysqlAuditLoggerAdapter) Record(event auth.AuditEvent) {
	_ = a.store.Record(event)
}

func (a *mysqlAuditLoggerAdapter) Recent(limit int) []auth.AuditEvent {
	res, err := a.store.Recent(limit)
	if err != nil {
		return []auth.AuditEvent{}
	}
	return res
}

// AsAuditLogger 将 MySQLStore 转换为 auth.AuditLogger 接口实现
func (s *MySQLStore) AsAuditLogger() auth.AuditLogger {
	return &mysqlAuditLoggerAdapter{store: s}
}
