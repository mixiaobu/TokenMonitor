package server

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/model"
)

// lineRelay forwards one SSE stream's lines into a channel so readFrames can
// interrupt a blocked read with its deadline. Phase 5 review S3: the old
// synchronous br.ReadString('\n') only checked the deadline AFTER a line had
// arrived, and a half-open SSE connection emits nothing but the 15s ping — so
// a test that requested more frames than the stream produced wedged ~15s per
// reader (the 20-client fanout sub-test blew the 10-minute default timeout).
type lineRelay struct {
	lines chan string
	done  chan struct{} // closed when the stream ends (connection closed)
}

// relays keeps ONE relay per *bufio.Reader across readFrames calls: lines the
// relay already read are never lost when a call times out (the old synchronous
// reader left unread data in the stream for the next call — this preserves
// that no-loss semantics). Test-only; the relay goroutine exits when the
// stream ends.
var (
	relayMu sync.Mutex
	relays  = map[*bufio.Reader]*lineRelay{}
)

func relayFor(br *bufio.Reader) *lineRelay {
	relayMu.Lock()
	defer relayMu.Unlock()
	if r, ok := relays[br]; ok {
		return r
	}
	r := &lineRelay{lines: make(chan string, 256), done: make(chan struct{})}
	relays[br] = r
	go func() {
		defer close(r.done)
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			// Blocking send: when the buffer is full the lines queue in this
			// goroutine instead of being dropped.
			r.lines <- line
		}
	}()
	return r
}

// readFrames consumes SSE frames from a reader until n complete frames are
// collected or the deadline passes. Each returned entry is "event<TAB>data".
// The deadline ALWAYS fires now (S3), even when the stream goes silent; a
// closed stream ends the call after draining the relay buffer.
//
// Use ONE *bufio.Reader per response body and pass it to every readFrames
// call for that stream: the relay is keyed by reader, and two readers on the
// same body would split the stream between two relays.
func readFrames(t *testing.T, br *bufio.Reader, n int, timeout time.Duration) [][2]string {
	t.Helper()
	relay := relayFor(br)
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	frames := make([][2]string, 0, n)
	var event, data string
	haveEvent, haveData := false, false
	parse := func(raw string) {
		line := strings.TrimRight(raw, "\r\n")
		switch {
		case strings.HasPrefix(line, "event: "):
			event, haveEvent = strings.TrimPrefix(line, "event: "), true
		case strings.HasPrefix(line, "data: "):
			data, haveData = strings.TrimPrefix(line, "data: "), true
		case line == "" && haveEvent && haveData:
			frames = append(frames, [2]string{event, data})
			event, data = "", ""
			haveEvent, haveData = false, false
		case line == "":
			// blank line without payload — skip
		}
	}
collect:
	for len(frames) < n {
		select {
		case line, ok := <-relay.lines:
			if !ok {
				break collect
			}
			parse(line)
		case <-relay.done:
			// Stream ended: consume whatever the relay already buffered, then
			// stop (the old reader broke out on the read error too).
		drain:
			for {
				select {
				case line := <-relay.lines:
					parse(line)
				default:
					break drain
				}
			}
			break collect
		case <-timer.C:
			break collect
		}
	}
	return frames
}

// newTestHub builds a hub with deterministic hello/snapshot payloads.
func newTestHub() *SSEHub {
	return NewSSEHub(
		func() (int, int) { return 1000, 2000 },
		func() bool { return true },
		func() any {
			return collector.Snapshot{
				Engine: model.EngineStatus{Online: true, Name: "Basalt"},
				Live:   model.LiveState{State: model.PhaseWaiting},
			}
		},
	)
}

// TestSSEHelloAndSnapshot checks the contract §2 SSE behavior: a new
// connection immediately receives a "hello" frame then a "snapshot" frame.
func TestSSEHelloAndSnapshot(t *testing.T) {
	hub := newTestHub()
	defer hub.Shutdown()
	srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type = %q", ct)
	}

	frames := readFrames(t, bufio.NewReader(resp.Body), 2, 5*time.Second)
	if len(frames) < 2 {
		t.Fatalf("got %d frames, want >=2", len(frames))
	}
	if frames[0][0] != "hello" {
		t.Errorf("frame 0 = %q, want hello", frames[0][0])
	}
	if !strings.Contains(frames[0][1], `"demo_mode"`) || !strings.Contains(frames[0][1], `"engine_interval_ms":1000`) {
		t.Errorf("hello payload lacks intervals/demo_mode: %s", frames[0][1])
	}
	if frames[1][0] != "snapshot" {
		t.Errorf("frame 1 = %q, want snapshot", frames[1][0])
	}
	if !strings.Contains(frames[1][1], `"engine"`) || !strings.Contains(frames[1][1], `"Basalt"`) {
		t.Errorf("snapshot payload lacks engine: %s", frames[1][1])
	}
}

