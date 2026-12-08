package api

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"strings"

	"homeagent/internal/daemon/upgrade"
	"homeagent/internal/device"
	"homeagent/internal/openwrtagent"
)

type deviceFactsReq struct {
	OpenWrt                 *device.OpenWrtAgent           `json:"openwrt,omitempty"`
	Hostname                string                         `json:"hostname"`
	MAC                     string                         `json:"mac,omitempty"`
	AgentVersion            string                         `json:"agent_version,omitempty"`
	OS                      string                         `json:"os"`
	Arch                    string                         `json:"arch"`
	SSHUser                 string                         `json:"ssh_user"`
	SSHPort                 int                            `json:"ssh_port"`
	Addresses               []string                       `json:"addresses"`
	ControlProtocols        *[]int                         `json:"control_protocols,omitempty"`
	UpgradeTransactionID    string                         `json:"upgrade_transaction_id,omitempty"`
	UpgradeFenceRevision    *uint64                        `json:"upgrade_fence_revision,omitempty"`
	UpgradeFenceToken       string                         `json:"upgrade_fence_token,omitempty"`
	UpgradeReleaseSequence  *uint64                        `json:"upgrade_release_sequence,omitempty"`
	ConfirmedManifestDigest string                         `json:"confirmed_manifest_digest,omitempty"`
	RunningBundleDigest     string                         `json:"running_bundle_digest,omitempty"`
	UpgradeSecurityMode     string                         `json:"upgrade_security_mode,omitempty"`
	CommandID               string                         `json:"command_id,omitempty"`
	Runtime                 *device.RuntimeFacts           `json:"runtime,omitempty"`
	HardwareIdentity        *device.HardwareIdentityReport `json:"hardware_identity,omitempty"`
}

