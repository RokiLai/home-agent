package main

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"homeagent/internal/domainbinding"
	"homeagent/internal/domainbinding/cloudflare"
	"homeagent/internal/domainbinding/router"
)

type config struct {
	Listen         string   `json:"listen"`
	TLSCert        string   `json:"tls_cert"`
	TLSKey         string   `json:"tls_key"`
	RouterToken    string   `json:"router_token"`
	CloudflareKey  string   `json:"cloudflare_token"`
	CloudflareZone string   `json:"cloudflare_zone_id"`
	Records        []string `json:"records"`
}

func main() {
	path := flag.String("config", "/etc/rokilai-ddns/router-provider.json", "private DDNS publisher configuration file")
	flag.Parse()
	if err := run(*path); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(path string) error {
	cfg, err := loadConfig(path)
	if err != nil {
		return err
	}
	provider, err := cloudflare.New(cloudflare.Config{
		APIToken: cfg.CloudflareKey, ZoneID: cfg.CloudflareZone, ManagedSuffix: domainbinding.ManagedSuffix,
	})
	if err != nil {
		return err
	}
	handler, err := router.NewHandler(cfg.RouterToken, cfg.Records, provider)
	if err != nil {
		return err
	}
	server := &http.Server{
		Addr:              cfg.Listen,
		Handler:           handler,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      90 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	return server.ListenAndServeTLS(cfg.TLSCert, cfg.TLSKey)
}

func loadConfig(path string) (config, error) {
	var cfg config
	file, err := os.Open(path)
	if err != nil {
		return cfg, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return cfg, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return cfg, errors.New("router DNS configuration must be a private regular file")
	}
	decoder := json.NewDecoder(io.LimitReader(file, 64*1024))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&cfg) != nil || decoder.Decode(new(any)) != io.EOF {
		return cfg, errors.New("invalid router DNS publisher configuration")
	}
	ip, port, err := net.SplitHostPort(cfg.Listen)
	address := net.ParseIP(ip)
	if err != nil || address == nil || (!address.IsPrivate() && !address.IsLoopback()) || port == "" {
		return cfg, errors.New("router DNS publisher must listen on a private or loopback IP and port")
	}
	if strings.TrimSpace(cfg.TLSCert) == "" || strings.TrimSpace(cfg.TLSKey) == "" ||
		cfg.RouterToken == cfg.CloudflareKey {
		return cfg, errors.New("router DNS publisher requires TLS and separate authentication credentials")
	}
	return cfg, nil
}
