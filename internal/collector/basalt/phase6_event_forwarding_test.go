// Phase 6 event-forwarding fix (F part1 KNOWN_BUG #1/#2 root cause).
//
// The internal freshness loop (collector.go Start) ticks every 100ms after a
// 200ms grace, while the hub ticks on the engine interval. At the production
// default (engine_interval=2000ms) the internal loop's first tick ALWAYS beats
// the hub's first tick — and the pre-fix Tick advanced the emission
// bookkeeping (lastEngineSig / reqChanged / lastHWEvent) no matter who called
// it, then the internal loop DROPPED the returned events ("Events are
// intentionally dropped here" — collector.go). Net effect in production: the
// hub saw an unchanged signature on its own tick and emitted NOTHING — every
// engine transition (rebuild offline/online, crash/recover), every requests
// event and every throughput point died in the internal loop's drop.
//
// The Phase 5 Mode B test missed this because it runs the hub at 50ms — the
// hub wins the fetch race there, so its Tick returned the events itself.
// These tests run the hub at 400ms (> the 200ms loopStartGrace): the internal
// loop wins every fetch race, exactly like production. They are RED against
// the pre-fix Tick and GREEN with forward-gated bookkeeping.
package basalt

import (
	"context"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
)

// countType returns how many events of one type the recording listener has.
func countType(l *recordingListener, typ string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, ev := range l.events {
		if ev.Type == typ {
			n++
		}
	}
	return n
}

// TestPhase6ProductionTimingRebuildForwardsEngineEvents: hub at 400ms
// (internal loop wins the first-fetch race, as at the production 2000ms
// default) + the exact part1 scenario: live engine → PUT dead URL (rebuild) →
// engine recovers (rebuild). The listener — the SSE hub's position — must see
// online=true, then online=false after the first rebuild, then online=true
// after the second.
func TestPhase6ProductionTimingRebuildForwardsEngineEvents(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	l := &recordingListener{}

	hub := collector.NewCollectorHub(newTestCollector(t, fe, db))
	hub.AddListener(l)
	hub.Start(context.Background(), func() (int, int) { return 400, 50 })
	defer hub.Stop()

	// Phase 1: initial connect.
	got := l.engineEventsAfter(t, 0, 5*time.Second)
	if len(got) == 0 {
		t.Fatalf("no engine event after hub.Start at 400ms — the internal loop " +
			"(200ms grace) consumed the startup signature and dropped the event; " +
			"SSE clients would hang on the startup snapshot (F KNOWN_BUG root cause)")
	}
	if !got[0].Online {
		t.Errorf("phase 1: first engine event Online=false against a live engine: %+v", got[0])
	}

	// Phase 2: engine down + rebuild (the part1 ④ scenario).
	mark := func() int {
		l.mu.Lock()
		defer l.mu.Unlock()
		return len(l.events)
	}()
	fe.SetDown(true)
	hub.SetCollector(newTestCollector(t, fe, db))

	got = l.engineEventsAfter(t, mark, 5*time.Second)
	if len(got) == 0 {
		t.Fatalf("rebuild against a dead engine emitted NO engine event at 400ms " +
			"hub cadence — the UI top bar would stay 'engine online' forever " +
			"(F KNOWN_BUG #1, live-reproduced by probe-offline-engine-events)")
	}
	if got[0].Online {
		t.Errorf("phase 2: first engine event after rebuild Online=true against a dead engine: %+v", got[0])
	}
	if got[0].LastError == nil || *got[0].LastError == "" {
		t.Errorf("phase 2: offline event must carry LastError, got nil")
	}

	// Phase 3: engine recovers + rebuild (the part1 ⑤ scenario).
	mark2 := func() int {
		l.mu.Lock()
		defer l.mu.Unlock()
		return len(l.events)
	}()
	fe.SetDown(false)
	hub.SetCollector(newTestCollector(t, fe, db))

	got = l.engineEventsAfter(t, mark2, 5*time.Second)
	if len(got) == 0 {
		t.Fatalf("rebuild against a recovered engine emitted NO engine event — " +
			"the UI top bar would never come back online (F KNOWN_BUG #2)")
	}
	if !got[0].Online {
		t.Errorf("phase 3: first engine event after recovery-rebuild Online=false: %+v (LastError=%v)",
			got[0], lastErrorString(got[0]))
	}
}

// TestPhase6ProductionTimingForwardsThroughputAndRequests: same production
// timing, NO rebuild — a live engine must still push throughput and requests
// events to listeners. Pre-fix the internal loop won every /metrics fetch and
// dropped both event classes (throughput came from pollMetrics' return,
// requests from the reqChanged consumption) — the live chart/tables only ever
// refreshed via REST refetches.
func TestPhase6ProductionTimingForwardsThroughputAndRequests(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	l := &recordingListener{}

	hub := collector.NewCollectorHub(newTestCollector(t, fe, db))
	hub.AddListener(l)
	hub.Start(context.Background(), func() (int, int) { return 400, 50 })
	defer hub.Stop()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if countType(l, "throughput") > 0 && countType(l, "requests") > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if n := countType(l, "throughput"); n == 0 {
		t.Errorf("no throughput event forwarded at 400ms hub cadence — the " +
			"internal loop's fetches dropped the ring points (live chart dead)")
	}
	if n := countType(l, "requests"); n == 0 {
		t.Errorf("no requests event forwarded at 400ms hub cadence — reqChanged " +
			"was consumed and dropped by the internal loop")
	}
	// Bounded-cadence sanity: a few seconds at 400ms must not produce an
	// unbounded event storm (steady state → engine events stay rare).
	if n := countType(l, "engine"); n > 6 {
		t.Errorf("engine event storm at steady state: %d events (want ≤ 6)", n)
	}
}
