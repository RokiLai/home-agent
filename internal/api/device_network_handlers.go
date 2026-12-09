package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"os"
	"sort"
	"strings"
	"time"

	"homeagent/internal/auth"
	"homeagent/internal/devicestate"
	"homeagent/internal/networkaddr"
	"homeagent/internal/prefixstate"
)

type deviceNetworkStateReq struct {
	NetworkID     string                            `json:"network_id"`
	Revision      uint64                            `json:"revision"`
	ObservedAt    time.Time                         `json:"observed_at"`
	IPv6Addresses []networkaddr.ReportedIPv6Address `json:"ipv6_addresses"`
	MAC           string                            `json:"mac,omitempty"`
}

func (s *Server) putDeviceNetworkState(w http.ResponseWriter, r *http.Request) {
	s.networkStateMu.Lock()
	defer s.networkStateMu.Unlock()
	if s.DeviceStateService == nil {
		http.Error(w, "device state service not configured", http.StatusNotImplemented)
		return
	}
	devID := r.PathValue("id")
	if strings.TrimSpace(devID) == "" {
		http.Error(w, "missing device id", http.StatusBadRequest)
		return
	}
	defer r.Body.Close()
	var req deviceNetworkStateReq
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid JSON request: "+err.Error(), http.StatusBadRequest)
		return
	}
	if req.ObservedAt.IsZero() {
		req.ObservedAt = time.Now().UTC()
	}

	st, changed, err := s.DeviceStateService.UpdateReportedAddresses(
		devID, req.NetworkID, req.Revision, req.ObservedAt, req.IPv6Addresses,
	)
	if err != nil {
		var conflict *devicestate.RevisionConflictError
		if errors.As(err, &conflict) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":             string(conflict.Kind),
				"current_revision":  conflict.Current,
				"received_revision": conflict.Received,
			})
			return
		}
		if errors.Is(err, devicestate.ErrRevisionConflict) || errors.Is(err, devicestate.ErrRevisionContentMismatch) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if s.Registry != nil && strings.TrimSpace(req.MAC) != "" {
		if existing, err := s.Registry.Get(devID); err == nil {
			if existing.MAC != req.MAC {
				_, _ = s.Registry.UpdateMAC(devID, req.MAC)
			}
		}
	}

	if err := s.selectDeviceDesiredAddress(st); err != nil {
		http.Error(w, "calculate device address failed", http.StatusInternalServerError)
		return
	}
	if err := s.DeviceStateService.Save(*st); err != nil {
		http.Error(w, "save device address failed", http.StatusInternalServerError)
		return
	}

	if changed && s.DDNSService != nil {
		go func() {
			_ = s.DDNSService.ReconcileDevice(context.Background(), devID)
		}()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"accepted_revision": st.Revision,
		"changed":           changed,
		"sync_status":       st.SyncStatus,
		"desired_address":   st.DesiredAddress,
	})
}

// selectDeviceDesiredAddress adjudicates every accepted snapshot, including
// heartbeats that repair persisted desired addresses after a server restart.
func (s *Server) selectDeviceDesiredAddress(st *devicestate.DeviceIPv6State) error {
	now := time.Now().UTC()
	networkID := strings.TrimSpace(os.Getenv("HOMEAGENT_DDNS_NETWORK_ID"))
	if networkID == "" {
		networkID = "home"
	}
	ignoreRouterPrefix := false
	if s.Registry != nil && st.DeviceID != "" {
		if d, err := s.Registry.Get(st.DeviceID); err == nil {
			ignoreRouterPrefix = d.DDNSIgnoreRouterPrefix
		}
	}
	associated := false
	var candidates []netip.Addr
	if !ignoreRouterPrefix {
		associated = strings.TrimSpace(os.Getenv("HOMEAGENT_DDNS_ROUTER_ID")) != "" && st.NetworkID == networkID
		if s.PrefixStateService != nil {
			prefixState, err := s.PrefixStateService.GetByNetwork(st.NetworkID)
			if err != nil && !errors.Is(err, prefixstate.ErrNetworkNotFound) {
				return err
			}
			associated = associated || (prefixState != nil && prefixState.RouterDeviceID != "")
			if associated && prefixState != nil {
				prefixes, stale, err := s.PrefixStateService.GetActivePrefixes(st.NetworkID, now, 15*time.Minute)
				if err != nil {
					return err
				}
				if !stale {
					candidates = prefixstate.Intersect(networkaddr.NormalizeAndFilterCandidates(st.ReportedAddresses, now), prefixes)
				}
			}
		}
	}
	if !associated {
		for _, candidate := range networkaddr.NormalizeAndFilterCandidates(st.ReportedAddresses, now) {
			address, err := netip.ParseAddr(candidate.Address)
			if err == nil {
				candidates = append(candidates, address)
			}
		}
		sort.Slice(candidates, func(i, j int) bool { return candidates[i].Compare(candidates[j]) < 0 })
	}
	previous := st.DesiredAddress
	st.DesiredAddress = ""
	if address, ok := prefixstate.SelectAddress(candidates, previous); ok {
		st.DesiredAddress = address.String()
	}
	if previous != st.DesiredAddress {
		st.SyncStatus = devicestate.SyncStatusPending
		st.SyncUpdatedAt = now
	}
	return nil
}

