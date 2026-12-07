package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"homeagent/internal/alerting"
	"homeagent/internal/auth"
	"homeagent/internal/health"
)

func (s *Server) handleHealthSummary(w http.ResponseWriter, r *http.Request) {
	if s.Health == nil {
		http.Error(w, "health service unavailable", http.StatusServiceUnavailable)
		return
	}
	actor := auth.GetActorFromContext(r.Context())
	if actor != nil && actor.Role != auth.RoleOwner && s.Registry != nil {
		snaps, err := s.Health.ListSnapshots(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		visibleDevs := s.Registry.FilterDevicesForUser(actor.UserID, false)
		visibleMap := make(map[string]bool, len(visibleDevs))
		for _, d := range visibleDevs {
			visibleMap[d.ID] = true
		}
		var summary health.Summary
		for _, snap := range snaps {
			if !visibleMap[snap.DeviceID] {
				continue
			}
			summary.Total++
			switch snap.Status {
			case health.StatusHealthy:
				summary.Healthy++
			case health.StatusDegraded:
				summary.Degraded++
				summary.UnhealthyCount++
			case health.StatusOffline:
				summary.Offline++
				summary.UnhealthyCount++
			case health.StatusUnknown:
				summary.Unknown++
			}
		}
		writeJSON(w, http.StatusOK, summary)
		return
	}
	summary, err := s.Health.GetSummary(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func (s *Server) handleDeviceHealth(w http.ResponseWriter, r *http.Request) {
	if s.Health == nil {
		http.Error(w, "health service unavailable", http.StatusServiceUnavailable)
		return
	}
	id := r.PathValue("id")
	snap, err := s.Health.GetSnapshot(r.Context(), id)
	if err != nil {
		if evaluated, evalErr := s.Health.EvaluateDevice(r.Context(), id); evalErr == nil {
			writeJSON(w, http.StatusOK, evaluated)
			return
		}
		statusError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleDeviceHealthEvents(w http.ResponseWriter, r *http.Request) {
	if s.Health == nil {
		http.Error(w, "health service unavailable", http.StatusServiceUnavailable)
		return
	}
	id := r.PathValue("id")
	cursor := r.URL.Query().Get("cursor")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	events, nextCursor, err := s.Health.ListEvents(r.Context(), id, cursor, limit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"events":      events,
		"next_cursor": nextCursor,
	})
}

func (s *Server) handleListAlerts(w http.ResponseWriter, r *http.Request) {
	if s.Alerting == nil {
		http.Error(w, "alerting service unavailable", http.StatusServiceUnavailable)
		return
	}

	actor := auth.GetActorFromContext(r.Context())
	isOwner := actor == nil || actor.Role == auth.RoleOwner

	q := r.URL.Query()
	reqDevID := q.Get("device_id")
	if !isOwner && s.Registry != nil && reqDevID != "" {
		if visible, exists := s.Registry.IsDeviceVisible(actor.UserID, reqDevID); !visible || !exists {
			writeJSON(w, http.StatusOK, map[string]any{"alerts": []any{}, "next_cursor": ""})
			return
		}
	}

	limit, _ := strconv.Atoi(q.Get("limit"))
	filter := alerting.AlertFilter{
		DeviceID: reqDevID,
		State:    q.Get("state"),
		Severity: q.Get("severity"),
		Cursor:   q.Get("cursor"),
		Limit:    limit,
	}
	alerts, nextCursor, err := s.Alerting.ListAlerts(r.Context(), filter)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if !isOwner && s.Registry != nil {
		visibleDevs := s.Registry.FilterDevicesForUser(actor.UserID, false)
		visibleMap := make(map[string]bool)
		for _, d := range visibleDevs {
			visibleMap[d.ID] = true
		}
		var filtered []alerting.Alert
		for _, a := range alerts {
			if visibleMap[a.DeviceID] {
				filtered = append(filtered, a)
			}
		}
		alerts = filtered
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"alerts":      alerts,
		"next_cursor": nextCursor,
	})
}

func (s *Server) handleGetAlert(w http.ResponseWriter, r *http.Request) {
	if s.Alerting == nil {
		http.Error(w, "alerting service unavailable", http.StatusServiceUnavailable)
		return
	}
	id := r.PathValue("id")
	alert, err := s.Alerting.GetAlert(r.Context(), id)
	if err != nil {
		statusError(w, err)
		return
	}

	actor := auth.GetActorFromContext(r.Context())
	if actor != nil && actor.Role != auth.RoleOwner && s.Registry != nil {
		if visible, exists := s.Registry.IsDeviceVisible(actor.UserID, alert.DeviceID); !visible || !exists {
			http.Error(w, "alert not found", http.StatusNotFound)
			return
		}
	}

	writeJSON(w, http.StatusOK, alert)
}

func (s *Server) handleCreateSilence(w http.ResponseWriter, r *http.Request) {
	if s.Alerting == nil {
		http.Error(w, "alerting service unavailable", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		DeviceID   string    `json:"device_id"`
		ReasonCode string    `json:"reason_code"`
		StartsAt   time.Time `json:"starts_at"`
		EndsAt     time.Time `json:"ends_at"`
		Comment    string    `json:"comment"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON request: "+err.Error(), http.StatusBadRequest)
		return
	}

	actor := auth.GetActorFromContext(r.Context())
	actorName := "admin"
	if actor != nil {
		actorName = actor.Username
		if actor.Role != auth.RoleOwner {
			if req.DeviceID == "" {
				http.Error(w, `{"error":"forbidden","message":"Only owner can create global alert silences"}`, http.StatusForbidden)
				return
			}
			if s.Registry != nil {
				if visible, exists := s.Registry.IsDeviceVisible(actor.UserID, req.DeviceID); !visible || !exists {
					http.Error(w, "device not found", http.StatusNotFound)
					return
				}
				if !s.Registry.HasDevicePermission(actor.UserID, req.DeviceID, auth.PermAlertsManage) {
					http.Error(w, `{"error":"forbidden","message":"Insufficient permission to manage alert silences on this device"}`, http.StatusForbidden)
					return
				}
			}
		}
	}

	sil := alerting.Silence{
		DeviceID:   req.DeviceID,
		ReasonCode: req.ReasonCode,
		StartsAt:   req.StartsAt,
		EndsAt:     req.EndsAt,
		CreatedBy:  actorName,
		Comment:    req.Comment,
	}
	created, err := s.Alerting.CreateSilence(r.Context(), sil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleDeleteSilence(w http.ResponseWriter, r *http.Request) {
	if s.Alerting == nil {
		http.Error(w, "alerting service unavailable", http.StatusServiceUnavailable)
		return
	}
	id := r.PathValue("id")
	actor := auth.GetActorFromContext(r.Context())
	if actor != nil && actor.Role != auth.RoleOwner {
		silences, err := s.Alerting.ListSilences(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		var target *alerting.Silence
		for i := range silences {
			if silences[i].ID == id {
				target = &silences[i]
				break
			}
		}
		if target == nil {
			http.Error(w, "silence not found", http.StatusNotFound)
			return
		}
		if target.DeviceID == "" {
			http.Error(w, `{"error":"forbidden","message":"Only owner can delete global alert silences"}`, http.StatusForbidden)
			return
		}
		if s.Registry != nil {
			if visible, exists := s.Registry.IsDeviceVisible(actor.UserID, target.DeviceID); !visible || !exists {
				http.Error(w, "silence not found", http.StatusNotFound)
				return
			}
			if !s.Registry.HasDevicePermission(actor.UserID, target.DeviceID, auth.PermAlertsManage) {
				http.Error(w, `{"error":"forbidden","message":"Insufficient permission to delete alert silence on this device"}`, http.StatusForbidden)
				return
			}
		}
	}
	if err := s.Alerting.DeleteSilence(r.Context(), id); err != nil {
		statusError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (s *Server) handleListSilences(w http.ResponseWriter, r *http.Request) {
	if s.Alerting == nil {
		http.Error(w, "alerting service unavailable", http.StatusServiceUnavailable)
		return
	}
	silences, err := s.Alerting.ListSilences(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	actor := auth.GetActorFromContext(r.Context())
	if actor != nil && actor.Role != auth.RoleOwner && s.Registry != nil {
		visibleDevs := s.Registry.FilterDevicesForUser(actor.UserID, false)
		visibleMap := make(map[string]bool, len(visibleDevs))
		for _, d := range visibleDevs {
			visibleMap[d.ID] = true
		}
		filtered := make([]alerting.Silence, 0, len(silences))
		for _, sil := range silences {
			if sil.DeviceID != "" && visibleMap[sil.DeviceID] {
				filtered = append(filtered, sil)
			}
		}
		silences = filtered
	}
	writeJSON(w, http.StatusOK, map[string]any{"silences": silences})
}

func (s *Server) handleListAlertDeliveries(w http.ResponseWriter, r *http.Request) {
	if s.Alerting == nil {
		http.Error(w, "alerting service unavailable", http.StatusServiceUnavailable)
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	filter := alerting.DeliveryFilter{
		AlertID:   q.Get("alert_id"),
		ChannelID: q.Get("channel_id"),
		Cursor:    q.Get("cursor"),
		Limit:     limit,
	}
	attempts, nextCursor, err := s.Alerting.ListDeliveryAttempts(r.Context(), filter)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deliveries":  attempts,
		"next_cursor": nextCursor,
	})
}

func (s *Server) handleTestAlertChannel(w http.ResponseWriter, r *http.Request) {
	if s.Alerting == nil {
		http.Error(w, "alerting service unavailable", http.StatusServiceUnavailable)
		return
	}

	actor := auth.GetActorFromContext(r.Context())
	if actor != nil && actor.Role != auth.RoleOwner {
		http.Error(w, `{"error":"forbidden","message":"Only instance owners can test global alert channels"}`, http.StatusForbidden)
		return
	}

	id := r.PathValue("id")
	res, err := s.Alerting.TestChannel(r.Context(), id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status_code":   res.StatusCode,
		"retryable":     res.Retryable,
		"error_code":    res.ErrorCode,
		"error_message": res.ErrorMessage,
	})
}
