package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/model"
)

// SSEHub fans collector events out to SSE clients (contract §2).
//
// Design rules (task + contract):
//   - every client owns a buffered channel; a slow client has frames dropped
//     for it instead of blocking the hub;
//   - a new connection immediately receives hello + snapshot;
//   - a `: ping` comment line goes out every 15s;
//   - same-type events are throttled to at most one per 250ms: the first
//     passes immediately, later ones are coalesced (latest wins) and flushed
//     when the window elapses, so the final state is never lost.
type SSEHub struct {
	mu        sync.Mutex
	clients   map[chan []byte]struct{}
	closed    bool
	intervals func() (int, int)
	// demoMode reports the current data source for the hello frame (phase 2:
	// demo_mode is no longer statically true). Nil means "unknown" → false.
	demoMode func() bool
	snapshot func() any
	// usageRevision feeds the hello frame's usage_revision (v1.0.1 契约 §2):
	// clients baseline their revision filter from it after (re)connect.
	// Nil → 0. Set once at wiring, read by connection goroutines.
	usageRevision func() int64
	// pingInterval is the heartbeat cadence. Defaults to ssePingInterval
	// (15s, contract §2); tests shorten it to observe heartbeats quickly.
	// Assigned at construction (and by same-package tests before the first
	// connection); read by every connection goroutine afterwards.
	pingInterval time.Duration

	// throttle state (guarded by mu)
	lastEmit map[string]time.Time
	pend     map[string][]byte
	pendAt   map[string]time.Time

	quit      chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
}

const (
	sseThrottle     = 250 * time.Millisecond
	sseClientBuffer = 64
	ssePingInterval = 15 * time.Second
	sseFlushTick    = 50 * time.Millisecond
)

// NewSSEHub builds a hub. intervals feeds the hello payload; demoMode reports
// the hello frame's demo_mode (nil → false, phase-2 production default);
// snapshot feeds the per-connection snapshot event (contract §2).
func NewSSEHub(intervals func() (int, int), demoMode func() bool, snapshot func() any) *SSEHub {
	h := &SSEHub{
		clients:   map[chan []byte]struct{}{},
		intervals: intervals,
		demoMode:  demoMode,
		snapshot:  snapshot,
		lastEmit:  map[string]time.Time{},
		pend:      map[string][]byte{},
		pendAt:    map[string]time.Time{},
		quit:      make(chan struct{}),
	}
	h.pingInterval = ssePingInterval
	h.wg.Add(1)
	go h.flushLoop()
	return h
}

// SetUsageRevisionProvider wires the hello frame's usage_revision source
// (v1.0.1 契约 §2): the current revision of the usageevent counter. Clients
// use it as the baseline for discarding stale/out-of-order usage_updated
// events after (re)connect. Nil-safe: without a provider hello reports 0.
func (h *SSEHub) SetUsageRevisionProvider(f func() int64) {
	h.mu.Lock()
	h.usageRevision = f
	h.mu.Unlock()
}

// flushLoop releases coalesced events once their 250ms window elapsed.
func (h *SSEHub) flushLoop() {
	defer h.wg.Done()
	t := time.NewTicker(sseFlushTick)
	defer t.Stop()
	for {
		select {
		case <-h.quit:
			return
		case <-t.C:
			h.flushPending()
		}
	}
}

func (h *SSEHub) flushPending() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	now := time.Now()
	var frames [][]byte
	for typ, at := range h.pendAt {
		if now.Sub(at) >= sseThrottle {
			if f, ok := h.pend[typ]; ok {
				frames = append(frames, f)
			}
			h.lastEmit[typ] = now
			delete(h.pend, typ)
			delete(h.pendAt, typ)
		}
	}
	clients := h.clientListLocked()
	// S1 (phase 5 review): broadcast UNDER mu. Sends are non-blocking
	// (select+default), so holding mu cannot deadlock, and Shutdown closes the
	// client channels in the SAME critical section as h.closed — a broadcast
	// either ran before the close or observes closed=true, so "send on closed
	// channel" is impossible.
	for _, f := range frames {
		h.broadcastLocked(clients, f)
	}
	h.mu.Unlock()
}

