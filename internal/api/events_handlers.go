package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"homeagent/internal/broker"
	"homeagent/internal/command"
	"homeagent/internal/sshsync"
)

func (s *Server) deviceEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", 500)
		return
	}
	if s.Broker == nil {
		http.Error(w, "broker disabled", 503)
		return
	}

	deviceID := r.PathValue("id")
	if _, err := s.Registry.Get(deviceID); err != nil {
		statusError(w, err)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ch, unsubscribe := s.Broker.Subscribe(deviceID)
	defer unsubscribe()

	// 1. Replay retained events when Last-Event-ID is known; otherwise send a full snapshot.
	replayedIDs := make(map[string]struct{})
	lastEventID := r.Header.Get("Last-Event-ID")
	if replay, ok := s.Broker.Replay(deviceID, lastEventID); ok {
		var replayedKeySyncHash string
		for _, ev := range replay {
			if ev.ID != "" {
				replayedIDs[ev.ID] = struct{}{}
			}
			if ev.Type == "key_sync" {
				var p sshsync.KeySyncPayload
				if json.Unmarshal([]byte(ev.Data), &p) == nil && p.Hash != "" {
					replayedKeySyncHash = p.Hash
				}
			}
			writeSSEEvent(w, deviceID, ev)
		}
		flusher.Flush()
		if payload, err := s.resolveDeviceKeySyncPayload(deviceID); err == nil {
			if dev, devErr := s.Registry.Get(deviceID); devErr == nil && replayedKeySyncHash != payload.Hash && (dev.AppliedHash == "" || dev.AppliedHash != payload.Hash) {
				dataBytes, _ := json.Marshal(payload)
				fmt.Fprintf(w, "event: key_sync\ndata: %s\n\n", dataBytes)
				flusher.Flush()
			}
		}
	} else {
		payload, err := s.resolveDeviceKeySyncPayload(deviceID)
		if err == nil {
			dataBytes, _ := json.Marshal(payload)
			fmt.Fprintf(w, "event: key_sync\ndata: %s\n\n", dataBytes)
			flusher.Flush()
		}
	}

	// 2. If device has GitHub sync enabled and GitHub is connected, send github_credentials_sync
	if s.GitHubSyncService != nil && s.GitHubSyncService.IsConnected() {
		if d, err := s.Registry.Get(deviceID); err == nil && d.GitHubSyncEnabled {
			if ghPayload, err := s.GitHubSyncService.ResolveSyncPayload(); err == nil {
				dataBytes, _ := json.Marshal(ghPayload)
				fmt.Fprintf(w, "event: github_credentials_sync\ndata: %s\n\n", dataBytes)
				flusher.Flush()
			}
		}
	}

	// Replay 完成后再恢复离线排队命令，避免新恢复事件同时落入 Replay 与 ch 导致重复投递。
	s.recoverQueuedCommands(deviceID)

	pingInterval := s.PingInterval
	if pingInterval <= 0 {
		pingInterval = 30 * time.Second
	}
	pingTicker := time.NewTicker(pingInterval)
	defer pingTicker.Stop()

	if s.Log != nil {
		s.Log.Info("sse_client_connected", "device_id", deviceID)
	}

	for {
		select {
		case <-r.Context().Done():
			if s.Log != nil {
				s.Log.Info("sse_client_disconnected", "device_id", deviceID)
			}
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if ev.ID != "" {
				if _, seen := replayedIDs[ev.ID]; seen {
					delete(replayedIDs, ev.ID)
					continue
				}
			}
			writeSSEEvent(w, deviceID, ev)
			flusher.Flush()
		case t := <-pingTicker.C:
			pingData, _ := json.Marshal(map[string]int64{"timestamp": t.Unix()})
			fmt.Fprintf(w, "event: ping\ndata: %s\n\n", pingData)
			flusher.Flush()
		}
	}
}

