// NIC-address cache.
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
package api

import (
	"sync"
	"time"

	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
)

// netTTL is how long a NIC-address snapshot stays "fresh" (缓存有效期).
// Stale snapshots are still served (never blank the settings page) but
// trigger a background refresh.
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