func (s *Server) reconcileDeviceNetworkAfterPolicyChange(ctx context.Context, devID string) {
	if s.DeviceStateService != nil {
		s.networkStateMu.Lock()
		st, err := s.DeviceStateService.Get(devID)
		if err == nil && st != nil {
			if selErr := s.selectDeviceDesiredAddress(st); selErr == nil {
				_ = s.DeviceStateService.Save(*st)
			}
		}
		s.networkStateMu.Unlock()
		if err == nil && st != nil && s.DDNSService != nil {
			go func() {
				_ = s.DDNSService.ReconcileDevice(context.Background(), devID)
			}()
		}
	}
	if s.Health != nil {
		_, _ = s.Health.EvaluateDevice(ctx, devID)
	}
}

func (s *Server) getDeviceNetworkState(w http.ResponseWriter, r *http.Request) {
	if s.DeviceStateService == nil {
		http.Error(w, "device state service not configured", http.StatusNotImplemented)
		return
	}
	devID := r.PathValue("id")
	st, err := s.DeviceStateService.Get(devID)
	if err != nil {
		if errors.Is(err, devicestate.ErrDeviceNotFound) {
			http.Error(w, "device network state not found", http.StatusNotFound)
			return
		}
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) getDeviceIPv6Text(w http.ResponseWriter, r *http.Request) {
	if s.DeviceStateService == nil {
		http.Error(w, "device state service not configured", http.StatusNotImplemented)
		return
	}
	devID := r.PathValue("id")
	st, err := s.DeviceStateService.Get(devID)
	if err != nil {
		if errors.Is(err, devicestate.ErrDeviceNotFound) {
			http.Error(w, "device not found", http.StatusNotFound)
			return
		}
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	ip := strings.TrimSpace(st.DesiredAddress)

	if ip == "" {
		http.Error(w, "no valid IPv6 address found", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(ip + "\n"))
}

type routerPrefixesReq struct {
	NetworkID  string                           `json:"network_id"`
	Revision   uint64                           `json:"revision"`
	ObservedAt time.Time                        `json:"observed_at"`
	Prefixes   []prefixstate.ReportedIPv6Prefix `json:"prefixes"`
	MAC        string                           `json:"mac,omitempty"`
}

func (s *Server) putRouterPrefixes(w http.ResponseWriter, r *http.Request) {
	s.networkStateMu.Lock()
	defer s.networkStateMu.Unlock()
	if s.PrefixStateService == nil {
		http.Error(w, "prefix state service not configured", http.StatusNotImplemented)
		return
	}
	routerDevID := r.PathValue("id")
	if strings.TrimSpace(routerDevID) == "" {
		http.Error(w, "missing router device id", http.StatusBadRequest)
		return
	}
	defer r.Body.Close()
	var req routerPrefixesReq
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid JSON request: "+err.Error(), http.StatusBadRequest)
		return
	}
	if req.NetworkID == "" {
		http.Error(w, "network_id is required", http.StatusBadRequest)
		return
	}
	if req.ObservedAt.IsZero() {
		req.ObservedAt = time.Now().UTC()
	}

	st, changed, err := s.PrefixStateService.UpdateRouterPrefixes(
		routerDevID, req.NetworkID, req.Revision, req.ObservedAt, req.Prefixes,
	)
	if err != nil {
		var conflict *prefixstate.RevisionConflictError
		if errors.As(err, &conflict) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":             string(conflict.Kind),
				"current_revision":  conflict.Current,
				"received_revision": conflict.Received,
			})
			return
		}
		if errors.Is(err, prefixstate.ErrRevisionConflict) || errors.Is(err, prefixstate.ErrRevisionContentMismatch) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if s.Registry != nil && strings.TrimSpace(req.MAC) != "" {
		if existing, err := s.Registry.Get(routerDevID); err == nil {
			if existing.MAC != req.MAC {
				_, _ = s.Registry.UpdateMAC(routerDevID, req.MAC)
			}
		}
	}

	// Recalculate under the same lock as device reports so an older snapshot
	// cannot overwrite a newer report while the network prefixes change.
	if s.DeviceStateService != nil {
		allDevs, err := s.DeviceStateService.List()
		if err != nil {
			http.Error(w, "load device addresses failed", http.StatusInternalServerError)
			return
		}
		for _, dev := range allDevs {
			if dev.NetworkID != req.NetworkID {
				continue
			}
			if err := s.selectDeviceDesiredAddress(&dev); err != nil {
				http.Error(w, "calculate device address failed", http.StatusInternalServerError)
				return
			}
			if err := s.DeviceStateService.Save(dev); err != nil {
				http.Error(w, "save device address failed", http.StatusInternalServerError)
				return
			}
		}
	}

	if changed && s.DDNSService != nil {
		go func() {
			_ = s.DDNSService.ReconcileNetwork(context.Background(), req.NetworkID)
		}()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"accepted_revision": st.Revision,
		"changed":           changed,
	})
}

func (s *Server) getNetworkPrefixes(w http.ResponseWriter, r *http.Request) {
	if s.PrefixStateService == nil {
		http.Error(w, "prefix state service not configured", http.StatusNotImplemented)
		return
	}
	netID := r.PathValue("id")
	st, err := s.PrefixStateService.GetByNetwork(netID)
	if err != nil {
		if errors.Is(err, prefixstate.ErrNetworkNotFound) {
			http.Error(w, "network prefix state not found", http.StatusNotFound)
			return
		}
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	actor := auth.GetActorFromContext(r.Context())
	if actor != nil && actor.Role != auth.RoleOwner && s.Registry != nil {
		if st.RouterDeviceID != "" {
			if visible, exists := s.Registry.IsDeviceVisible(actor.UserID, st.RouterDeviceID); !visible || !exists {
				http.Error(w, "network prefix state not found", http.StatusNotFound)
				return
			}
		}
	}

	writeJSON(w, http.StatusOK, st)
}

// GitHub Credential Sync Handlers & Push helpers
