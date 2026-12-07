package api

import (
	"net"
	"net/http"
	"strings"
)

func resolveServerHost(r *http.Request) string {
	if r == nil {
		lanIP := detectPrimaryLANIP()
		if lanIP != "" {
			return lanIP + ":8080"
		}
		return "127.0.0.1:8080"
	}
	host := r.Host
	if xfh := r.Header.Get("X-Forwarded-Host"); xfh != "" {
		host = strings.TrimSpace(strings.Split(xfh, ",")[0])
	}
	if host == "" {
		host = "127.0.0.1:8080"
	}

	hostname, port, err := net.SplitHostPort(host)
	if err != nil {
		hostname = host
		port = ""
	}

	// 如果请求 Host 为回环地址（127.0.0.1 / localhost / ::1），尝试替换为本机首选局域网 IP
	if hostname == "127.0.0.1" || hostname == "localhost" || hostname == "::1" || hostname == "" {
		lanIP := detectPrimaryLANIP()
		if lanIP != "" {
			if port != "" {
				return net.JoinHostPort(lanIP, port)
			}
			return lanIP
		}
	}

	return host
}

func detectPrimaryLANIP() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		name := strings.ToLower(iface.Name)
		// 忽略常见虚拟网卡
		if strings.HasPrefix(name, "utun") || strings.HasPrefix(name, "bridge") ||
			strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "veth") ||
			strings.HasPrefix(name, "tailscale") || strings.HasPrefix(name, "virbr") ||
			strings.HasPrefix(name, "cni") {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipNet.IP.To4()
			if ip != nil && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
				return ip.String()
			}
		}
	}
	return ""
}
