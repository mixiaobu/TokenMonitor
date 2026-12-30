// NIC-address cache + loopback latency probe (PHASE3.5 §八).
//
// The settings cold endpoint used to cost ~733ms because every GET /settings
// ran OS adapter enumeration (config.RefreshNetwork) inside the request path.
// This file splits that work out:
//
//   - netCache holds the last enumeration OUTSIDE the config-store lock, with
//     a TTL; GET /settings overlays the cached block and triggers a background
//     refresh when it is missing/stale — the request path never enumerates.
//   - The manual endpoint (GET /api/v1/settings/network?refresh=1) waits a
//     bounded time for one enumeration (single-flight) and always has a
//     stale-but-present fallback to serve.
//   - latencyProbe measures loopback P50/P95 against the built-in service
//     itself, in the background, decoupled from every data endpoint.
package api

import (
	"io"
	"math"
	"net/http"
	"sort"
	"sync"
	"time"

	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
)

// netTTL is how long a NIC-address snapshot stays "fresh" (PHASE3.5 §八:
// 缓存有效期). Stale snapshots are still served (never blank the settings
// page) but trigger a background refresh.
const netTTL = 5 * time.Minute

// netSnap is one completed enumeration result.
type netSnap struct {
	net       model.NetworkConfig
	fetchedAt int64 // unix ms
}

// netCache caches network-address enumeration off the config-store lock.
// config.Store keeps its own in-memory copy (refreshed by Load/ApplyPatch);
// this cache exists so READ endpoints can serve addresses without enumerating
// and so the manual endpoint has a single-flight + TTL policy of its own.
type netCache struct {
	cfg        *config.Store
	mu         sync.Mutex
	snap       *netSnap
	refreshing bool
	doneCh     chan struct{} // closed when the in-flight refresh finishes
	gen        int64         // bumped by seed(): in-flight results from an older generation are discarded
}

func newNetCache(cfg *config.Store) *netCache { return &netCache{cfg: cfg} }

// seed installs an already-computed enumeration snapshot (used by PUT
// /settings: ApplyPatch returns the freshly enumerated network block, so the
// cache is seeded with it instead of paying a second enumeration). Bumping
// gen makes any in-flight background refresh stale: its result is discarded
// instead of overwriting the seeded (newer) snapshot with an older port
// enumeration that raced the patch.
func (c *netCache) seed(net model.NetworkConfig) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	c.snap = &netSnap{net: net, fetchedAt: time.Now().UnixMilli()}
}

// snapshot returns the latest snapshot (possibly stale) and whether it is
// fresh (within netTTL). never blocks.
func (c *netCache) snapshot() (*netSnap, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.snap == nil {
		return nil, false
	}
	fresh := time.Now().UnixMilli()-c.snap.fetchedAt < int64(netTTL.Milliseconds())
	return c.snap, fresh
}

// isRefreshing reports whether an enumeration is currently in flight.
func (c *netCache) isRefreshing() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refreshing
}

// overlay merges cached address fields into s (the cheap Cfg.Get() result).
// LocalURLs/LanURLs/Interfaces/Addresses/Recommended are computed fields —
// Get() leaves them at their last in-memory values; the cache (when present)
// is newer, so it wins. Returns the (possibly unchanged) settings.
func (c *netCache) overlay(s model.Settings) model.Settings {
	snap, _ := c.snapshot()
	if snap == nil {
		return s
	}
	s.Network.LocalURLs = snap.net.LocalURLs
	s.Network.LanURLs = snap.net.LanURLs
	s.Network.Interfaces = snap.net.Interfaces
	s.Network.Addresses = snap.net.Addresses
	s.Network.Recommended = snap.net.Recommended
	return s
}

// ensureFresh starts a background refresh when the snapshot is missing or
// stale. Never blocks; safe to call on every GET /settings.
func (c *netCache) ensureFresh(cfg *config.Store) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refreshing {
		return
	}
	if c.snap != nil && time.Now().UnixMilli()-c.snap.fetchedAt < int64(netTTL.Milliseconds()) {
		return
	}
	c.startRefreshLocked(cfg)
}

// refreshNow performs one enumeration synchronously (single-flight: joins an
// in-flight one) with a bounded wait; returns the snapshot to serve, whether
// it is fresh, and whether the wait timed out (stale fallback served).
func (c *netCache) refreshNow(cfg *config.Store, wait time.Duration) (*netSnap, bool, bool) {
	if snap, fresh := c.snapshot(); fresh {
		return snap, true, false
	}
	c.mu.Lock()
	if c.refreshing {
		ch := c.doneCh
		c.mu.Unlock()
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-ch:
			snap, fresh := c.snapshot()
			if snap == nil {
				return nil, false, true
			}
			return snap, fresh, false
		case <-timer.C:
			snap, _ := c.snapshot()
			return snap, false, true // stale fallback (may be nil on first ever call)
		}
	}
	c.startRefreshLocked(cfg)
	c.mu.Unlock()
	// We started it ourselves: wait (bounded) for our own result.
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-c.doneChanSnapshot():
		snap, fresh := c.snapshot()
		if snap == nil {
			return nil, false, true
		}
		return snap, fresh, false
	case <-timer.C:
		snap, _ := c.snapshot()
		return snap, false, true
	}
}

// doneChanSnapshot returns the current in-flight done channel (caller holds
// or has just released c.mu; only used internally right after
// startRefreshLocked, which guarantees refreshing==true).
func (c *netCache) doneChanSnapshot() chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.doneCh
}

