package api

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"

	"homeagent/internal/auth"
	"homeagent/internal/device"
	"homeagent/internal/domainbinding"
)

const (
	sshConfigBeginMarker = "# BEGIN HOMEAGENT SSH CONFIG"
	sshConfigEndMarker   = "# END HOMEAGENT SSH CONFIG"
)

type sshConnectEndpoint struct {
	Kind        string `json:"kind"` // domain | ipv6 | ipv4 | hostname
	Label       string `json:"label"`
	Host        string `json:"host"`
	Command     string `json:"command"`
	Recommended bool   `json:"recommended"`
}

type deviceConnectInfoResponse struct {
	DeviceID    string               `json:"device_id"`
	DisplayName string               `json:"display_name"`
	HostAlias   string               `json:"host_alias"`
	SSHUser     string               `json:"ssh_user"`
	SSHPort     int                  `json:"ssh_port"`
	Online      bool                 `json:"online"`
	MAC         string               `json:"mac,omitempty"`
	CanWake     bool                 `json:"can_wake"`
	Recommended sshConnectEndpoint   `json:"recommended"`
	Endpoints   []sshConnectEndpoint `json:"endpoints"`
	SSHConfig   string               `json:"ssh_config"`
}

type exportSSHConfigHost struct {
	DeviceID  string `json:"device_id"`
	HostAlias string `json:"host_alias"`
	HostName  string `json:"host_name"`
	Kind      string `json:"kind"`
	User      string `json:"user"`
	Port      int    `json:"port"`
	Online    bool   `json:"online"`
}

type exportSSHConfigResponse struct {
	DeviceCount int                   `json:"device_count"`
	Config      string                `json:"config"`
	Hosts       []exportSSHConfigHost `json:"hosts"`
}

