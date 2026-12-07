package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"homeagent/internal/auth"
	"homeagent/internal/broker"
	"homeagent/internal/command"
	"homeagent/internal/device"
	"homeagent/internal/health"
	"homeagent/internal/sshsync"
	"homeagent/internal/wol"
)

type deviceDTO struct {
	device.Device
	Connected       bool                   `json:"connected"`
	CanEditSSHPort  bool                   `json:"can_edit_ssh_port"`
	SSHPortReported int                    `json:"ssh_port_reported"`
	SSHPortOverride int                    `json:"ssh_port_override"`
	Health          *health.HealthSnapshot `json:"health,omitempty"`
}

func (s *Server) toDeviceDTO(d device.Device) deviceDTO {
	connected := false
	if s.Broker != nil {
		connected = s.Broker.IsConnected(d.ID)
	}
	var snap *health.HealthSnapshot
	if s.Health != nil {
		if sp, err := s.Health.GetSnapshot(context.Background(), d.ID); err == nil {
			snap = sp
		}
	}
	return deviceDTO{
		Device:          d,
		SSHPortReported: d.SSHPortReported,
		SSHPortOverride: d.SSHPortOverride,
		Connected:       connected,
		Health:          snap,
	}
}

func (s *Server) deviceDTOForRequest(r *http.Request, d device.Device) deviceDTO {
	dto := s.toDeviceDTO(d)
	actor := auth.GetActorFromContext(r.Context())
	if actor == nil {
		dto.CanEditSSHPort = s.SessionManager == nil
		return dto
	}
	dto.CanEditSSHPort = s.Authorizer.Authorize(auth.AuthorizationRequest{Actor: *actor, Permission: auth.PermDevicesUpdate, Resource: auth.DeviceResource(d.ID)}).Allowed
	return dto
}

func (s *Server) devices(w http.ResponseWriter, r *http.Request) {
	actor := auth.GetActorFromContext(r.Context())
	isOwner := actor == nil || actor.Role == auth.RoleOwner
	userID := ""
	if actor != nil {
		userID = actor.UserID
	}

	list := s.Registry.FilterDevicesForUser(userID, isOwner)
	dtos := make([]deviceDTO, 0, len(list))
	for _, d := range list {
		dtos = append(dtos, s.deviceDTOForRequest(r, d))
	}
	writeJSON(w, 200, map[string]any{"devices": dtos, "server_hash": s.serverKeySetHash(list)})
}

func (s *Server) serverKeySetHash(devices []device.Device) string {
	keys := make([]sshsync.Key, 0, len(devices)+1)
	if s.AdminPublicKey != "" {
		keys = append(keys, sshsync.Key{DeviceID: "homeagent-admin", PublicKey: s.AdminPublicKey})
	}
	for _, d := range devices {
		keys = append(keys, sshsync.Key{DeviceID: d.ID, PublicKey: d.PublicKey})
	}
	return sshsync.ComputeKeySetHash(keys)
}

func (s *Server) getDevice(w http.ResponseWriter, r *http.Request) {
	d, err := s.Registry.Get(r.PathValue("id"))
	if err != nil {
		statusError(w, err)
		return
	}
	writeJSON(w, 200, s.deviceDTOForRequest(r, d))
}

type updateDeviceReq struct {
	Alias             *string         `json:"alias,omitempty"`
	MAC               *string         `json:"mac,omitempty"`
	GitHubSyncEnabled *bool           `json:"github_sync_enabled,omitempty"`
	SSHPortOverride   json.RawMessage `json:"ssh_port_override,omitempty"`
}