// startRefreshLocked launches the enumeration goroutine. Caller holds c.mu.
func (c *netCache) startRefreshLocked(cfg *config.Store) {
	c.refreshing = true
	ch := make(chan struct{})
	c.doneCh = ch
	gen := c.gen
	go func() {
		defer close(ch)
		// GetWithNetwork: cheap locked read → enumeration OUTSIDE the store
		// lock (config.go) → returns the enriched copy. ~700ms cold on
		// Windows; runs here, never on a request path.
		s := cfg.GetWithNetwork()
		c.mu.Lock()
		if c.gen == gen { // a seed() bumped gen → this result is stale, discard
			c.snap = &netSnap{net: s.Network, fetchedAt: time.Now().UnixMilli()}
		}
		c.refreshing = false
		c.mu.Unlock()
	}()
}

// ---------------------------------------------------------------------------
// Loopback latency probe (PHASE3.5 §八: net_latency P50/P95)
// ---------------------------------------------------------------------------

// latencyProbeSamples is how many sequential GETs one probe run performs
// (enough for a stable P50/P95 at loopback scale; ~10×a few ms total).
const latencyProbeSamples = 10

// netProbeInterval is the background re-probe cadence (PHASE3.5 §八). The
// first run is triggered lazily on the first settings read (the listener is
// only up once a request can be served), then this ticker keeps the number
// fresh for the settings page.
const netProbeInterval = 30 * time.Second

// latencyProbe measures the round-trip of the built-in service itself
// (127.0.0.1:<port>/api/v1/health) — the number the settings page shows as
// 「本机接口延迟」. Runs in the background; never blocks an endpoint.
type latencyProbe struct {
	url      string        // "" = probe disabled (tests without a listener)
	interval time.Duration // background re-probe cadence

	mu       sync.Mutex
	result   *model.NetLatencyInfo
	running  bool
	doneCh   chan struct{}
	refreshC chan struct{} // manual re-probe request (buffered 1)
	stopC    chan struct{}
	stopped  bool
}

func newLatencyProbe(url string, interval time.Duration) *latencyProbe {
	return &latencyProbe{
		url:      url,
		interval: interval,
		doneCh:   make(chan struct{}),
		refreshC: make(chan struct{}, 1),
		stopC:    make(chan struct{}),
	}
}

// start launches the probe goroutine (idempotent). It probes immediately,
// then re-probes on the configured interval until Stop.
func (p *latencyProbe) start() {
	p.mu.Lock()
	if p.running || p.url == "" {
		p.mu.Unlock()
		return
	}
	p.running = true
	p.mu.Unlock()
	go p.loop()
}

// Stop halts the probe loop (app shutdown).
func (p *latencyProbe) Stop() {
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return
	}
	p.stopped = true
	close(p.stopC)
	p.mu.Unlock()
}

// RefreshNow requests one extra probe run (manual refresh button). Non-blocking;
// coalesces when a run is already in flight.
func (p *latencyProbe) RefreshNow() {
	select {
	case p.refreshC <- struct{}{}:
	default:
	}
}

func (p *latencyProbe) loop() {
	client := &http.Client{Timeout: 2 * time.Second}
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()
	p.runOnce(client)
	for {
		select {
		case <-p.stopC:
			return
		case <-ticker.C:
			p.runOnce(client)
		case <-p.refreshC:
			p.runOnce(client)
		}
	}
}

func (p *latencyProbe) runOnce(client *http.Client) {
	latMs := make([]float64, 0, latencyProbeSamples)
	for i := 0; i < latencyProbeSamples; i++ {
		t0 := time.Now()
		resp, err := client.Get(p.url)
		if err != nil {
			continue // sample failed — skipped, not counted
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 500 {
			latMs = append(latMs, float64(time.Since(t0).Microseconds())/1000.0)
		}
	}
	if len(latMs) == 0 {
		return // keep the previous result when every sample failed
	}
	sort.Float64s(latMs)
	res := &model.NetLatencyInfo{
		P50Ms:      round2(nearestRank(latMs, 0.50)),
		P95Ms:      round2(nearestRank(latMs, 0.95)),
		Samples:    len(latMs),
		MeasuredAt: time.Now().UnixMilli(),
	}
	p.mu.Lock()
	p.result = res
	p.mu.Unlock()
}

// Result returns the latest probe result (nil until the first run lands).
func (p *latencyProbe) Result() *model.NetLatencyInfo {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.result == nil {
		return nil
	}
	cp := *p.result
	return &cp
}

// WaitResult blocks until at least one result exists or wait elapses.
// Used by the manual settings/network endpoint so ?refresh=1 can report a
// fresh measurement instead of the stale one.
func (p *latencyProbe) WaitResult(wait time.Duration) *model.NetLatencyInfo {
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		if r := p.Result(); r != nil {
			return r
		}
		select {
		case <-deadline.C:
			return nil
		case <-time.After(20 * time.Millisecond):
			// poll cadence; the probe is ~10 samples × loopback latency
		}
	}
}

// WaitFreshResult blocks until a result with MeasuredAt != prevAt exists or
// wait elapses (returns the latest result either way, possibly stale). Used by
// GET /settings/network?refresh=1 to report the NEW probe measurement.
func (p *latencyProbe) WaitFreshResult(prevAt int64, wait time.Duration) *model.NetLatencyInfo {
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		if r := p.Result(); r != nil && r.MeasuredAt != prevAt {
			return r
		}
		select {
		case <-deadline.C:
			return p.Result()
		case <-time.After(20 * time.Millisecond):
			// poll cadence; the probe is ~10 samples × loopback latency
		}
	}
}

// nearestRank returns the nearest-rank percentile of a sorted slice
// (ceil(p·n)-th value, 1-based; n≥1).
func nearestRank(sorted []float64, p float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	rank := int(math.Ceil(p * float64(n)))
	if rank < 1 {
		rank = 1
	}
	if rank > n {
		rank = n
	}
	return sorted[rank-1]
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
