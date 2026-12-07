package servernetwork

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"time"
)

// Reconcile 执行一次完整的地址探测、状态比对、DNS 写入与查证。
func (c *Coordinator) Reconcile(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	state, err := c.store.Load()
	if err != nil {
		c.logger.Error("failed_to_load_server_network_state", "error", err)
		return fmt.Errorf("load state: %w", err)
	}

	now := time.Now().UTC()

	// 若未启用，更新状态为 disabled 并保存
	if !c.cfg.Enabled {
		for _, rec := range c.cfg.Records {
			rs := state.Records[rec]
			if rs == nil {
				rs = &RecordState{Record: rec}
				state.Records[rec] = rs
			}
			rs.Status = StatusDisabled
			rs.UpdatedAt = now
		}
		_ = c.store.Save(state)
		return nil
	}

	// 找出当前已确认的首个有效地址作为探测基准
	var currentConfirmed netip.Addr
	for _, rec := range c.cfg.Records {
		if rs := state.Records[rec]; rs != nil && rs.ConfirmedAddress != "" {
			if ip, err := netip.ParseAddr(rs.ConfirmedAddress); err == nil && ip.IsValid() {
				currentConfirmed = ip
				break
			}
		}
	}

	// 自动解析默认路由接口并探测稳定公网 IPv6。
	detection, collectErr := c.collector.Detect(ctx, currentConfirmed)
	if collectErr != nil {
		c.logger.Warn("server_ipv6_collect_failed_or_no_valid_address", "interface", c.cfg.Interface, "error", collectErr)
		for _, rec := range c.cfg.Records {
			rs := state.Records[rec]
			if rs == nil {
				rs = &RecordState{Record: rec}
				state.Records[rec] = rs
			}
			rs.Status = StatusWaitingAddress
			rs.LastError = collectErr.Error()
			rs.UpdatedAt = now
		}
		_ = c.store.Save(state)
		return nil
	}
	c.cfg.Interface = detection.Interface
	desiredIP := detection.Address

	desiredAddrStr := desiredIP.String()
	if currentConfirmed.IsValid() && currentConfirmed != desiredIP {
		if c.pendingDetection == nil || c.pendingDetection.Interface != detection.Interface || c.pendingDetection.Gateway != detection.Gateway || c.pendingDetection.Address != detection.Address {
			pending := detection
			c.pendingDetection = &pending
			c.pendingSince = now
			for _, rec := range c.cfg.Records {
				rs := state.Records[rec]
				if rs == nil {
					rs = &RecordState{Record: rec}
					state.Records[rec] = rs
				}
				rs.Status = StatusPending
				rs.DesiredAddress = desiredAddrStr
				rs.UpdatedAt = now
			}
			return c.store.Save(state)
		}
		if now.Sub(c.pendingSince) < c.cfg.Debounce {
			return nil
		}
	}
	c.pendingDetection = nil

	// 逐条记录调和
	for _, rec := range c.cfg.Records {
		rs := state.Records[rec]
		if rs == nil {
			rs = &RecordState{
				Record:        rec,
				ConfigVersion: 1,
			}
			state.Records[rec] = rs
		}

		// 检查退避重试时间
		if rs.NextRetryTime != nil && now.Before(*rs.NextRetryTime) && rs.Status == StatusFailed && rs.DesiredAddress == desiredAddrStr {
			continue
		}

		needSync := rs.ConfirmedAddress != desiredAddrStr || rs.Status != StatusSynced

		// 如果已有记录状态为 synced 且地址匹配，执行定期查证防外部改写
		if !needSync {
			remoteAddrs, checkErr := c.publisher.GetAAAA(ctx, rec)
			if checkErr == nil {
				hasDesired := false
				for _, rIP := range remoteAddrs {
					if rIP == desiredIP {
						hasDesired = true
						break
					}
				}
				if !hasDesired {
					c.logger.Warn("detected_external_dns_rewrite_for_server_record", "record", rec, "expected", desiredAddrStr, "actual", remoteAddrs)
					needSync = true
				}
			}
		}

		if !needSync {
			continue
		}

		// 更新期望地址与版本
		if rs.DesiredAddress != desiredAddrStr {
			rs.DesiredAddress = desiredAddrStr
			rs.DesiredVersion++
		}
		rs.Status = StatusSyncing
		rs.UpdatedAt = now
		_ = c.store.Save(state)

		c.logger.Info("syncing_server_ddns_record", "record", rec, "desired_address", desiredAddrStr, "version", rs.DesiredVersion)

		// 调用 DNS 服务商写入
		upsertErr := c.publisher.UpsertAAAA(ctx, rec, desiredIP, c.cfg.TTL)
		if upsertErr != nil {
			c.logger.Error("failed_to_upsert_server_ddns_record", "record", rec, "error", upsertErr)
			rs.Status = StatusFailed
			rs.LastError = upsertErr.Error()
			rs.RetryCount++
			backoff := c.calculateBackoff(rs.RetryCount)
			nextRetry := now.Add(backoff)
			rs.NextRetryTime = &nextRetry
			rs.UpdatedAt = now
			_ = c.store.Save(state)
			continue
		}

		// 查证写入结果
		rs.Status = StatusVerifying
		rs.UpdatedAt = now
		_ = c.store.Save(state)

		verifiedAddrs, getErr := c.publisher.GetAAAA(ctx, rec)
		converged := false
		if getErr == nil {
			for _, vIP := range verifiedAddrs {
				if vIP == desiredIP {
					converged = true
					break
				}
			}
		}

		if !converged {
			errMsg := "dns record verification failed: desired address not returned by provider"
			if getErr != nil {
				errMsg = fmt.Sprintf("dns query error: %v", getErr)
			}
			c.logger.Warn("server_ddns_verification_pending_or_failed", "record", rec, "error", errMsg)
			rs.Status = StatusFailed
			rs.LastError = errMsg
			rs.RetryCount++
			backoff := c.calculateBackoff(rs.RetryCount)
			nextRetry := now.Add(backoff)
			rs.NextRetryTime = &nextRetry
			rs.UpdatedAt = now
			_ = c.store.Save(state)
			continue
		}

		// 查证收敛成功
		c.logger.Info("server_ddns_record_synced_successfully", "record", rec, "address", desiredAddrStr)
		rs.Status = StatusSynced
		rs.ConfirmedAddress = desiredAddrStr
		rs.ConfirmedVersion = rs.DesiredVersion
		rs.LastSuccessTime = &now
		rs.LastError = ""
		rs.RetryCount = 0
		rs.NextRetryTime = nil
		rs.UpdatedAt = now
		_ = c.store.Save(state)
	}

	return nil
}

