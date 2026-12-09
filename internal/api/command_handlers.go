package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"homeagent/internal/auth"
	"homeagent/internal/broker"
	"homeagent/internal/command"
	"homeagent/internal/device"
	"homeagent/internal/upgradeplan"
)

func (s *Server) prepareCommand(r *http.Request, kind command.Kind, deviceID string, payload any, policy command.TimeoutPolicy) (command.Command, []byte, error) {
	wirePayload, err := json.Marshal(payload)
	if err != nil {
		return command.Command{}, nil, err
	}
	safe := wirePayload
	if kind == command.KindUpgrade {
		if p, ok := payload.(UpgradePayload); ok {
			safe, _ = json.Marshal(safeUpgradeRequest(p))
		}
	}
	c, created, err := s.Commands.Create(command.CreateRequest{Kind: kind, DeviceID: deviceID, RequestedBy: requestedActor(r), IdempotencyKey: r.Header.Get("Idempotency-Key"), Request: safe, TimeoutPolicy: policy, Protocol: 1})
	if err != nil {
		return command.Command{}, nil, err
	}
	if !created {
		return c, nil, nil
	}
	c, err = s.Commands.StartDispatch(c.ID)
	if err != nil {
		return command.Command{}, nil, err
	}
	var envelope map[string]any
	if err = json.Unmarshal(wirePayload, &envelope); err != nil {
		return command.Command{}, nil, err
	}
	envelope["command_id"] = c.ID
	envelope["protocol"] = 1
	ackMode := "legacy"
	if d, e := s.Registry.Get(deviceID); e == nil && supportsControlProtocol(d, 1) {
		ackMode = "two_phase"
	}
	envelope["ack_mode"] = ackMode
	wire, err := json.Marshal(envelope)
	return c, wire, err
}
func safeUpgradeRequest(payload UpgradePayload) map[string]any {
	cleanURL := payload.URL
	if parsed, err := url.Parse(payload.URL); err == nil {
		parsed.RawQuery = ""
		parsed.Fragment = ""
		parsed.User = nil
		cleanURL = parsed.String()
	}
	request := map[string]any{
		"target_version": payload.TargetVersion, "url": cleanURL,
		"sha256": payload.SHA256, "force": payload.Force,
	}
	if payload.OpenWrtPackageArch != "" {
		request["openwrt_package_arch"] = payload.OpenWrtPackageArch
	}
	if payload.OpenWrtBridge {
		request["openwrt_bridge"] = true
	}
	return request
}

func requestedActor(r *http.Request) command.Actor {
	if session := auth.GetSessionFromContext(r.Context()); session != nil {
		return command.Actor{Type: "admin", ID: session.Username, DisplayName: session.Username}
	}
	return command.Actor{Type: "admin", ID: "legacy-admin", DisplayName: "admin"}
}
func supportsControlProtocol(d device.Device, want int) bool {
	for _, v := range d.ControlProtocols {
		if v == want {
			return true
		}
	}
	return false
}
func (s *Server) commandTimeout(kind command.Kind, finish time.Duration) command.TimeoutPolicy {
	if configured, ok := s.CommandTimeouts[kind]; ok && configured.Accept > 0 && configured.Finish > 0 {
		return configured
	}
	return command.TimeoutPolicy{Accept: 15 * time.Second, Finish: finish}
}
func (s *Server) finishDispatch(c command.Command, listeners int) (command.Command, error) {
	if listeners == 0 {
		if !c.Kind.AllowsOfflineQueue() {
			return s.Commands.DispatchResult(c.ID, false)
		}
		return s.Commands.Requeue(c.ID)
	}
	if listeners > 0 && s.DeliveryRepo != nil {
		now := time.Now().UTC()
		deliveryID := s.nextDeliveryID(c.ID)
		d := command.Delivery{ID: deliveryID, CommandID: c.ID, DeviceID: c.DeviceID, Status: command.DeliveryPending}
		if err := s.DeliveryRepo.Create(d); err != nil {
			return c, err
		}
		stored, err := s.DeliveryRepo.Get(d.ID)
		if err != nil {
			return c, err
		}
		leased, err := stored.RenewLease(now, c.TimeoutPolicy.Accept)
		if err != nil {
			return c, err
		}
		if err := s.DeliveryRepo.Save(leased, stored.Revision); err != nil {
			return c, err
		}
		leased.Revision = stored.Revision + 1
		sent, err := leased.MarkSent(now, string(c.ID))
		if err != nil {
			return c, err
		}
		if err := s.DeliveryRepo.Save(sent, leased.Revision); err != nil {
			return c, err
		}
	}
	updated, err := s.Commands.DispatchResult(c.ID, listeners > 0)
	if err != nil {
		return updated, err
	}
	if listeners > 0 {
		if d, e := s.Registry.Get(c.DeviceID); e == nil && !supportsControlProtocol(d, 1) {
			return s.Commands.MarkLegacy(c.ID)
		}
	}
	return updated, nil
}

func (s *Server) nextDeliveryID(cmdID command.ID) string {
	for attempt := 1; attempt <= 1000; attempt++ {
		candidate := string(cmdID) + ":" + strconv.Itoa(attempt)
		if _, err := s.DeliveryRepo.Get(candidate); errors.Is(err, command.ErrNotFound) {
			return candidate
		}
	}
	return string(cmdID) + ":" + strconv.FormatInt(time.Now().UTC().UnixNano(), 10)
}
func commandHTTPError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	if errors.Is(err, command.ErrCommandInProgress) || errors.Is(err, command.ErrIdempotencyConflict) {
		status = http.StatusConflict
	}
	http.Error(w, err.Error(), status)
}

