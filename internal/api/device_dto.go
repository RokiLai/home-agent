package api

import (
	"context"

	"homeagent/internal/device"
	"homeagent/internal/health"
)

type deviceDTO struct {
	device.Device
	OwnerUsername       string                 `json:"owner_username,omitempty"`
	Connected           bool                   `json:"connected"`
	CanEditSSHPort      bool                   `json:"can_edit_ssh_port"`
	SSHPortReported     int                    `json:"ssh_port_reported"`
	SSHPortOverride     int                    `json:"ssh_port_override"`
	PreferredSSHHost    string                 `json:"preferred_ssh_host,omitempty"`
	PreferredSSHKind    string                 `json:"preferred_ssh_kind,omitempty"`
	PreferredSSHCommand string                 `json:"preferred_ssh_command,omitempty"`
	Health              *health.HealthSnapshot `json:"health,omitempty"`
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
	var ownerUsername string
	if s.SessionManager != nil && d.OwnerUserID != "" {
		if owner, err := s.SessionManager.GetUser(d.OwnerUserID); err == nil {
			ownerUsername = owner.Username
		}
	}
	dto := deviceDTO{
		Device:          d,
		OwnerUsername:   ownerUsername,
		SSHPortReported: d.SSHPortReported,
		SSHPortOverride: d.SSHPortOverride,
		Connected:       connected,
		Health:          snap,
	}
	s.populatePreferredSSH(context.Background(), &dto, nil)
	return dto
}