func (s *Server) patchDevice(w http.ResponseWriter, r *http.Request) {
	devID := r.PathValue("id")
	defer r.Body.Close()
	var req updateDeviceReq
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid JSON request: "+err.Error(), 400)
		return
	}

	var port *int
	if len(req.SSHPortOverride) > 0 {
		var value int
		if string(req.SSHPortOverride) == "null" || json.Unmarshal(req.SSHPortOverride, &value) != nil || value < 0 || value > 65535 {
			http.Error(w, "invalid ssh_port_override", http.StatusBadRequest)
			return
		}
		port = &value
	}
	if req.MAC != nil && strings.TrimSpace(*req.MAC) != "" {
		if _, _, err := wol.ParseAndValidateMAC(*req.MAC); err != nil {
			http.Error(w, "invalid MAC address: "+err.Error(), 400)
			return
		}
	}

	if req.GitHubSyncEnabled != nil && s.SessionManager != nil {
		actor := auth.GetActorFromContext(r.Context())
		if actor == nil || !auth.RoleHasPermission(actor.Role, auth.PermGitHubManage) {
			writeJSON(w, http.StatusForbidden, map[string]string{
				"error":   "forbidden",
				"message": "GitHub sync management requires owner permission",
			})
			return
		}
	}

	updated, err := s.Registry.UpdateDeviceWithSSHPort(devID, req.Alias, req.MAC, req.GitHubSyncEnabled, port)
	if err != nil {
		statusError(w, err)
		return
	}
	if s.Log != nil {
		s.Log.Info("device_properties_updated", "device_id", devID, "alias", updated.Alias, "mac", updated.MAC, "github_sync_enabled", updated.GitHubSyncEnabled)
	}

	if req.GitHubSyncEnabled != nil {
		if *req.GitHubSyncEnabled {
			if s.GitHubSyncService != nil && s.GitHubSyncService.IsConnected() && s.Broker != nil {
				_ = s.pushGitHubSync(devID)
			}
		} else {
			if s.GitHubSyncService != nil {
				_ = s.GitHubSyncService.DeleteDeviceKey(r.Context(), devID)
				_ = s.Registry.UpdateGitHubStatus(devID, "disabled", 0, "")
			}
			if s.Broker != nil {
				s.pushGitHubRevoke(devID, "sync_disabled")
			}
		}
	}

	writeJSON(w, 200, s.deviceDTOForRequest(r, updated))
}

type wakeDeviceReq struct {
	Broadcast string `json:"broadcast,omitempty"`
}

func (s *Server) wakeDevice(w http.ResponseWriter, r *http.Request) {
	devID := r.PathValue("id")
	defer r.Body.Close()

	d, err := s.Registry.Get(devID)
	if err != nil {
		statusError(w, err)
		return
	}

	// 5-second rate limiting per device
	now := time.Now()
	if lastVal, ok := s.wakeRateLimit.Load(devID); ok {
		if lastTime, ok := lastVal.(time.Time); ok && now.Sub(lastTime) < 5*time.Second {
			http.Error(w, "rate limited: please wait before sending another wake packet", http.StatusTooManyRequests)
			return
		}
	}

	var req wakeDeviceReq
	if r.ContentLength > 0 {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			http.Error(w, "invalid JSON request: "+err.Error(), 400)
			return
		}
	}

	mac := strings.TrimSpace(d.MAC)
	if mac == "" {
		http.Error(w, "device has no MAC address configured", http.StatusBadRequest)
		return
	}

	var bcastAddrs []string
	if req.Broadcast != "" {
		cleanBcast := strings.TrimSpace(req.Broadcast)
		host := cleanBcast
		if strings.Contains(cleanBcast, ":") {
			var err error
			host, _, err = net.SplitHostPort(cleanBcast)
			if err != nil {
				http.Error(w, "invalid broadcast address format", http.StatusBadRequest)
				return
			}
		}
		ip := net.ParseIP(host)
		if ip == nil || ip.To4() == nil {
			http.Error(w, "invalid broadcast IPv4 address", http.StatusBadRequest)
			return
		}
		bcastAddrs = []string{cleanBcast}
	}

	opts := &wol.Options{
		BroadcastAddrs: bcastAddrs,
		TargetIPs:      d.Addresses,
		BurstCount:     3,
		BurstInterval:  50 * time.Millisecond,
		Port:           9,
	}

	if err := wol.Wake(mac, opts); err != nil {
		http.Error(w, "failed to send WOL packet: "+err.Error(), http.StatusInternalServerError)
		return
	}

	s.wakeRateLimit.Store(devID, now)

	if s.Log != nil {
		s.Log.Info("device_wake_sent", "device_id", d.ID, "hostname", d.Hostname, "alias", d.Alias, "mac", mac)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "ok",
		"message": fmt.Sprintf("WOL magic packet sent to %s", mac),
		"mac":     mac,
		"sent_at": now.UTC().Format(time.RFC3339),
	})
}