// TestSSEFanout checks that collector events are broadcast to every
// connected client (fanout), not just one.
func TestSSEFanout(t *testing.T) {
	hub := newTestHub()
	srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	// Defer order matters (LIFO): hub.Shutdown runs BEFORE srv.Close so the
	// client channels close, the SSE handlers return, and Close() is not
	// blocked by live streams.
	defer srv.Close()
	defer hub.Shutdown()

	bodies := make([]*bufio.Reader, 0, 3)
	for i := 0; i < 3; i++ {
		resp, err := http.Get(srv.URL + "/api/v1/events")
		if err != nil {
			t.Fatalf("client %d connect: %v", i, err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		bodies = append(bodies, bufio.NewReader(resp.Body))
	}
	// Drain hello+snapshot for every client first so the event frames are
	// unambiguous.
	for i, br := range bodies {
		frames := readFrames(t, br, 2, 5*time.Second)
		if len(frames) < 2 {
			t.Fatalf("client %d: got %d frames, want hello+snapshot", i, len(frames))
		}
	}
	// Wait for the hub to register all three clients.
	deadline := time.Now().Add(2 * time.Second)
	for hub.ClientCount() != 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := hub.ClientCount(); n != 3 {
		t.Fatalf("ClientCount = %d, want 3", n)
	}

	hub.OnCollectorEvent(collector.Event{
		Type: "engine",
		Data: model.EngineStatus{
			Online: true,
			Name:   "Basalt",
		},
	})

	// Every client must see the engine event.
	for i, br := range bodies {
		frames := readFrames(t, br, 1, 5*time.Second)
		if len(frames) == 0 {
			t.Fatalf("client %d: no event frame after broadcast", i)
		}
		if frames[0][0] != "engine" {
			t.Errorf("client %d: frame = %q, want engine", i, frames[0][0])
		}
		if !strings.Contains(frames[0][1], `"online"`) {
			t.Errorf("client %d: payload lacks engine fields: %s", i, frames[0][1])
		}
	}
}

// TestSSENotifySettingsChanged checks the unthrottled settings_changed frame.
func TestSSENotifySettingsChanged(t *testing.T) {
	hub := newTestHub()
	defer hub.Shutdown()
	srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer resp.Body.Close()
	// ONE bufio.Reader per response body: readFrames keys its line relay by
	// reader, and two readers on the same body split the stream between two
	// relays (the relay goroutine of the first keeps draining the shared body
	// concurrently). The old synchronous code got away with recreating the
	// reader by timing luck — the settings frame was never written before the
	// first reader's final fill.
	br := bufio.NewReader(resp.Body)
	readFrames(t, br, 2, 5*time.Second)

	hub.NotifySettingsChanged(model.Settings{})
	frames := readFrames(t, br, 1, 5*time.Second)
	if len(frames) == 0 {
		t.Fatalf("no settings_changed frame")
	}
	if frames[0][0] != "settings_changed" {
		t.Errorf("frame = %q, want settings_changed", frames[0][0])
	}
	if !strings.Contains(frames[0][1], `"settings"`) {
		t.Errorf("payload lacks settings: %s", frames[0][1])
	}
}

// TestSSEShutdown checks that Shutdown closes every client channel so
// connection goroutines exit and the server can stop.
func TestSSEShutdown(t *testing.T) {
	hub := newTestHub()
	srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer resp.Body.Close()
	readFrames(t, bufio.NewReader(resp.Body), 2, 5*time.Second)

	deadline := time.Now().Add(2 * time.Second)
	for hub.ClientCount() != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	hub.Shutdown()
	if n := hub.ClientCount(); n != 0 {
		t.Errorf("ClientCount after Shutdown = %d, want 0", n)
	}
	// The server-side handler must return when the client channel closes.
	deadline = time.Now().Add(2 * time.Second)
	for hub.ClientCount() != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
}
