// Phase 5 task 1: SSE multi-client reliability.
//
// Covers the acceptance list from the phase-5 plan:
//   - 1/3/5/10/20 simultaneous clients all receive every broadcast frame;
//   - ONE shared collector feeds any number of clients (Tick count does not
//     scale with client count → no duplicated Basalt polling / NVML queries);
//   - a slow / non-reading client never blocks the hub or other clients
//     (per-client bounded buffer + drop-on-full, sseClientBuffer=64);
//   - disconnects release the client slot promptly (r.Context().Done());
//   - same-type events are throttled ≥250ms with latest-wins coalescing
//     (old data can never overwrite newer data);
//   - the 15s `: ping` heartbeat (observed via shortened pingInterval);
//   - reconnecting clients get the LATEST snapshot, not a stale one;
//   - the snapshot event is bounded (never a repeating full 1h history).
package server

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/model"
)

// ---------------------------------------------------------------------------
// counting collector: a deterministic Collector whose Tick call count proves
// the collection loop runs ONCE regardless of the number of SSE clients.
// ---------------------------------------------------------------------------

type countingCollector struct {
	ticks   atomic.Int64
	name    string
	onTick  func(n int64) []collector.Event // optional custom events
	running atomic.Bool
}

func newCountingCollector() *countingCollector {
	return &countingCollector{name: "counting"}
}

func (c *countingCollector) Name() string { return c.name }
func (c *countingCollector) Start(_ context.Context) {
	c.running.Store(true)
}
func (c *countingCollector) Stop() { c.running.Store(false) }
func (c *countingCollector) Tick(now time.Time) []collector.Event {
	n := c.ticks.Add(1)
	if c.onTick != nil {
		return c.onTick(n)
	}
	return []collector.Event{{
		Type: "engine",
		Data: model.EngineStatus{Online: true, Name: fmt.Sprintf("tick-%d", n)},
	}}
}
func (c *countingCollector) Snapshot() collector.Snapshot {
	return collector.Snapshot{Live: model.LiveState{State: model.PhaseWaiting}}
}
func (c *countingCollector) EngineStatus() model.EngineStatus {
	return model.EngineStatus{Online: true, Name: c.name}
}
func (c *countingCollector) RequestList() []model.RequestInfo  { return nil }
func (c *countingCollector) SystemStatus() *model.SystemStatus { return &model.SystemStatus{} }
func (c *countingCollector) LiveState() model.LiveState {
	return model.LiveState{State: model.PhaseWaiting}
}
func (c *countingCollector) Today() model.TodayStats                                { return model.TodayStats{} }
func (c *countingCollector) ThroughputWindow(time.Duration) []model.ThroughputPoint { return nil }
func (c *countingCollector) SystemHistory(string, time.Duration, int) []model.HistPoint {
	return nil
}
func (c *countingCollector) SetIntervals(collector.Intervals) {}

// sseTestClient is one connected SSE client with a frame reader.
type sseTestClient struct {
	resp *http.Response
	br   *bufio.Reader
}

