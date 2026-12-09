package api

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"homeagent/internal/acl"
	"homeagent/internal/broker"
	"homeagent/internal/command"
	"homeagent/internal/device"
	"homeagent/internal/githubsync"
	"homeagent/internal/registry"
	"homeagent/internal/sshsync"
)

func (s *Server) deviceKeys(w http.ResponseWriter, r *http.Request) {
	deviceID := r.PathValue("id")
	payload, err := s.resolveDeviceKeySyncPayload(deviceID)
	if err != nil {
		statusError(w, err)
		return
	}
	writeJSON(w, 200, payload)
}

type syncPreviewKeyItem struct {
	DeviceID    string `json:"device_id"`
	Algorithm   string `json:"algorithm"`
	Fingerprint string `json:"fingerprint"`
	IsAdmin     bool   `json:"is_admin"`
}

type syncPreviewInvalidKey struct {
	DeviceID string `json:"device_id"`
	Reason   string `json:"reason"`
}

type deviceSyncPreviewResponse struct {
	DeviceID        string                  `json:"device_id"`
	Online          bool                    `json:"online"`
	SyncStatus      string                  `json:"sync_status,omitempty"`
	NeedsSync       bool                    `json:"needs_sync"`
	ExpectedVersion int64                   `json:"expected_version"`
	AppliedVersion  int64                   `json:"applied_version"`
	ExpectedHash    string                  `json:"expected_hash"`
	AppliedHash     string                  `json:"applied_hash,omitempty"`
	KeyCount        int                     `json:"key_count"`
	Keys            []syncPreviewKeyItem    `json:"keys"`
	InvalidKeys     []syncPreviewInvalidKey `json:"invalid_keys"`
}

func (s *Server) deviceSyncPreview(w http.ResponseWriter, r *http.Request) {
	deviceID := r.PathValue("id")
	dev, err := s.Registry.Get(deviceID)
	if err != nil {
		statusError(w, err)
		return
	}
	payload, err := s.resolveDeviceKeySyncPayload(deviceID)
	if err != nil {
		statusError(w, err)
		return
	}

	validKeys := make([]sshsync.Key, 0, len(payload.Keys))
	invalidKeys := make([]syncPreviewInvalidKey, 0)
	for _, k := range payload.Keys {
		if err := sshsync.ValidatePublicKey(k.PublicKey); err != nil {
			invalidKeys = append(invalidKeys, syncPreviewInvalidKey{
				DeviceID: k.DeviceID,
				Reason:   err.Error(),
			})
			continue
		}
		validKeys = append(validKeys, k)
	}

	plan, _, err := sshsync.PlanManagedBlock(nil, validKeys)
	if err != nil {
		http.Error(w, "build sync preview failed: "+err.Error(), http.StatusInternalServerError)
		return
	}

	items := make([]syncPreviewKeyItem, 0, len(plan.Added))
	for _, entry := range plan.Added {
		items = append(items, syncPreviewKeyItem{
			DeviceID:    entry.DeviceID,
			Algorithm:   entry.Algorithm,
			Fingerprint: formatPublicKeyFingerprint(entry.KeyBody),
			IsAdmin:     entry.DeviceID == "homeagent-admin",
		})
	}

	resp := deviceSyncPreviewResponse{
		DeviceID:        dev.ID,
		Online:          s.Broker != nil && s.Broker.IsConnected(dev.ID),
		SyncStatus:      dev.SyncStatus,
		NeedsSync:       payload.Hash != dev.AppliedHash,
		ExpectedVersion: payload.Version,
		AppliedVersion:  dev.AppliedVersion,
		ExpectedHash:    payload.Hash,
		AppliedHash:     dev.AppliedHash,
		KeyCount:        len(items),
		Keys:            items,
		InvalidKeys:     invalidKeys,
	}
	writeJSON(w, http.StatusOK, resp)
}

