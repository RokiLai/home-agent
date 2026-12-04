package broker

import (
	"sync"
	"testing"
	"time"
)

func TestBrokerSubscribePublish(t *testing.T) {
	b := New()
	ch1, unsub1 := b.Subscribe("dev-1")
	defer unsub1()

	if !b.IsConnected("dev-1") {
		t.Fatal("expected dev-1 to be connected")
	}
	if b.IsConnected("dev-2") {
		t.Fatal("expected dev-2 not connected")
	}

	ev := Event{Type: "key_sync", Data: `{"version": 1}`}
	n := b.Publish("dev-1", ev)
	if n != 1 {
		t.Fatalf("expected 1 delivered, got %d", n)
	}

	select {
	case received := <-ch1:
		if received.Type != "key_sync" || received.Data != `{"version": 1}` {
			t.Fatalf("unexpected event: %+v", received)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timeout waiting for event")
	}

	unsub1()
	if b.IsConnected("dev-1") {
		t.Fatal("expected dev-1 disconnected after unsub")
	}
}

func TestBrokerBroadcast(t *testing.T) {
	b := New()
	ch1, unsub1 := b.Subscribe("dev-1")
	defer unsub1()
	ch2, unsub2 := b.Subscribe("dev-2")
	defer unsub2()

	ev := Event{Type: "ping", Data: `{"timestamp": 123}`}
	n := b.Broadcast(ev)
	if n != 2 {
		t.Fatalf("expected broadcast to 2 clients, got %d", n)
	}

	for _, ch := range []<-chan Event{ch1, ch2} {
		select {
		case r := <-ch:
			if r.Type != "ping" {
				t.Fatalf("unexpected event: %+v", r)
			}
		case <-time.After(500 * time.Millisecond):
			t.Fatal("timeout waiting for broadcast event")
		}
	}

	active := b.ActiveDevices()
	if len(active) != 2 || active[0] != "dev-1" || active[1] != "dev-2" {
		t.Fatalf("unexpected active devices: %v", active)
	}
}

func TestBrokerConcurrentAccess(t *testing.T) {
	b := New()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			devID := "dev"
			ch, unsub := b.Subscribe(devID)
			time.Sleep(10 * time.Millisecond)
			b.Publish(devID, Event{Type: "test", Data: "hello"})
			unsub()
			for range ch {
			}
		}(i)
	}
	wg.Wait()
}

func TestBrokerReplayRetainedEventsAndRequiresResyncWhenMissing(t *testing.T) {
	b := New()
	b.Publish("dev-1", Event{Type: "command", Data: `{"n":1}`})
	b.Publish("dev-1", Event{Type: "command", Data: `{"n":2}`})
	history, ok := b.Replay("dev-1", "dev-1:00000000000000000001")
	if !ok || len(history) != 1 || history[0].Data != `{"n":2}` {
		t.Fatalf("unexpected replay: ok=%v history=%+v", ok, history)
	}
	if _, ok := b.Replay("dev-1", "missing"); ok {
		t.Fatal("missing event must require full resync")
	}
}

func TestBrokerCloseClientThenReconnectThenOldUnsubscribeNoPanic(t *testing.T) {
	b := New()
	_, unsubA := b.Subscribe("dev-1")
	b.CloseClient("dev-1")

	chB, unsubB := b.Subscribe("dev-1")
	defer unsubB()

	// Must not panic with close of closed channel when old SSE connection runs deferred unsubscribe.
	unsubA()

	if n := b.Publish("dev-1", Event{Type: "ping", Data: `{"ok":true}`}); n != 1 {
		t.Fatalf("expected active reconnect subscriber to receive event, got count=%d", n)
	}
	select {
	case ev := <-chB:
		if ev.Type != "ping" {
			t.Fatalf("unexpected event on chB: %+v", ev)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timeout waiting for event on chB")
	}
}

func TestBrokerPublishIfConnectedDoesNotPolluteOfflineHistory(t *testing.T) {
	b := New()
	if n := b.PublishIfConnected("dev-offline", Event{Type: "command", Data: `{"id":1}`, ID: "cmd-1"}); n != 0 {
		t.Fatalf("offline PublishIfConnected = %d, want 0", n)
	}
	if len(b.history["dev-offline"]) != 0 || b.sequence["dev-offline"] != 0 {
		t.Fatalf("offline PublishIfConnected polluted history/seq: hist=%+v seq=%d", b.history["dev-offline"], b.sequence["dev-offline"])
	}

	b.Publish("dev-offline", Event{Type: "ping", Data: `{"seq":1}`})
	ch, unsub := b.Subscribe("dev-offline")
	defer unsub()
	if n := b.PublishIfConnected("dev-offline", Event{Type: "command", Data: `{"id":2}`, ID: "cmd-2"}); n != 1 {
		t.Fatalf("connected PublishIfConnected = %d, want 1", n)
	}
	select {
	case ev := <-ch:
		if ev.ID != "cmd-2" {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timeout waiting for connected event")
	}
	if hist, ok := b.Replay("dev-offline", "dev-offline:00000000000000000001"); !ok || len(hist) != 1 || hist[0].ID != "cmd-2" {
		t.Fatalf("connected history mismatch: ok=%v hist=%+v", ok, hist)
	}
}