func (c *Coordinator) calculateBackoff(retryCount int) time.Duration {
	if retryCount <= 0 {
		retryCount = 1
	}
	base := 3.0 * math.Pow(2, float64(retryCount-1))
	backoff := time.Duration(base) * time.Second
	if backoff > c.cfg.MaxBackoff {
		backoff = c.cfg.MaxBackoff
	}
	return backoff
}

// DetectNetwork 返回自动解析的默认路由接口和稳定公网 IPv6，不产生 DNS 写入。
func (c *Coordinator) DetectNetwork(ctx context.Context) (Detection, error) {
	c.mu.Lock()
	collector := c.collector
	c.mu.Unlock()
	if collector == nil {
		return Detection{}, errors.New("network collector is not configured")
	}
	return collector.Detect(ctx, netip.Addr{})
}

// ValidateRecords 只读验证受管域名的内部所有权和 DNS 服务商可读性。
func (c *Coordinator) ValidateRecords(ctx context.Context, records []string) error {
	c.mu.Lock()
	checker := c.cfg.ConflictChecker
	publisher := c.publisher
	c.mu.Unlock()
	if checker != nil {
		if err := checker(records); err != nil {
			return err
		}
	}
	if publisher == nil {
		return errors.New("dns publisher is not configured")
	}
	for _, record := range records {
		if _, err := publisher.GetAAAA(ctx, record); err != nil {
			return fmt.Errorf("read dns record %s: %w", record, err)
		}
	}
	return nil
}