func (s *Server) listCommands(w http.ResponseWriter, r *http.Request) {
	if s.Commands == nil {
		http.Error(w, "command service unavailable", http.StatusServiceUnavailable)
		return
	}

	actor := auth.GetActorFromContext(r.Context())
	isOwner := actor == nil || actor.Role == auth.RoleOwner
	reqDevID := r.URL.Query().Get("device_id")

	if !isOwner && s.Registry != nil && reqDevID != "" {
		if visible, exists := s.Registry.IsDeviceVisible(actor.UserID, reqDevID); !visible || !exists {
			writeJSON(w, 200, command.Page{Commands: []command.Command{}})
			return
		}
	}

	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	p, err := s.Commands.List(command.Filter{DeviceID: reqDevID, Kind: command.Kind(r.URL.Query().Get("kind")), Status: command.Status(r.URL.Query().Get("status")), Limit: limit, Cursor: r.URL.Query().Get("cursor")})
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}

	if !isOwner && s.Registry != nil {
		visibleDevs := s.Registry.FilterDevicesForUser(actor.UserID, false)
		visibleMap := make(map[string]bool)
		for _, d := range visibleDevs {
			visibleMap[d.ID] = true
		}
		var filtered []command.Command
		for _, cmd := range p.Commands {
			if visibleMap[cmd.DeviceID] {
				cmd.Request = nil
				filtered = append(filtered, cmd)
			}
		}
		p.Commands = filtered
	} else {
		for i := range p.Commands {
			p.Commands[i].Request = nil
		}
	}

	writeJSON(w, 200, p)
}

func (s *Server) getCommand(w http.ResponseWriter, r *http.Request) {
	if s.Commands == nil {
		http.Error(w, "command service unavailable", http.StatusServiceUnavailable)
		return
	}
	c, err := s.Commands.Get(command.ID(r.PathValue("id")))
	if err != nil {
		http.Error(w, "command not found", 404)
		return
	}

	actor := auth.GetActorFromContext(r.Context())
	if actor != nil && actor.Role != auth.RoleOwner && s.Registry != nil {
		if visible, exists := s.Registry.IsDeviceVisible(actor.UserID, c.DeviceID); !visible || !exists {
			http.Error(w, "command not found", 404)
			return
		}
		if !s.Registry.HasDevicePermission(actor.UserID, c.DeviceID, auth.PermCommandsCancel) {
			http.Error(w, `{"error":"forbidden","message":"Insufficient permission to cancel command on this device"}`, http.StatusForbidden)
			return
		}
	}

	writeJSON(w, 200, c)
}

func (s *Server) cancelCommand(w http.ResponseWriter, r *http.Request) {
	if s.Commands == nil {
		http.Error(w, "command service unavailable", http.StatusServiceUnavailable)
		return
	}

	c, err := s.Commands.Get(command.ID(r.PathValue("id")))
	if err != nil {
		http.Error(w, "command not found", 404)
		return
	}

	actor := auth.GetActorFromContext(r.Context())
	if actor != nil && actor.Role != auth.RoleOwner && s.Registry != nil {
		if visible, exists := s.Registry.IsDeviceVisible(actor.UserID, c.DeviceID); !visible || !exists {
			http.Error(w, "command not found", 404)
			return
		}
		if !s.Registry.HasDevicePermission(actor.UserID, c.DeviceID, auth.PermCommandsCancel) {
			http.Error(w, `{"error":"forbidden","message":"Insufficient permission to cancel command on this device"}`, http.StatusForbidden)
			return
		}
	}

	cancelled, err := s.Commands.Cancel(c.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if cancelled.Kind == command.KindUpgrade {
		s.terminateActiveUpgradePlanForCommand(cancelled.DeviceID, cancelled.ID, upgradeplan.StageCanceled, "command_cancelled")
	}
	writeJSON(w, 200, cancelled)
}

func (s *Server) dispatchSystemCommand(kind command.Kind, deviceID string, wirePayload, safeRequest any, idempotencyKey string, policy command.TimeoutPolicy) (command.Command, error) {
	safe, err := json.Marshal(safeRequest)
	if err != nil {
		return command.Command{}, err
	}
	c, created, err := s.Commands.Create(command.CreateRequest{Kind: kind, DeviceID: deviceID, RequestedBy: command.Actor{Type: "system", ID: "homeagent-server"}, IdempotencyKey: idempotencyKey, Request: safe, TimeoutPolicy: policy, Protocol: 1})
	if err != nil {
		return command.Command{}, err
	}
	if !created {
		return c, nil
	}
	c, err = s.Commands.StartDispatch(c.ID)
	if err != nil {
		return command.Command{}, err
	}
	raw, err := json.Marshal(wirePayload)
	if err != nil {
		return command.Command{}, err
	}
	var envelope map[string]any
	if err = json.Unmarshal(raw, &envelope); err != nil {
		return command.Command{}, err
	}
	envelope["command_id"] = c.ID
	envelope["protocol"] = 1
	ackMode := "legacy"
	if d, e := s.Registry.Get(deviceID); e == nil && supportsControlProtocol(d, 1) {
		ackMode = "two_phase"
	}
	envelope["ack_mode"] = ackMode
	raw, err = json.Marshal(envelope)
	if err != nil {
		return command.Command{}, err
	}
	listeners := s.Broker.Publish(deviceID, broker.Event{Type: sseEventTypeForCommandKind(kind), Data: string(raw), ID: string(c.ID)})
	return s.finishDispatch(c, listeners)
}