func (s *Server) deviceConnectInfo(w http.ResponseWriter, r *http.Request) {
	deviceID := r.PathValue("id")
	dev, err := s.Registry.Get(deviceID)
	if err != nil {
		statusError(w, err)
		return
	}
	info := s.buildDeviceConnectInfo(r.Context(), dev, sanitizeSSHHostAlias(preferredDeviceAlias(dev), dev.ID))
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) exportSSHConfig(w http.ResponseWriter, r *http.Request) {
	actor := auth.GetActorFromContext(r.Context())
	isOwner := actor == nil || actor.Role == auth.RoleOwner
	userID := ""
	if actor != nil {
		userID = actor.UserID
	}

	devices := s.Registry.FilterDevicesForUser(userID, isOwner)
	aliases := assignUniqueHostAliases(devices)

	hosts := make([]exportSSHConfigHost, 0, len(devices))
	blocks := make([]string, 0, len(devices))
	for _, dev := range devices {
		alias := aliases[dev.ID]
		info := s.buildDeviceConnectInfo(r.Context(), dev, alias)
		hosts = append(hosts, exportSSHConfigHost{
			DeviceID:  dev.ID,
			HostAlias: alias,
			HostName:  info.Recommended.Host,
			Kind:      info.Recommended.Kind,
			User:      info.SSHUser,
			Port:      info.SSHPort,
			Online:    info.Online,
		})
		blocks = append(blocks, renderSSHConfigBlock(alias, dev.ID, info.Recommended, info.SSHUser, info.SSHPort))
	}

	var sb strings.Builder
	sb.WriteString(sshConfigBeginMarker + "\n")
	if len(blocks) == 0 {
		sb.WriteString("# No accessible devices\n")
	} else {
		sb.WriteString(strings.Join(blocks, "\n"))
	}
	sb.WriteString(sshConfigEndMarker + "\n")
	configText := sb.String()

	if r.URL.Query().Get("format") == "text" || strings.Contains(r.Header.Get("Accept"), "text/plain") {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="homeagent_ssh_config"`)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(configText))
		return
	}

	writeJSON(w, http.StatusOK, exportSSHConfigResponse{
		DeviceCount: len(hosts),
		Config:      configText,
		Hosts:       hosts,
	})
}

func (s *Server) buildDeviceConnectInfo(ctx context.Context, dev device.Device, hostAlias string) deviceConnectInfoResponse {
	sshUser := strings.TrimSpace(dev.SSHUser)
	if sshUser == "" {
		sshUser = "root"
	}
	sshPort := dev.SSHPort
	if dev.SSHPortOverride > 0 {
		sshPort = dev.SSHPortOverride
	}
	if sshPort <= 0 {
		sshPort = 22
	}

	endpoints := s.collectConnectEndpoints(ctx, dev, sshUser, sshPort)
	recommended := endpoints[0]
	recommended.Recommended = true
	endpoints[0].Recommended = true

	displayName := strings.TrimSpace(dev.Hostname)
	if strings.TrimSpace(dev.Alias) != "" {
		displayName = strings.TrimSpace(dev.Alias)
	}
	if displayName == "" {
		displayName = dev.ID
	}

	online := s.Broker != nil && s.Broker.IsConnected(dev.ID)
	mac := strings.TrimSpace(dev.MAC)
	singleConfig := sshConfigBeginMarker + "\n" +
		renderSSHConfigBlock(hostAlias, dev.ID, recommended, sshUser, sshPort) +
		sshConfigEndMarker + "\n"

	return deviceConnectInfoResponse{
		DeviceID:    dev.ID,
		DisplayName: displayName,
		HostAlias:   hostAlias,
		SSHUser:     sshUser,
		SSHPort:     sshPort,
		Online:      online,
		MAC:         mac,
		CanWake:     mac != "",
		Recommended: recommended,
		Endpoints:   endpoints,
		SSHConfig:   singleConfig,
	}
}

func (s *Server) loadDeviceDomainBindingsMap(ctx context.Context) map[string][]domainbinding.Binding {
	if s.DomainBindings == nil {
		return nil
	}
	all, err := s.DomainBindings.List(ctx, domainbinding.SourceDevice, "")
	if err != nil {
		return nil
	}
	grouped := make(map[string][]domainbinding.Binding)
	for _, b := range all {
		grouped[b.SourceID] = append(grouped[b.SourceID], b)
	}
	return grouped
}

func (s *Server) populatePreferredSSH(ctx context.Context, dto *deviceDTO, preloaded []domainbinding.Binding) {
	if dto == nil {
		return
	}
	sshUser := strings.TrimSpace(dto.SSHUser)
	if sshUser == "" {
		sshUser = "root"
	}
	sshPort := dto.SSHPort
	if dto.SSHPortOverride > 0 {
		sshPort = dto.SSHPortOverride
	}
	if sshPort <= 0 {
		sshPort = 22
	}
	var endpoints []sshConnectEndpoint
	if preloaded != nil {
		endpoints = collectConnectEndpointsWithBindings(dto.Device, preloaded, sshUser, sshPort)
	} else {
		endpoints = s.collectConnectEndpoints(ctx, dto.Device, sshUser, sshPort)
	}
	if len(endpoints) == 0 {
		return
	}
	dto.PreferredSSHHost = endpoints[0].Host
	dto.PreferredSSHKind = endpoints[0].Kind
	dto.PreferredSSHCommand = endpoints[0].Command
}

func (s *Server) collectConnectEndpoints(ctx context.Context, dev device.Device, sshUser string, sshPort int) []sshConnectEndpoint {
	var bindings []domainbinding.Binding
	if s.DomainBindings != nil {
		if list, err := s.DomainBindings.List(ctx, domainbinding.SourceDevice, dev.ID); err == nil {
			bindings = list
		}
	}
	return collectConnectEndpointsWithBindings(dev, bindings, sshUser, sshPort)
}

func collectConnectEndpointsWithBindings(dev device.Device, bindings []domainbinding.Binding, sshUser string, sshPort int) []sshConnectEndpoint {
	endpoints := make([]sshConnectEndpoint, 0, 4)
	seen := make(map[string]bool)
	add := func(kind, label, host string) {
		h := strings.TrimSpace(host)
		if h == "" || seen[h] {
			return
		}
		seen[h] = true
		endpoints = append(endpoints, sshConnectEndpoint{
			Kind:    kind,
			Label:   label,
			Host:    h,
			Command: formatSSHCommand(sshUser, h, sshPort),
		})
	}

	// 1. Enabled, non-proxied domain bindings first
	if len(bindings) > 0 {
		sorted := append([]domainbinding.Binding(nil), bindings...)
		sort.SliceStable(sorted, func(i, j int) bool {
			if sorted[i].Proxied != sorted[j].Proxied {
				return !sorted[i].Proxied
			}
			return sorted[i].FQDN < sorted[j].FQDN
		})
		for _, b := range sorted {
			if b.ConfigState != domainbinding.ConfigEnabled || b.Proxied {
				continue
			}
			add("domain", "DDNS 域名", b.FQDN)
		}
	}

	// 2. Global unicast IPv6 addresses
	var ipv4List []string
	var ulaIPv6List []string
	for _, raw := range device.FilterAndSortAddresses(dev.Addresses) {
		addr, err := netip.ParseAddr(strings.TrimSpace(raw))
		if err != nil {
			continue
		}
		if addr.Is6() {
			if addr.IsLinkLocalUnicast() || addr.IsLoopback() || addr.IsMulticast() {
				continue
			}
			if addr.IsPrivate() {
				ulaIPv6List = append(ulaIPv6List, addr.String())
				continue
			}
			add("ipv6", "公网 IPv6", addr.String())
		} else if addr.Is4() {
			if addr.IsLoopback() || addr.IsLinkLocalUnicast() {
				continue
			}
			ipv4List = append(ipv4List, addr.String())
		}
	}

	// 3. IPv4 addresses (LAN / reachable IPv4)
	for _, ip4 := range ipv4List {
		add("ipv4", "内网 IPv4", ip4)
	}
	for _, ula := range ulaIPv6List {
		add("ipv6", "内网 IPv6", ula)
	}

	// 4. Fallback hostname or device ID
	if len(endpoints) == 0 {
		fallback := strings.TrimSpace(dev.Hostname)
		if fallback == "" {
			fallback = dev.ID
		}
		add("hostname", "主机名", fallback)
	}
	return endpoints
}

func formatSSHCommand(user, host string, port int) string {
	if port > 0 && port != 22 {
		return fmt.Sprintf("ssh -p %d %s@%s", port, user, host)
	}
	return fmt.Sprintf("ssh %s@%s", user, host)
}

func renderSSHConfigBlock(hostAlias, deviceID string, ep sshConnectEndpoint, user string, port int) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("# device_id: %s (%s)\n", deviceID, ep.Kind))
	sb.WriteString(fmt.Sprintf("Host %s\n", hostAlias))
	sb.WriteString(fmt.Sprintf("  HostName %s\n", ep.Host))
	sb.WriteString(fmt.Sprintf("  User %s\n", user))
	if port > 0 && port != 22 {
		sb.WriteString(fmt.Sprintf("  Port %s\n", strconv.Itoa(port)))
	}
	return sb.String()
}

func preferredDeviceAlias(dev device.Device) string {
	if s := strings.TrimSpace(dev.Alias); s != "" {
		return s
	}
	if s := strings.TrimSpace(dev.Hostname); s != "" {
		return s
	}
	return dev.ID
}

func sanitizeSSHHostAlias(raw, fallbackID string) string {
	var sb strings.Builder
	prevDash := false
	for _, r := range strings.TrimSpace(raw) {
		valid := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-'
		if valid {
			if r == '-' {
				if prevDash || sb.Len() == 0 {
					continue
				}
				prevDash = true
			} else {
				prevDash = false
			}
			sb.WriteRune(r)
		} else if !prevDash && sb.Len() > 0 {
			sb.WriteRune('-')
			prevDash = true
		}
	}
	res := strings.Trim(sb.String(), "-.")
	if res == "" {
		res = strings.Trim(sanitizeFallbackID(fallbackID), "-.")
	}
	if res == "" {
		return "homeagent-device"
	}
	return res
}

func sanitizeFallbackID(id string) string {
	var sb strings.Builder
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func assignUniqueHostAliases(devices []device.Device) map[string]string {
	result := make(map[string]string, len(devices))
	baseCount := make(map[string]int, len(devices))
	bases := make(map[string]string, len(devices))
	for _, d := range devices {
		base := sanitizeSSHHostAlias(preferredDeviceAlias(d), d.ID)
		bases[d.ID] = base
		baseCount[strings.ToLower(base)]++
	}
	used := make(map[string]bool, len(devices))
	for _, d := range devices {
		base := bases[d.ID]
		candidate := base
		if baseCount[strings.ToLower(base)] > 1 {
			suffix := sanitizeFallbackID(d.ID)
			if len(suffix) > 6 {
				suffix = suffix[:6]
			}
			if suffix != "" {
				candidate = base + "-" + suffix
			}
		}
		for i := 2; used[strings.ToLower(candidate)]; i++ {
			candidate = fmt.Sprintf("%s-%d", base, i)
		}
		used[strings.ToLower(candidate)] = true
		result[d.ID] = candidate
	}
	return result
}