// writeSSEEvent 将 Broker 事件格式化为 SSE 帧；非命令的 Broker 内部序列号不作为 id 下发，避免客户端误认作 command_id。
func writeSSEEvent(w http.ResponseWriter, deviceID string, ev broker.Event) {
	if ev.Type != "" {
		fmt.Fprintf(w, "event: %s\n", ev.Type)
	}
	if ev.ID != "" && !isBrokerSequenceEventID(deviceID, ev.ID) {
		fmt.Fprintf(w, "id: %s\n", ev.ID)
	}
	fmt.Fprintf(w, "data: %s\n\n", ev.Data)
}

func isBrokerSequenceEventID(deviceID, eventID string) bool {
	if deviceID == "" {
		return false
	}
	prefix := deviceID + ":"
	if !strings.HasPrefix(eventID, prefix) {
		return false
	}
	suffix := eventID[len(prefix):]
	if len(suffix) != 20 {
		return false
	}
	for i := 0; i < len(suffix); i++ {
		if suffix[i] < '0' || suffix[i] > '9' {
			return false
		}
	}
	return true
}

func sseEventTypeForCommandKind(kind command.Kind) string {
	if kind == command.KindSSHKeys {
		return "key_sync"
	}
	return string(kind)
}

// recoverQueuedCommands 在设备重连后重新投递仍处于 queued 的任务。
// Command 仍是事实来源，Broker 只负责当前连接的传输。
func (s *Server) recoverQueuedCommands(deviceID string) {
	if s.Commands == nil || s.Broker == nil || !s.Broker.IsConnected(deviceID) {
		return
	}
	// 上限 16 与 Broker 单订阅缓冲区对齐，防止一次恢复溢出并污染历史。
	items, err := s.Commands.QueuedForDevice(deviceID, 16)
	if err != nil {
		if s.Log != nil {
			s.Log.Error("queued_command_recovery_list_failed", "device_id", deviceID, "error", err)
		}
		return
	}
	now := time.Now().UTC()
	for _, item := range items {
		if !item.Kind.AllowsOfflineQueue() || item.ExpiredAt(now) {
			_, _ = s.Commands.Cancel(item.ID)
			if s.Log != nil {
				s.Log.Info("queued_command_recovery_skipped",
					"device_id", deviceID,
					"command_id", item.ID,
					"kind", item.Kind,
					"allows_offline_queue", item.Kind.AllowsOfflineQueue(),
					"expired", item.ExpiredAt(now),
				)
			}
			continue
		}
		started, err := s.Commands.StartDispatch(item.ID)
		if err != nil {
			continue
		}
		var envelope map[string]any
		if started.Kind == command.KindGitHubSync {
			if s.GitHubSyncService == nil || !s.GitHubSyncService.IsConnected() {
				_, _ = s.Commands.Cancel(started.ID)
				continue
			}
			if s.Registry != nil {
				if dev, devErr := s.Registry.Get(deviceID); devErr != nil || !dev.GitHubSyncEnabled {
					_, _ = s.Commands.Cancel(started.ID)
					continue
				}
			}
			ghPayload, ghErr := s.GitHubSyncService.ResolveSyncPayload()
			if ghErr != nil {
				_, _ = s.Commands.Requeue(started.ID)
				continue
			}
			rawPayload, marshalErr := json.Marshal(ghPayload)
			if marshalErr != nil || json.Unmarshal(rawPayload, &envelope) != nil {
				_, _ = s.Commands.Requeue(started.ID)
				continue
			}
		} else if err := json.Unmarshal(started.Request, &envelope); err != nil {
			_, _ = s.Commands.Requeue(started.ID)
			continue
		}
		envelope["command_id"] = started.ID
		envelope["protocol"] = started.Protocol
		envelope["ack_mode"] = "two_phase"
		data, err := json.Marshal(envelope)
		if err != nil {
			_, _ = s.Commands.Requeue(started.ID)
			continue
		}
		listeners := s.Broker.PublishIfConnected(deviceID, broker.Event{Type: sseEventTypeForCommandKind(started.Kind), Data: string(data), ID: string(started.ID)})
		if _, err := s.finishDispatch(started, listeners); err != nil && listeners == 0 {
			_, _ = s.Commands.Requeue(started.ID)
		}
		if listeners == 0 {
			break
		}
	}
}

// AckRequest 表示 Agent 守护进程在应用配置或自升级后向服务端发送的状态确认回执（ACK）。
