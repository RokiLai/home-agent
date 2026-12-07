package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"homeagent/internal/wol"
)

// list 在终端以表格格式打印所有已注册设备的状态概览。
func list(c config) error {
	r, _, _, err := components(c)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tHOSTNAME\tALIAS\tMAC\tAGENT_VER\tADDRESS\tOS\tSTATUS\tVERSION\tHASH\tLAST_SEEN")
	for _, d := range r.List() {
		address := ""
		if len(d.Addresses) > 0 {
			address = d.Addresses[0]
		}
		alias := d.Alias
		if alias == "" {
			alias = "-"
		}
		mac := d.MAC
		if mac == "" {
			mac = "-"
		}
		status := d.SyncStatus
		if status == "" {
			status = "pending"
		}
		hashShort := d.AppliedHash
		if len(hashShort) > 8 {
			hashShort = hashShort[:8]
		} else if hashShort == "" {
			hashShort = "-"
		}
		versionStr := strconv.FormatInt(d.AppliedVersion, 10)
		if d.AppliedVersion == 0 {
			versionStr = "-"
		}
		lastSeen := "-"
		if !d.LastSeenAt.IsZero() {
			lastSeen = d.LastSeenAt.Format("2006-01-02 15:04:05")
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", d.ID, d.Hostname, alias, mac, address, d.OS, status, versionStr, hashShort, lastSeen)
	}
	return w.Flush()
}

// renameCommand 通过命令行修改指定设备的自定义别名。
func renameCommand(c config, args []string) error {
	if len(args) < 2 {
		return errors.New("usage: homeagent-server rename <device-id> <new-alias>")
	}
	devID := args[0]
	alias := args[1]
	r, _, _, err := components(c)
	if err != nil {
		return err
	}
	updated, err := r.UpdateAlias(devID, alias)
	if err != nil {
		return fmt.Errorf("rename device %s: %w", devID, err)
	}
	fmt.Printf("device %s renamed to %q\n", updated.ID, updated.Alias)
	return nil
}

// syncCommand 通过出站 SSH 管道对单个或全量设备执行公钥同步。
func syncCommand(c config, args []string) error {
	_, controller, _, err := components(c)
	if err != nil {
		return err
	}
	if len(args) > 1 {
		return errors.New("only one device ID may be specified")
	}
	if len(args) == 1 {
		result := controller.SyncDevice(context.Background(), args[0])
		if result.Error != "" {
			return errors.New(result.Error)
		}
		fmt.Println(result.DeviceID, result.Address, "OK")
		return nil
	}
	failed := false
	for _, result := range controller.SyncAll(context.Background()) {
		if result.Error != "" {
			failed = true
			fmt.Println(result.DeviceID, "FAILED", strconv.Quote(result.Error))
		} else {
			fmt.Println(result.DeviceID, result.Address, "OK")
		}
	}
	if failed {
		return errors.New("one or more devices failed")
	}
	return nil
}

// wakeCommand 向目标设备（按 ID、别名、主机名或 MAC 查询）发送网络唤醒（WOL）魔术包。
func wakeCommand(c config, args []string) error {
	targetMAC := strings.TrimSpace(c.mac)
	broadcast := strings.TrimSpace(c.broadcast)
	burstCount := c.burst
	if burstCount <= 0 {
		burstCount = 3
	}
	interval := c.interval
	if interval <= 0 {
		interval = 50 * time.Millisecond
	}
	port := c.port
	if port <= 0 {
		port = 9
	}

	targetName := ""
	var targetIPs []string

	if len(args) > 0 {
		targetQuery := strings.TrimSpace(args[0])
		r, _, _, err := components(c)
		if err != nil {
			return err
		}
		// Search device by ID first
		d, err := r.Get(targetQuery)
		if err != nil {
			// Search by Alias or Hostname (case-insensitive)
			found := false
			for _, dev := range r.List() {
				if strings.EqualFold(dev.Alias, targetQuery) || strings.EqualFold(dev.Hostname, targetQuery) || strings.EqualFold(dev.ID, targetQuery) {
					d = dev
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("device %q not found", targetQuery)
			}
		}

		targetName = d.Alias
		if targetName == "" {
			targetName = d.Hostname
		}
		if targetName == "" {
			targetName = d.ID
		}
		targetIPs = d.Addresses

		if targetMAC == "" {
			targetMAC = d.MAC
		}
	}

	if targetMAC == "" {
		return errors.New("target MAC address is required via device argument or --mac")
	}

	_, normMAC, err := wol.ParseAndValidateMAC(targetMAC)
	if err != nil {
		return fmt.Errorf("invalid MAC address %q: %w", targetMAC, err)
	}

	opts := &wol.Options{
		BurstCount:    burstCount,
		BurstInterval: interval,
		Port:          port,
		TargetIPs:     targetIPs,
	}
	if broadcast != "" {
		opts.BroadcastAddrs = []string{broadcast}
	}

	if err := wol.Wake(normMAC, opts); err != nil {
		return fmt.Errorf("wake %s (%s): %w", targetName, normMAC, err)
	}

	if targetName != "" {
		fmt.Printf("[OK] Sent WOL magic packet (%d bursts) to %s (%s)\n", burstCount, targetName, normMAC)
	} else {
		fmt.Printf("[OK] Sent WOL magic packet (%d bursts) to %s\n", burstCount, normMAC)
	}
	return nil
}

// ipv6Command 打印目标设备的第一个有效全球单播 IPv6 地址。
func ipv6Command(c config, args []string) error {
	if len(args) < 1 {
		return errors.New("device ID is required")
	}
	devID := args[0]
	r, _, _, err := components(c)
	if err != nil {
		return err
	}
	d, err := r.Get(devID)
	if err != nil {
		return fmt.Errorf("get device %s: %w", devID, err)
	}
	for _, raw := range d.Addresses {
		ip := net.ParseIP(raw)
		if ip != nil && ip.To4() == nil && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
			fmt.Println(ip.String())
			return nil
		}
	}
	return fmt.Errorf("no valid IPv6 found for device %s", devID)
}