func formatPublicKeyFingerprint(keyBody string) string {
	decoded, err := base64.StdEncoding.DecodeString(keyBody)
	if err != nil || len(decoded) == 0 {
		return ""
	}
	sum := sha256.Sum256(decoded)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

func (s *Server) resolveDeviceKeySyncPayload(targetID string) (sshsync.KeySyncPayload, error) {
	_, err := s.Registry.Get(targetID)
	if err != nil {
		return sshsync.KeySyncPayload{}, err
	}

	return s.keySyncSnapshot().payload(targetID)
}

// keySyncSnapshot is scoped to one request or broadcast; policy changes are read
// again on the next batch, without a long-lived authorization cache.
type keySyncSnapshot struct {
	policy         acl.Policy
	all            []device.Device
	grants         []device.DeviceGrant
	targets        map[string]bool
	adminPublicKey string
	version        int64
}

func (s *Server) keySyncSnapshot() keySyncSnapshot {
	policy, _ := acl.Load(s.ACLPath)
	all := s.Registry.List()
	grants := s.Registry.AllGrants()
	targets := make(map[string]bool, len(all))
	for _, d := range all {
		targets[d.ID] = true
	}
	version := atomic.LoadInt64(&s.version)
	if version == 0 {
		version = 1
	}
	return keySyncSnapshot{policy: policy, all: all, grants: grants, targets: targets, adminPublicKey: s.AdminPublicKey, version: version}
}

func (snapshot keySyncSnapshot) payload(targetID string) (sshsync.KeySyncPayload, error) {
	if !snapshot.targets[targetID] {
		return sshsync.KeySyncPayload{}, registry.ErrNotFound
	}
	allowed := snapshot.policy.ResolveScoped(targetID, snapshot.all, snapshot.grants)

	var keys []sshsync.Key
	if snapshot.adminPublicKey != "" {
		keys = append(keys, sshsync.Key{DeviceID: "homeagent-admin", PublicKey: snapshot.adminPublicKey})
	}
	for _, d := range allowed {
		keys = append(keys, sshsync.Key{DeviceID: d.ID, PublicKey: d.PublicKey})
	}

	hash := sshsync.ComputeKeySetHash(keys)

	return sshsync.KeySyncPayload{
		Version: snapshot.version,
		Hash:    hash,
		Keys:    keys,
	}, nil
}

func (s *Server) pushKeySync(deviceID string) error {
	payload, err := s.resolveDeviceKeySyncPayload(deviceID)
	if err != nil {
		return err
	}
	newVersion := atomic.AddInt64(&s.version, 1)
	payload.Version = newVersion
	dataBytes, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	s.Broker.Publish(deviceID, broker.Event{
		Type: "key_sync",
		Data: string(dataBytes),
	})
	return nil
}

func (s *Server) broadcastKeySync() {
	newVersion := atomic.AddInt64(&s.version, 1)
	active := s.Broker.ActiveDevices()
	snapshot := s.keySyncSnapshot()
	for _, devID := range active {
		payload, err := snapshot.payload(devID)
		if err != nil {
			continue
		}
		payload.Version = newVersion
		dataBytes, err := json.Marshal(payload)
		if err != nil {
			continue
		}
		s.Broker.Publish(devID, broker.Event{
			Type: "key_sync",
			Data: string(dataBytes),
		})
	}
}

func (s *Server) githubDeviceCode(w http.ResponseWriter, r *http.Request) {
	if s.GitHubSyncService == nil {
		http.Error(w, "github sync service not configured", http.StatusNotImplemented)
		return
	}

	codeResp, err := s.GitHubSyncService.StartDeviceFlow(r.Context())
	if err != nil {
		http.Error(w, "failed to start device flow: "+err.Error(), http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, codeResp)
}

func (s *Server) githubStatus(w http.ResponseWriter, r *http.Request) {
	if s.GitHubSyncService == nil {
		writeJSON(w, http.StatusOK, githubsync.StatusResponse{Connected: false})
		return
	}

	all := s.Registry.List()
	totalEnabled := 0
	syncedDevices := 0
	for _, d := range all {
		if d.GitHubSyncEnabled {
			totalEnabled++
			if d.GitHubStatus == "synced" {
				syncedDevices++
			}
		}
	}

	st := s.GitHubSyncService.GetStatus(totalEnabled, syncedDevices)
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) githubDisconnect(w http.ResponseWriter, r *http.Request) {
	if s.GitHubSyncService == nil {
		http.Error(w, "github sync service not configured", http.StatusNotImplemented)
		return
	}

	deletedCount, err := s.GitHubSyncService.Disconnect(r.Context())
	if err != nil {
		http.Error(w, "disconnect error: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Update device states in registry
	for _, d := range s.Registry.List() {
		if d.GitHubSyncEnabled || d.GitHubStatus != "" {
			_ = s.Registry.UpdateGitHubStatus(d.ID, "revoked", 0, "")
		}
	}

	// Broadcast revocation to all connected agents
	s.broadcastGitHubRevoke("account_disconnected")

	writeJSON(w, http.StatusOK, map[string]any{
		"success":      true,
		"deleted_keys": deletedCount,
	})
}

func (s *Server) deviceRegisterGitHubSSHKey(w http.ResponseWriter, r *http.Request) {
	if s.GitHubSyncService == nil {
		http.Error(w, "github sync service not configured", http.StatusNotImplemented)
		return
	}
	devID := r.PathValue("id")
	d, err := s.Registry.Get(devID)
	if err != nil {
		statusError(w, err)
		return
	}

	if !d.GitHubSyncEnabled {
		http.Error(w, "github sync is not enabled for this device", http.StatusForbidden)
		return
	}

	defer r.Body.Close()
	var req githubsync.RegisterSSHKeyRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid JSON request: "+err.Error(), http.StatusBadRequest)
		return
	}

	if strings.TrimSpace(req.PublicKey) == "" {
		http.Error(w, "missing public_key", http.StatusBadRequest)
		return
	}

	keyID, err := s.GitHubSyncService.RegisterDeviceKey(r.Context(), devID, d.Hostname, req.PublicKey, req.Fingerprint)
	if err != nil {
		http.Error(w, "failed to register github key: "+err.Error(), http.StatusInternalServerError)
		return
	}

	_ = s.Registry.UpdateGitHubStatus(devID, "key_registered", keyID, req.Fingerprint)

	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "ok",
		"github_key_id": keyID,
	})
}

func (s *Server) pushGitHubSync(deviceID string) error {
	if s.GitHubSyncService == nil || !s.GitHubSyncService.IsConnected() || s.Broker == nil {
		return nil
	}
	payload, err := s.GitHubSyncService.ResolveSyncPayload()
	if err != nil {
		return err
	}
	if s.Commands != nil {
		_, err = s.dispatchSystemCommand(command.KindGitHubSync, deviceID, payload, map[string]any{"version": payload.Version, "hash": payload.Hash}, "", s.commandTimeout(command.KindGitHubSync, 2*time.Minute))
		return err
	}
	dataBytes, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	s.Broker.Publish(deviceID, broker.Event{Type: "github_credentials_sync", Data: string(dataBytes)})
	return nil
}

func (s *Server) pushGitHubRevoke(deviceID, reason string) {
	if s.Broker == nil {
		return
	}
	payload := githubsync.RevokePayload{
		Timestamp: time.Now().Unix(),
		Reason:    reason,
	}
	if s.Commands != nil {
		_, _ = s.dispatchSystemCommand(command.KindGitHubRevoke, deviceID, payload, map[string]any{"reason": reason}, "", s.commandTimeout(command.KindGitHubRevoke, 2*time.Minute))
		return
	}
	dataBytes, _ := json.Marshal(payload)
	s.Broker.Publish(deviceID, broker.Event{Type: "github_credentials_revoke", Data: string(dataBytes)})
}

func (s *Server) broadcastGitHubSync() {
	if s.GitHubSyncService == nil || !s.GitHubSyncService.IsConnected() || s.Broker == nil {
		return
	}
	for _, d := range s.Registry.List() {
		if d.GitHubSyncEnabled && s.Broker.IsConnected(d.ID) {
			_ = s.pushGitHubSync(d.ID)
		}
	}
}

func (s *Server) broadcastGitHubRevoke(reason string) {
	if s.Broker == nil {
		return
	}
	for _, d := range s.Registry.List() {
		if s.Broker.IsConnected(d.ID) {
			s.pushGitHubRevoke(d.ID, reason)
		}
	}
}

func (s *Server) githubAvatar(w http.ResponseWriter, r *http.Request) {
	if s.GitHubSyncService == nil {
		http.NotFound(w, r)
		return
	}

	data, ct, err := s.GitHubSyncService.GetAvatar(r.Context())
	if err != nil {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(data)
}