func dialSSE(t *testing.T, srvURL string) *sseTestClient {
	t.Helper()
	resp, err := http.Get(srvURL + "/api/v1/events")
	if err != nil {
		t.Fatalf("SSE connect: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("SSE status = %d", resp.StatusCode)
	}
	return &sseTestClient{resp: resp, br: bufio.NewReader(resp.Body)}
}

// drainHelloSnapshot consumes the mandatory hello+snapshot pair.
func (c *sseTestClient) drainHelloSnapshot(t *testing.T, timeout time.Duration) [][2]string {
	t.Helper()
	frames := readFrames(t, c.br, 2, timeout)
	if len(frames) < 2 || frames[0][0] != "hello" || frames[1][0] != "snapshot" {
		t.Fatalf("expected hello+snapshot first, got %v", frames)
	}
	return frames
}

func waitClientCount(t *testing.T, hub *SSEHub, want int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for hub.ClientCount() != want && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := hub.ClientCount(); n != want {
		t.Fatalf("ClientCount = %d, want %d", n, want)
	}
}

// ---------------------------------------------------------------------------
// 1/3/5/10/20 clients: full fanout.
// ---------------------------------------------------------------------------

func TestPhase5SSEMultiClientFanout(t *testing.T) {
	for _, n := range []int{1, 3, 5, 10, 20} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			hub := newTestHub()
			srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
			defer srv.Close()
			defer hub.Shutdown()

			clients := make([]*sseTestClient, 0, n)
			for i := 0; i < n; i++ {
				c := dialSSE(t, srv.URL)
				c.drainHelloSnapshot(t, 5*time.Second)
				clients = append(clients, c)
				t.Cleanup(func() { c.resp.Body.Close() })
			}
			waitClientCount(t, hub, n, 3*time.Second)

			// One broadcast → every client sees it.
			hub.OnCollectorEvent(collector.Event{
				Type: "engine",
				Data: model.EngineStatus{Online: true, Name: "fanout-probe"},
			})
			for i, c := range clients {
				frames := readFrames(t, c.br, 1, 5*time.Second)
				if len(frames) == 0 || frames[0][0] != "engine" {
					t.Fatalf("client %d: want engine frame, got %v", i, frames)
				}
				if !strings.Contains(frames[0][1], "fanout-probe") {
					t.Errorf("client %d: payload = %s", i, frames[0][1])
				}
			}

			// A burst of the SAME type is throttled+coalesced: no client may
			// receive hundreds of frames for a 300-event burst.
			for i := 0; i < 300; i++ {
				hub.OnCollectorEvent(collector.Event{
					Type: "requests",
					Data: collector.RequestsPayload{Items: []model.RequestInfo{{ID: fmt.Sprintf("r-%d", i)}}},
				})
			}
			time.Sleep(600 * time.Millisecond) // let the throttle windows flush
			for i, c := range clients {
				// The burst yields exactly 2 frames per client (r-0 passes the
				// throttle immediately; r-1..r-298 coalesce into one r-299 flush).
				// Client 0 still reads the full 4-frame budget so the ≤4
				// coalescing bound is asserted non-vacuously; the others read
				// only the 2 expected frames — their relays already buffered
				// everything, so this returns instantly instead of burning the
				// 700ms phantom-frame timeout per client (39×0.7s ≈ 27s for the
				// n=20 sub-test alone).
				want, timeout := 2, 2*time.Second
				if i == 0 {
					want, timeout = 4, 700*time.Millisecond
				}
				frames := readFrames(t, c.br, want, timeout)
				if len(frames) > 4 {
					t.Errorf("client %d: %d frames for a coalesced burst, want <=4", i, len(frames))
				}
				// Latest-wins: if any frame arrived, the LAST one carries r-299.
				if len(frames) > 0 {
					last := frames[len(frames)-1]
					if last[0] == "requests" && !strings.Contains(last[1], "r-299") {
						t.Errorf("client %d: last requests frame is stale: %s", i, last[1])
					}
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Shared collection: Tick count must NOT scale with client count (one Basalt
// poll / one NVML query per tick, no matter how many SSE clients).
// ---------------------------------------------------------------------------

func TestPhase5SharedCollectorAcrossClients(t *testing.T) {
	col := newCountingCollector()
	chub := collector.NewCollectorHub(col)
	hub := newTestHub()
	chub.AddListener(hub)

	srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	// Defer order matters (LIFO): hub.Shutdown must run BEFORE srv.Close —
	// closing the client channels releases the SSE handler goroutines, while
	// with the channels still open Close() waits on live streams forever (the
	// client Body.Close() cleanups only run after ALL defers). Same pattern as
	// TestSSEFanout in sse_test.go.
	defer srv.Close()
	defer hub.Shutdown()

	const n = 10
	clients := make([]*sseTestClient, 0, n)
	for i := 0; i < n; i++ {
		c := dialSSE(t, srv.URL)
		c.drainHelloSnapshot(t, 5*time.Second)
		clients = append(clients, c)
		t.Cleanup(func() { c.resp.Body.Close() })
	}
	waitClientCount(t, hub, n, 3*time.Second)

	chub.Start(context.Background(), func() (int, int) { return 50, 50 })
	time.Sleep(550 * time.Millisecond) // ~11 ticks at 50ms
	chub.Stop()

	ticks := col.ticks.Load()
	if ticks < 4 || ticks > 30 {
		t.Fatalf("collector ticks = %d, want ~11 (4..30) for a 550ms/50ms loop", ticks)
	}
	// The killer assertion: ticks stayed O(1) per interval. If every SSE
	// client spawned its own collection loop we would see ~ticks*n here.
	if ticks > int64(n)*3 {
		t.Fatalf("ticks = %d with %d clients — collection loops are duplicated per client", ticks, n)
	}
	// Every client still received the shared events.
	for i, c := range clients {
		frames := readFrames(t, c.br, 1, 3*time.Second)
		if len(frames) == 0 || frames[0][0] != "engine" {
			t.Errorf("client %d: no shared engine frame (ticks=%d)", i, ticks)
		}
	}
}

// ---------------------------------------------------------------------------
// Slow client isolation: a client that stops reading must not block the hub
// or other clients.
// ---------------------------------------------------------------------------

func TestPhase5SlowClientDoesNotBlockHub(t *testing.T) {
	hub := newTestHub()
	srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	// srv.Close must run AFTER the client bodies are closed (registered below as
	// t.Cleanup, which run LIFO after defers). The slow client never reads, so
	// its ServeHTTP goroutine parks in ResponseController.Flush once the TCP
	// buffer fills; closing its body is what unblocks that Flush. If srv.Close
	// ran first (as a defer) it would wait on a ServeHTTP that only the later
	// body-close can release — a deadlock under -race timing.
	t.Cleanup(srv.Close)
	defer hub.Shutdown()

	// Client A: connects, reads hello+snapshot, then NEVER reads again.
	slow := dialSSE(t, srv.URL)
	slow.drainHelloSnapshot(t, 5*time.Second)
	t.Cleanup(func() { slow.resp.Body.Close() })

	// Client B: drains frames in the background and counts them.
	fast := dialSSE(t, srv.URL)
	fast.drainHelloSnapshot(t, 5*time.Second)
	t.Cleanup(func() { fast.resp.Body.Close() })
	var gotB atomic.Int64
	doneB := make(chan struct{})
	go func() {
		defer close(doneB)
		// The relay started by drainHelloSnapshot owns fast.br and keeps draining
		// the HTTP body in the background. Consume its line channel instead of
		// reading fast.br / fast.resp.Body here: bufio.Reader and the response
		// body are not safe for concurrent readers, and a second reader would
		// race the relay goroutine (data race on fast.br's internal buffer).
		relay := relayFor(fast.br)
		for {
			select {
			case <-relay.lines:
				gotB.Add(1)
			case <-relay.done:
				return
			}
		}
	}()

	waitClientCount(t, hub, 2, 3*time.Second)

	// settings_changed is unthrottled — 500 of them overflow every buffer.
	// The hub must NEVER block on the slow client (drop-on-full instead).
	start := time.Now()
	for i := 0; i < 500; i++ {
		hub.NotifySettingsChanged(model.Settings{})
	}
	elapsed := time.Since(start)
	if elapsed > 2*time.Second {
		t.Fatalf("500 broadcasts took %v — hub blocked on a slow client", elapsed)
	}
	t.Logf("500 unthrottled broadcasts (1 slow + 1 fast client) took %v", elapsed)

	// The fast client made progress; the hub is still healthy.
	deadline := time.Now().Add(2 * time.Second)
	for gotB.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if gotB.Load() == 0 {
		t.Errorf("fast client received nothing despite draining")
	}
	if n := hub.ClientCount(); n != 2 {
		t.Errorf("ClientCount = %d, want 2 (slow client still connected)", n)
	}
	// A brand-new client is unaffected and still gets hello+snapshot.
	fresh := dialSSE(t, srv.URL)
	fresh.drainHelloSnapshot(t, 3*time.Second)
	t.Cleanup(func() { fresh.resp.Body.Close() })
	_ = doneB
}

// ---------------------------------------------------------------------------
// Disconnect release: closing the connection frees the client slot promptly.
// ---------------------------------------------------------------------------

func TestPhase5DisconnectReleasesClient(t *testing.T) {
	hub := newTestHub()
	srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	defer srv.Close()
	defer hub.Shutdown()

	c := dialSSE(t, srv.URL)
	c.drainHelloSnapshot(t, 5*time.Second)
	waitClientCount(t, hub, 1, 3*time.Second)

	// Simulate browser crash / tab close / phone backgrounding: the client
	// vanishes without sending anything.
	_ = c.resp.Body.Close()

	deadline := time.Now().Add(5 * time.Second)
	for hub.ClientCount() != 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := hub.ClientCount(); n != 0 {
		t.Fatalf("ClientCount = %d after disconnect, want 0 (slot leaked)", n)
	}
	// Broadcasts after the disconnect must not panic or block.
	hub.OnCollectorEvent(collector.Event{Type: "engine", Data: model.EngineStatus{Online: true}})
	hub.NotifySettingsChanged(model.Settings{})
}

// ---------------------------------------------------------------------------
// Throttle + coalescing: ≥250ms per type, latest payload wins, and an old
// frame can never overwrite a newer one.
// ---------------------------------------------------------------------------

func TestPhase5ThrottleCoalescesLatestWins(t *testing.T) {
	hub := newTestHub()
	srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	defer srv.Close()
	defer hub.Shutdown()

	c := dialSSE(t, srv.URL)
	c.drainHelloSnapshot(t, 5*time.Second)
	t.Cleanup(func() { c.resp.Body.Close() })
	waitClientCount(t, hub, 1, 3*time.Second)

	// 10 versions of the same event type inside one throttle window.
	for i := 1; i <= 10; i++ {
		hub.OnCollectorEvent(collector.Event{
			Type: "engine",
			Data: model.EngineStatus{Online: true, Name: fmt.Sprintf("v%d", i)},
		})
	}
	// Wait past the window so the coalesced latest frame flushes.
	frames := readFrames(t, c.br, 3, 1200*time.Millisecond)

	engineFrames := 0
	var lastData string
	for _, f := range frames {
		if f[0] == "engine" {
			engineFrames++
			lastData = f[1]
		}
	}
	if engineFrames == 0 {
		t.Fatalf("no engine frame arrived")
	}
	if engineFrames > 3 {
		t.Errorf("%d engine frames for a 10-event burst — throttle window broken", engineFrames)
	}
	if !strings.Contains(lastData, "v10") {
		t.Errorf("last engine frame is not the latest version: %s", lastData)
	}
	if strings.Contains(lastData, "v1\"") && strings.Contains(lastData, "v10") {
		// both would only happen if frames were concatenated — sanity
		t.Errorf("frame payload looks merged: %s", lastData)
	}
}

// ---------------------------------------------------------------------------
// Heartbeat: the 15s `: ping` comment line (contract §2). Observed here with
// a shortened interval; the production constant is asserted separately.
// ---------------------------------------------------------------------------

func TestPhase5Heartbeat(t *testing.T) {
	if ssePingInterval != 15*time.Second {
		t.Errorf("ssePingInterval = %v, contract §2 requires 15s", ssePingInterval)
	}
	hub := newTestHub()
	hub.pingInterval = 80 * time.Millisecond // same-package test hook
	srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	defer srv.Close()
	defer hub.Shutdown()

	resp, err := http.Get(srv.URL + "/api/v1/events")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer resp.Body.Close()

	br := bufio.NewReader(resp.Body)
	// Skip hello+snapshot, then count ping comment lines for ~350ms.
	readFrames(t, br, 2, 3*time.Second)
	// Consume the relay's line channel instead of br directly: the relay
	// goroutine that readFrames started already owns br (sse_test.go relayFor
	// keys relays by *bufio.Reader, so this returns the same one), and reading
	// br here concurrently would race on its internal buffer.
	relay := relayFor(br)
	deadline := time.Now().Add(350 * time.Millisecond)
	pings := 0
	stop := false
	for !stop {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		timer := time.NewTimer(remaining)
		select {
		case line := <-relay.lines:
			timer.Stop()
			if strings.HasPrefix(line, ": ping") {
				pings++
			}
		case <-relay.done:
			timer.Stop()
			stop = true
		case <-timer.C:
			stop = true
		}
	}
	if pings < 2 {
		t.Errorf("got %d `: ping` heartbeats in 350ms at 80ms interval, want >=2", pings)
	}
}

// ---------------------------------------------------------------------------
// Reconnect: a client that reconnects (phone wake, browser refresh, WiFi
// return) must immediately receive the LATEST snapshot — stale state must
// never overwrite fresh state. The snapshot frame is also bounded.
// ---------------------------------------------------------------------------

func TestPhase5ReconnectGetsLatestSnapshot(t *testing.T) {
	var version atomic.Value
	version.Store("v1")
	hub := NewSSEHub(
		func() (int, int) { return 1000, 2000 },
		func() bool { return false },
		func() any {
			return collector.Snapshot{
				Engine: model.EngineStatus{Online: true, Name: version.Load().(string)},
				Live:   model.LiveState{State: model.PhaseWaiting},
			}
		},
	)
	srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	defer srv.Close()
	defer hub.Shutdown()

	// First session observes v1.
	c1 := dialSSE(t, srv.URL)
	f1 := c1.drainHelloSnapshot(t, 5*time.Second)
	if !strings.Contains(f1[1][1], "v1") {
		t.Fatalf("first snapshot = %s, want v1", f1[1][1])
	}
	waitClientCount(t, hub, 1, 3*time.Second)

	// State moves on while the client is "asleep" (phone locked).
	version.Store("v2")
	c1.resp.Body.Close() // browser refresh / WiFi drop
	waitClientCount(t, hub, 0, 3*time.Second)

	// Reconnect: hello+snapshot must carry v2, never v1.
	c2 := dialSSE(t, srv.URL)
	f2 := c2.drainHelloSnapshot(t, 5*time.Second)
	t.Cleanup(func() { c2.resp.Body.Close() })
	if !strings.Contains(f2[1][1], "v2") {
		t.Errorf("reconnect snapshot = %s, want v2 (stale data overwrote fresh)", f2[1][1])
	}
	// Bounded snapshot: a full 1h history array must not ride every frame.
	if len(f2[1][1]) > 64*1024 {
		t.Errorf("snapshot frame = %d bytes, want < 64KiB (unbounded history?)", len(f2[1][1]))
	}
}

// ---------------------------------------------------------------------------
// relisten frame: SSE clients on the OLD address are told where to go.
// ---------------------------------------------------------------------------

func TestPhase5NotifyRelistenFrame(t *testing.T) {
	hub := newTestHub()
	srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	defer srv.Close()
	defer hub.Shutdown()

	c := dialSSE(t, srv.URL)
	c.drainHelloSnapshot(t, 5*time.Second)
	t.Cleanup(func() { c.resp.Body.Close() })
	waitClientCount(t, hub, 1, 3*time.Second)

	hub.NotifyRelisten("127.0.0.1:9292")
	frames := readFrames(t, c.br, 1, 3*time.Second)
	if len(frames) == 0 || frames[0][0] != "relisten" {
		t.Fatalf("want relisten frame, got %v", frames)
	}
	if !strings.Contains(frames[0][1], `"base_url":"http://127.0.0.1:9292"`) {
		t.Errorf("relisten payload = %s", frames[0][1])
	}
}

// ---------------------------------------------------------------------------
// Throughput events: a fixed-size window emitted every tick must NOT grow
// into a repeating full-history push (the phase-5 red line).
// ---------------------------------------------------------------------------

func TestPhase5ThroughputEventBoundedSize(t *testing.T) {
	hub := newTestHub()
	srv := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	defer srv.Close()
	defer hub.Shutdown()

	c := dialSSE(t, srv.URL)
	c.drainHelloSnapshot(t, 5*time.Second)
	t.Cleanup(func() { c.resp.Body.Close() })
	waitClientCount(t, hub, 1, 3*time.Second)

	// 60-point window (what a 1h/1min-series looks like), emitted 20× over
	// ~600ms — every emit carries the SAME bounded window.
	dec, pre := 10.5, 100.0
	mk := func() collector.Event {
		pts := make([]model.ThroughputPoint, 60)
		now := time.Now().UnixMilli()
		for i := range pts {
			pts[i] = model.ThroughputPoint{TS: now - int64(60-i)*60000, DecodeTokS: &dec, PrefillTokS: &pre}
		}
		return collector.Event{Type: "throughput", Data: pts}
	}
	var lastSize, firstSize int
	frames := make([][2]string, 0, 8)
	deadline := time.Now().Add(700 * time.Millisecond)
	for time.Now().Before(deadline) {
		hub.OnCollectorEvent(mk())
		got := readFrames(t, c.br, 1, 120*time.Millisecond)
		for _, f := range got {
			if f[0] == "throughput" {
				frames = append(frames, f)
			}
		}
	}
	if len(frames) == 0 {
		t.Fatalf("no throughput frames arrived")
	}
	if len(frames) > 6 {
		t.Errorf("%d throughput frames in 700ms — throttle not applied (want <=4)", len(frames))
	}
	firstSize, lastSize = len(frames[0][1]), len(frames[len(frames)-1][1])
	growth := float64(lastSize) / float64(max(firstSize, 1))
	if growth > 1.5 {
		t.Errorf("frame size grew %.2fx across emits (%d → %d bytes) — history accumulating?", growth, firstSize, lastSize)
	}
	t.Logf("throughput frames: %d in 700ms, sizes %d→%d bytes (bounded)", len(frames), firstSize, lastSize)
}

// TestPhase5StreamSizeBound is the stream-level guard for the "no repeating
// full history per second" rule (phase 5 task 1), on ONE live wire:
//
//   - storm A: 200 collector events at ~5ms spacing must collapse to a
//     small number of wire frames (250ms throttle + latest-wins coalescing);
//   - the snapshot is pushed exactly ONCE per connection (at dial) and never
//     re-pushed while the storm runs;
//   - storm B: two REAL PUT /api/v1/settings prove the putSettings → hub →
//     wire path (the settings_changed frame carries the new theme), then 48
//     direct NotifySettingsChanged calls verify the unthrottled-by-design
//     behavior (sse.go: "follows a user action and must land immediately");
//   - total wire bytes stay under a generous 2MiB budget.
//
// The collector storm feeds the hub directly (s.sse.OnCollectorEvent — the
// same entry point the collector loop uses) because every REAL PUT pays a
// full RefreshNetwork when a network input changed: ≈1.4s on this 11-adapter
// test machine (22× GetAdaptersAddresses syscalls), so 200 PUTs would take
// ~5 minutes. The two real PUTs here cover the wiring. (Historical: before
// v1.0.6 the double net.Interfaces enumeration halved that cost, and
// ApplyPatchEx refreshed even theme-only patches; both are fixed —
// single-enumeration RefreshNetwork + NetEnum-gated ApplyPatchEx.)
func TestPhase5StreamSizeBound(t *testing.T) {
	s, addr := newBareServer(t, Options{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/api/v1/events", nil)
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		t.Fatalf("dial SSE: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d, want 200", resp.StatusCode)
	}

	// Line-counting reader: total bytes + per-type frame counts + the last
	// settings_changed payload. readFrames is deliberately NOT used here —
	// this goroutine owns the stream's single bufio.Reader (one reader per
	// body, the relay-registry rule).
	var mu sync.Mutex
	var totalBytes int64
	eventCount := map[string]int{}
	lastSettingsData := ""
	snapshotSeen := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		br := bufio.NewReader(resp.Body)
		curEvent := ""
		for {
			line, rerr := br.ReadString('\n')
			if len(line) > 0 {
				mu.Lock()
				totalBytes += int64(len(line))
				switch {
				case strings.HasPrefix(line, "event: "):
					curEvent = strings.TrimRight(strings.TrimPrefix(line, "event: "), "\r\n")
					eventCount[curEvent]++
					if curEvent == "snapshot" {
						select {
						case snapshotSeen <- struct{}{}:
						default:
						}
					}
				case strings.HasPrefix(line, "data: ") && curEvent == "settings_changed":
					lastSettingsData = line
				}
				mu.Unlock()
			}
			if rerr != nil {
				return
			}
		}
	}()

	select {
	case <-snapshotSeen:
	case <-time.After(3 * time.Second):
		t.Fatal("no snapshot frame within 3s of connecting")
	}

	// Storm A: 200 × 64KiB collector events at ~5ms spacing (~1.1s).
	payload := strings.Repeat("x", 64*1024)
	stormStart := time.Now()
	for i := 0; i < 200; i++ {
		s.sse.OnCollectorEvent(collector.Event{Type: "requests", Data: payload})
		time.Sleep(5 * time.Millisecond)
	}
	stormElapsed := time.Since(stormStart)
	time.Sleep(400 * time.Millisecond) // coalesced tail flush + drain

	// Storm B part 1: two real theme PUTs (each ≈1.4s: full RefreshNetwork).
	client := &http.Client{Timeout: 15 * time.Second}
	for i, theme := range []string{"dark", "light"} {
		putReq, _ := http.NewRequest(http.MethodPut, "http://"+addr+"/api/v1/settings",
			strings.NewReader(`{"appearance":{"theme":"`+theme+`"}}`))
		putReq.Header.Set("Content-Type", "application/json")
		putResp, perr := client.Do(putReq)
		if perr != nil {
			t.Fatalf("PUT %d: %v", i, perr)
		}
		putBody, _ := io.ReadAll(putResp.Body)
		putResp.Body.Close()
		if putResp.StatusCode != http.StatusOK {
			t.Fatalf("PUT %d → %d: %s", i, putResp.StatusCode, putBody)
		}
		deadline := time.Now().Add(2 * time.Second)
		var ok bool
		for {
			mu.Lock()
			ok = strings.Contains(lastSettingsData, `"theme":"`+theme+`"`)
			mu.Unlock()
			if ok || time.Now().After(deadline) {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if !ok {
			mu.Lock()
			got := lastSettingsData
			mu.Unlock()
			if len(got) > 160 {
				got = got[:160]
			}
			t.Fatalf("PUT %d (theme=%s): settings_changed never carried the new theme (last=%q)", i, theme, got)
		}
	}

	// Storm B part 2: 48 direct broadcasts (unthrottled by design).
	for i := 0; i < 48; i++ {
		s.sse.NotifySettingsChanged(model.Settings{})
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond) // drain

	cancel() // end the stream; Read returns an error
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("counting reader did not finish after cancel")
	}

	mu.Lock()
	defer mu.Unlock()
	t.Logf("STREAM: %d total bytes; frame counts %v", totalBytes, eventCount)
	if eventCount["hello"] != 1 {
		t.Errorf("hello frames = %d, want 1", eventCount["hello"])
	}
	if eventCount["snapshot"] != 1 {
		t.Errorf("snapshot frames = %d, want exactly 1 (snapshot must not be re-pushed periodically)", eventCount["snapshot"])
	}
	// 预算按风暴的实测墙钟时长推导,而非名义 ~1.1s。帧数模型(onGenericEvent
	// 的直通路径):每个 250ms 节流窗口产生 2 帧——直通时先排空上一窗口合并
	// 槽的帧(S1 顺序保证:旧槽帧必须先于直通帧送达),再广播直通帧;风暴结束
	// 后合并槽再排空 1 帧(尾帧)。即 frames ≈ 2×floor(时长/250ms)+2。
	// -race 与高负载拉长每次迭代耗时、把风暴时长拉出更多窗口:实测 -race 下
	// 风暴 1.58s → 14 帧(= 2×6+2,分毫不差),旧的固定 [1,12] 预算(按名义
	// 1.1s 的 ~10 帧标定)确定性失败。被守护的性质是「折叠」本身:合并失效
	// 时帧数会冲向 200,远超任何合理预算。+2 = 尾帧/50ms flush tick 量化/
	// 边界舍入余量。
	throttleWindows := int(stormElapsed.Milliseconds() / sseThrottle.Milliseconds())
	maxFrames := 2*throttleWindows + 4
	if n := eventCount["requests"]; n < 1 || n > maxFrames {
		t.Errorf("requests frames = %d for 200 events over %v — budget is [1,%d] (2 per throttle window + tail)",
			n, stormElapsed.Round(10*time.Millisecond), maxFrames)
	}
	if n := eventCount["settings_changed"]; n != 50 {
		t.Errorf("settings_changed frames = %d, want 50 (2 PUT + 48 direct; unthrottled by design)", n)
	}
	if totalBytes > 2*1024*1024 {
		t.Errorf("stream pushed %d bytes — unbounded growth?", totalBytes)
	}
}