// ServeHTTP implements GET /api/v1/events.
func (h *SSEHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ch := make(chan []byte, sseClientBuffer)
	// S2 (phase 5 review): refuse registration once the hub is shut down —
	// the old code orphaned the channel in a map nobody closes again, keeping
	// the connection goroutine alive until the client hung up.
	if !h.register(ch) {
		http.Error(w, "SSE hub closed", http.StatusServiceUnavailable)
		return
	}
	defer h.unregister(ch)

	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()

	// Connection immediately receives hello + snapshot (contract §2).
	engineMS, hardwareMS := 0, 0
	if h.intervals != nil {
		engineMS, hardwareMS = h.intervals()
	}
	demo := false
	if h.demoMode != nil {
		demo = h.demoMode()
	}
	h.mu.Lock()
	usageRev := h.usageRevision
	h.mu.Unlock()
	rev := int64(0)
	if usageRev != nil {
		rev = usageRev()
	}
	hello := map[string]any{
		"server_time":          time.Now().UnixMilli(),
		"demo_mode":            demo,
		"engine_interval_ms":   engineMS,
		"hardware_interval_ms": hardwareMS,
		"usage_revision":       rev,
	}
	if data, err := json.Marshal(hello); err == nil {
		_, _ = fmt.Fprint(w, encodeFrame("hello", data))
	}
	if h.snapshot != nil {
		if data, err := json.Marshal(h.snapshot()); err == nil {
			_, _ = fmt.Fprint(w, encodeFrame("snapshot", data))
		}
	}
	_ = rc.Flush()

	ping := time.NewTicker(h.pingInterval)
	defer ping.Stop()
	for {
		select {
		case frame, ok := <-ch:
			if !ok {
				return
			}
			if _, err := fmt.Fprint(w, string(frame)); err != nil {
				return
			}
			_ = rc.Flush()
		case <-ping.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			_ = rc.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

// OnCollectorEvent implements collector.Listener: throttled broadcast.
func (h *SSEHub) OnCollectorEvent(ev collector.Event) {
	data, err := json.Marshal(ev.Data)
	if err != nil {
		return
	}
	frame := []byte(encodeFrame(ev.Type, data))
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	now := time.Now()
	if last, ok := h.lastEmit[ev.Type]; ok && now.Sub(last) < sseThrottle {
		// Coalesce: keep the latest frame of this type until the window ends.
		h.pend[ev.Type] = frame
		h.pendAt[ev.Type] = now
		h.mu.Unlock()
		return
	}
	h.lastEmit[ev.Type] = now
	clients := h.clientListLocked()
	// S1: broadcast under mu (see flushPending for the invariant).
	h.broadcastLocked(clients, frame)
	h.mu.Unlock()
}

// NotifySettingsChanged broadcasts settings_changed (contract §2). Not
// throttled — it follows a user action and must land immediately.
func (h *SSEHub) NotifySettingsChanged(s model.Settings) {
	data, err := json.Marshal(map[string]any{"settings": s})
	if err != nil {
		return
	}
	frame := []byte(encodeFrame("settings_changed", data))
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.lastEmit["settings_changed"] = time.Now()
	clients := h.clientListLocked()
	// S1: broadcast under mu (see flushPending for the invariant).
	h.broadcastLocked(clients, frame)
	h.mu.Unlock()
}

// NotifyRelisten broadcasts relisten (phase 5 task 4): the built-in HTTP
// service is moving to a new listen address (PUT /settings changed
// network.port / network.bind_address and the hot re-listen succeeded).
// Clients on the OLD address receive this frame while the old server is
// still draining, so they can reconnect to base_url instead of dying on a
// closed socket. Not throttled — it follows a user action.
//
// Payload: {"addr":"host:port","base_url":"http://host:port"}. The addr is
// a JoinHostPort form, so IPv6 hosts keep their brackets.
//
// base_url is the LOCAL view of the new origin (baseURLFromAddr): a wildcard
// bind maps to 127.0.0.1 because the desktop window lives on this machine
// and dials the absolute base_url. It is NOT a universal connect target —
// LAN clients must KEEP their own page hostname and adopt only the new PORT
// from addr (frontend/src/api/sse.ts does exactly that: same-origin
// re-derivation + navigation for plain browsers, absolute base_url for the
// Wails window). See newCORSHandler in server.go for the matching story.
func (h *SSEHub) NotifyRelisten(newAddr string) {
	// Canonicalize the origin the same way index.html injection does
	// (baseURLFromAddr): a wildcard bind (0.0.0.0/::) becomes 127.0.0.1 so the
	// reconnecting EventSource dials a routable loopback origin, not 0.0.0.0.
	baseURL := baseURLFromAddr(newAddr)
	if baseURL == "" {
		baseURL = "http://" + newAddr
	}
	data, err := json.Marshal(map[string]any{
		"addr":     newAddr,
		"base_url": baseURL,
	})
	if err != nil {
		return
	}
	frame := []byte(encodeFrame("relisten", data))
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.lastEmit["relisten"] = time.Now()
	clients := h.clientListLocked()
	// S1: broadcast under mu (see flushPending for the invariant).
	h.broadcastLocked(clients, frame)
	h.mu.Unlock()
}

// Shutdown closes the hub: pending frames are dropped and every client
// channel is closed so connection goroutines exit.
func (h *SSEHub) Shutdown() {
	h.closeOnce.Do(func() {
		close(h.quit)
		h.mu.Lock()
		h.closed = true
		clients := h.clientListLocked()
		h.clients = map[chan []byte]struct{}{}
		// S1 (phase 5 review): closing the channels INSIDE the mu critical
		// section makes `closed` and the channel states one atomic transition.
		// The old code closed them after unlocking: an event handler could copy
		// the client list, get descheduled, and then send on an already-closed
		// channel → panic: send on closed channel (reachable in production —
		// collector events arrive ~1/s and overlap any shutdown window).
		for _, ch := range clients {
			close(ch)
		}
		h.mu.Unlock()
		h.wg.Wait()
	})
}

// ClientCount returns the number of connected clients (tests).
func (h *SSEHub) ClientCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

// register adds a client channel and reports whether the hub accepted it
// (false = already shut down; S2: ServeHTTP must then drop the connection
// instead of parking the channel in a dead map).
func (h *SSEHub) register(ch chan []byte) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	h.clients[ch] = struct{}{}
	return true
}

func (h *SSEHub) unregister(ch chan []byte) {
	h.mu.Lock()
	delete(h.clients, ch)
	h.mu.Unlock()
}

// clientListLocked snapshots the client set. Caller holds mu.
func (h *SSEHub) clientListLocked() []chan []byte {
	out := make([]chan []byte, 0, len(h.clients))
	for ch := range h.clients {
		out = append(out, ch)
	}
	return out
}

// broadcastLocked sends one frame to every client; slow clients drop frames
// instead of blocking the hub.
func (h *SSEHub) broadcastLocked(clients []chan []byte, frame []byte) {
	for _, ch := range clients {
		select {
		case ch <- frame:
		default: // slow client: drop
		}
	}
}

// encodeFrame builds one SSE frame: "event: <name>\ndata: <json>\n\n".
func encodeFrame(name string, data []byte) string {
	return "event: " + name + "\ndata: " + string(data) + "\n\n"
}