// putDeviceFacts refreshes mutable host facts using the device's own credential.
func (s *Server) putDeviceFacts(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	var req deviceFactsReq
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid JSON request: "+err.Error(), http.StatusBadRequest)
		return
	}

	d, err := s.Registry.Get(r.PathValue("id"))
	if err != nil {
		statusError(w, err)
		return
	}
	d.Hostname = req.Hostname
	d.MAC = req.MAC
	d.AgentVersion = req.AgentVersion
	d.OS = req.OS
	d.Arch = req.Arch
	if req.OpenWrt != nil {
		if !openwrtagent.Matches(req.OpenWrt.PackageArch, req.OS, req.Arch) ||
			(req.OpenWrt.Kind != "go" && req.OpenWrt.Kind != "c") {
			http.Error(w, "invalid OpenWrt upgrade target", http.StatusBadRequest)
			return
		}
		d.OpenWrt = *req.OpenWrt
	}
	if req.SSHUser != "" {
		if strings.HasSuffix(req.SSHUser, "$") {
			if s.Log != nil {
				s.Log.Warn("rejected_machine_account_ssh_user", "device_id", d.ID, "ssh_user", req.SSHUser)
			}
		} else {
			if err := device.ValidateSSHUser(req.SSHUser); err != nil {
				http.Error(w, "invalid ssh_user", http.StatusBadRequest)
				return
			}
			d.SSHUser = req.SSHUser
		}
	}
	if req.SSHPort < 0 || req.SSHPort > 65535 {
		http.Error(w, "invalid ssh_port", http.StatusBadRequest)
		return
	}
	var reportedPort *int
	if req.SSHPort > 0 {
		d.SSHPort = req.SSHPort
		reportedPort = &req.SSHPort
	}
	d.Addresses = req.Addresses
	if req.ControlProtocols != nil {
		d.ControlProtocols = normalizeProtocols(*req.ControlProtocols)
	}
	if req.UpgradeTransactionID != "" {
		d.UpgradeTransactionID = req.UpgradeTransactionID
	}
	if req.UpgradeFenceRevision != nil {
		d.UpgradeFenceRevision = *req.UpgradeFenceRevision
	}
	if req.UpgradeReleaseSequence != nil {
		d.UpgradeReleaseSequence = *req.UpgradeReleaseSequence
	}
	if req.ConfirmedManifestDigest != "" {
		d.ConfirmedManifestDigest = req.ConfirmedManifestDigest
	}
	if req.RunningBundleDigest != "" {
		d.RunningBundleDigest = req.RunningBundleDigest
	}
	if req.UpgradeSecurityMode != "" {
		d.UpgradeSecurityMode = req.UpgradeSecurityMode
	}
	if req.Runtime != nil {
		rf := req.Runtime
		if rf.MemoryAvailableBytes > rf.MemoryTotalBytes {
			http.Error(w, "invalid runtime facts: memory available cannot exceed total", http.StatusBadRequest)
			return
		}
		if rf.DiskAvailableBytes > rf.DiskTotalBytes {
			http.Error(w, "invalid runtime facts: disk available cannot exceed total", http.StatusBadRequest)
			return
		}
		if rf.Load1 != nil {
			if math.IsNaN(*rf.Load1) || math.IsInf(*rf.Load1, 0) || *rf.Load1 < 0 {
				http.Error(w, "invalid runtime facts: load_1 must be non-negative finite number", http.StatusBadRequest)
				return
			}
		}
		if rf.UptimeSeconds < 0 {
			http.Error(w, "invalid runtime facts: uptime cannot be negative", http.StatusBadRequest)
			return
		}
		if rf.LogicalCPUCount < 0 {
			http.Error(w, "invalid runtime facts: cpu count cannot be negative", http.StatusBadRequest)
			return
		}
		d.RuntimeFacts = req.Runtime
	} else {
		// 当本次上报未附带 runtime 时，不能沿用旧值，必须置空
		d.RuntimeFacts = nil
	}
	if req.HardwareIdentity != nil {
		fingerprint, err := device.FingerprintHardwareIdentity(s.HardwareFingerprintKey, *req.HardwareIdentity)
		if err != nil {
			http.Error(w, "invalid hardware identity", http.StatusBadRequest)
			return
		}
		d.HardwareIdentity = fingerprint
	}

	saved, err := s.Registry.SaveWithSSHPortReport(d, reportedPort)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if s.Health != nil {
		go s.Health.EvaluateDevice(context.Background(), saved.ID)
	}
	if s.Log != nil {
		s.Log.Info("device_facts_updated", "device_id", saved.ID, "addresses", len(saved.Addresses), "mac", saved.MAC, "agent_version", saved.AgentVersion)
	}

	var conf *upgrade.UpgradeConfirmation
	if req.UpgradeFenceRevision != nil && req.UpgradeFenceToken != "" {
		tokenBytes, decErr := base64.RawURLEncoding.DecodeString(req.UpgradeFenceToken)
		if decErr == nil && len(tokenBytes) == 32 {
			fenceDigest := upgrade.ComputeFenceDigest(tokenBytes)
			factsDigest, _ := upgrade.ComputeFactsDigest(upgrade.FactsDigestParams{
				DeviceID:            saved.ID,
				CommandID:           req.CommandID,
				TransactionID:       saved.UpgradeTransactionID,
				TargetVersion:       saved.AgentVersion,
				UpgradeSecurityMode: saved.UpgradeSecurityMode,
				FenceRevision:       *req.UpgradeFenceRevision,
				ReleaseSequence:     saved.UpgradeReleaseSequence,
				FenceTokenDigest:    fenceDigest,
				ManifestDigest:      saved.ConfirmedManifestDigest,
				RunningBundleDigest: saved.RunningBundleDigest,
			})
			nonceBytes := make([]byte, 24)
			_, _ = rand.Read(nonceBytes)
			serverNonce := base64.RawURLEncoding.EncodeToString(nonceBytes)
			conf = &upgrade.UpgradeConfirmation{
				State:         "prepared",
				CommandID:     req.CommandID,
				FenceRevision: *req.UpgradeFenceRevision,
				FenceDigest:   fenceDigest,
				FactsDigest:   factsDigest,
				ServerNonce:   serverNonce,
			}
		}
	}

	if req.OpenWrt != nil && req.OpenWrt.Kind == "go" {
		s.continueOpenWrtBridge(r, saved)
	}
	dto := s.toDeviceDTO(saved)
	if conf != nil {
		respMap := make(map[string]any)
		b, _ := json.Marshal(dto)
		_ = json.Unmarshal(b, &respMap)
		respMap["upgrade_confirmation"] = conf
		writeJSON(w, http.StatusOK, respMap)
		return
	}

	writeJSON(w, http.StatusOK, dto)
}