// ShutdownDeviceReq 定义关闭远程设备的请求参数。
type ShutdownDeviceReq struct {
	Reason       string `json:"reason,omitempty"`
	DelaySeconds int    `json:"delay_seconds,omitempty"`
	Force        bool   `json:"force,omitempty"`
}

func (s *Server) shutdownDevice(w http.ResponseWriter, r *http.Request) {
	devID := r.PathValue("id")
	d, err := s.Registry.Get(devID)
	if err != nil {
		statusError(w, err)
		return
	}

	var req ShutdownDeviceReq
	if r.Body != nil && r.ContentLength > 0 {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		_ = dec.Decode(&req)
	}

	if req.Reason == "" {
		req.Reason = "api_request"
	}

	// 检查 SSE 在线连接状态
	if s.Broker != nil && !s.Broker.IsConnected(devID) {
		http.Error(w, fmt.Sprintf("device %q is offline or not connected to control plane", devID), http.StatusBadRequest)
		return
	}

	listeners := 0
	var cmd command.Command
	if s.Broker != nil {
		payload := map[string]any{
			"reason":        req.Reason,
			"delay_seconds": req.DelaySeconds,
			"force":         req.Force,
		}
		var payloadBytes []byte
		if s.Commands != nil {
			cmd, payloadBytes, err = s.prepareCommand(r, command.KindShutdown, devID, payload, s.commandTimeout(command.KindShutdown, 30*time.Second))
			if err != nil {
				commandHTTPError(w, err)
				return
			}
		} else {
			payloadBytes, _ = json.Marshal(payload)
		}
		if payloadBytes != nil {
			listeners = s.Broker.Publish(devID, broker.Event{Type: "shutdown", Data: string(payloadBytes), ID: string(cmd.ID)})
			if s.Commands != nil {
				cmd, _ = s.finishDispatch(cmd, listeners)
			}
		}
	}

	if s.Log != nil {
		s.Log.Info("device_shutdown_dispatched",
			"device_id", d.ID,
			"hostname", d.Hostname,
			"alias", d.Alias,
			"reason", req.Reason,
			"listeners", listeners,
		)
	}

	response := map[string]any{
		"device_id": d.ID,
		"status":    "shutting_down",
		"listeners": listeners,
	}
	if cmd.ID != "" {
		response["command_id"] = cmd.ID
		response["legacy_status"] = response["status"]
		response["status"] = cmd.Status
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	var d device.Device
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		http.Error(w, "invalid JSON request", 400)
		return
	}
	d.DeviceTokenHash = ""
	d.GitHubSyncEnabled = false
	d.GitHubStatus = ""
	d.GitHubKeyID = 0
	d.GitHubFingerprint = ""
	d.GitHubUpdatedAt = time.Time{}
	d.SyncStatus = ""
	d.AppliedVersion = 0
	d.AppliedHash = ""
	d.SyncError = ""
	d.SyncUpdatedAt = time.Time{}
	d.UpgradeTransactionID = ""
	d.UpgradeFenceRevision = 0
	d.UpgradeReleaseSequence = 0
	d.ConfirmedManifestDigest = ""
	d.RunningBundleDigest = ""
	d.UpgradeSecurityMode = ""
	if actor := auth.GetActorFromContext(r.Context()); actor != nil {
		if actor.Role != auth.RoleOwner || strings.TrimSpace(d.OwnerUserID) == "" {
			d.OwnerUserID = actor.UserID
		}
	} else {
		d.OwnerUserID = ""
	}
	saved, err := s.Registry.Save(d)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if s.Log != nil {
		s.Log.Info("device_registered", "device_id", saved.ID, "hostname", saved.Hostname)
	}
	if s.Broker != nil {
		s.broadcastKeySync()
	}
	if s.Sync != nil {
		go s.Sync.SyncAll(context.Background())
	}
	writeJSON(w, 200, map[string]any{"success": true, "device_id": saved.ID})
}

func (s *Server) deleteDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.GitHubSyncService != nil {
		_ = s.GitHubSyncService.DeleteDeviceKey(r.Context(), id)
	}
	if err := s.Registry.Delete(id); err != nil {
		statusError(w, err)
		return
	}
	if s.Broker != nil {
		s.Broker.CloseClient(id)
		s.broadcastKeySync()
	}
	if s.Sync != nil {
		go s.Sync.SyncAll(context.Background())
	}
	w.WriteHeader(204)
}

func (s *Server) syncDevice(w http.ResponseWriter, r *http.Request) {
	devID := r.PathValue("id")
	if _, err := s.Registry.Get(devID); err != nil {
		statusError(w, err)
		return
	}
	var cmd command.Command
	if s.Broker != nil {
		payload, err := s.resolveDeviceKeySyncPayload(devID)
		if err != nil {
			statusError(w, err)
			return
		}
		payload.Version = atomic.AddInt64(&s.version, 1)
		dataBytes, _ := json.Marshal(payload)
		if s.Commands != nil {
			cmd, dataBytes, err = s.prepareCommand(r, command.KindSSHKeys, devID, payload, s.commandTimeout(command.KindSSHKeys, time.Minute))
			if err != nil {
				commandHTTPError(w, err)
				return
			}
		}
		if dataBytes != nil {
			listeners := s.Broker.Publish(devID, broker.Event{Type: "key_sync", Data: string(dataBytes), ID: string(cmd.ID)})
			if s.Commands != nil {
				cmd, _ = s.finishDispatch(cmd, listeners)
			}
		}
	}
	response := map[string]any{"device_id": devID, "status": "ok"}
	if cmd.ID != "" {
		response["command_id"] = cmd.ID
		response["legacy_status"] = response["status"]
		response["status"] = cmd.Status
	}
	writeJSON(w, 200, response)
}

func (s *Server) syncAll(w http.ResponseWriter, r *http.Request) {
	actor := auth.GetActorFromContext(r.Context())
	isOwner := actor == nil || actor.Role == auth.RoleOwner
	userID := ""
	if actor != nil {
		userID = actor.UserID
	}
	targetDevices := s.Registry.FilterDevicesForUser(userID, isOwner)
	if !isOwner && actor != nil {
		filtered := make([]device.Device, 0, len(targetDevices))
		for _, d := range targetDevices {
			if s.Registry.HasDevicePermission(actor.UserID, d.ID, auth.PermDevicesSync) {
				filtered = append(filtered, d)
			}
		}
		targetDevices = filtered
	}

	if s.Broker != nil && s.Commands != nil {
		commands := make([]command.Command, 0)
		version := atomic.AddInt64(&s.version, 1)
		snapshot := s.keySyncSnapshot()
		for _, d := range targetDevices {
			payload, err := snapshot.payload(d.ID)
			if err != nil {
				continue
			}
			payload.Version = version
			c, data, err := s.prepareCommand(r, command.KindSSHKeys, d.ID, payload, s.commandTimeout(command.KindSSHKeys, time.Minute))
			if err != nil {
				continue
			}
			if data != nil {
				listeners := s.Broker.Publish(d.ID, broker.Event{Type: "key_sync", Data: string(data), ID: string(c.ID)})
				c, _ = s.finishDispatch(c, listeners)
			}
			commands = append(commands, c)
		}
		writeJSON(w, 200, map[string]any{"results": []any{}, "commands": commands})
		return
	} else if s.Broker != nil {
		if isOwner {
			s.broadcastKeySync()
		} else {
			for _, d := range targetDevices {
				if s.Broker.IsConnected(d.ID) {
					_ = s.pushKeySync(d.ID)
				}
			}
		}
	}
	writeJSON(w, 200, map[string]any{"results": []any{}})
}
