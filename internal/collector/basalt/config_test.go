// Scenarios 24–28 (contract §7 配置): interval hot-update, mode switch
// (demo↔basalt collector rebuild via CollectorHub.SetCollector), multi-client
// shared collection (single-flight), duplicate-snapshot idempotency, and
// non-uniform sampling with a monotonic-clock guard.
//
// Scenarios 24/25/26 are Mode B: the collector is driven with REAL time
// (c.Tick(time.Now())) because interval gating compares fetchedAt anchors
// against the `now` passed to Tick — a synthetic clock would freeze the gate.
// Scenarios 27/28 stay in Mode A (synthetic clock) and additionally probe the
// backwards-jump / non-uniform-interval paths (dueLocked resync, D's rate
// guards).

package basalt

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/collector/mock"
)

// ---------------------------------------------------------------------------
// Real-time driving helper (Mode B)
// ---------------------------------------------------------------------------

// driveRealTime calls c.Tick(time.Now()) in a loop (~5ms cadence) for d.
// Used where the interval gate must see wall-clock progression.
func driveRealTime(t *testing.T, c collector.Collector, d time.Duration) {
	t.Helper()
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			c.Tick(time.Now())
			time.Sleep(5 * time.Millisecond)
		}
	}()
	time.Sleep(d)
	close(stop)
	<-done
}

// ---------------------------------------------------------------------------
// Scenario 24: 频率修改热更新 (SetIntervals)
// ---------------------------------------------------------------------------

// Contract §1/§7-24: collection intervals are hot-updatable — SetIntervals
// takes effect on subsequent ticks WITHOUT restarting the collector. The
// engine interval gates /metrics fetch frequency (polling.go dueLocked);
// default 1000ms (Options zero → default).
func TestScenario24_IntervalHotUpdate(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	c := newTestCollector(t, fe, db)
	startCollector(t, c)

	// Phase 1: default engine interval (1000ms). In 1250ms of real-time
	// driving: first tick fetches (zero anchor), one more at ≥1000ms → 2.
	driveRealTime(t, c, 1250*time.Millisecond)
	hitsA := fe.Hits("/metrics")
	if hitsA < 1 || hitsA > 3 {
		t.Errorf("phase 1 (default 1000ms interval): /metrics hits = %d in 1250ms, want 1..3", hitsA)
	}
	if st := c.EngineStatus(); !st.Online {
		t.Fatalf("phase 1: engine not online (LastError=%q)", lastErrorString(st))
	}

	// Hot-update to 200ms engine / 500ms hardware — no restart.
	c.SetIntervals(collector.Intervals(func() (int, int) { return 200, 500 }))
	fe.ResetHits()

	driveRealTime(t, c, 1250*time.Millisecond)
	hitsB := fe.Hits("/metrics")
	// ~6 expected (200ms cadence); generous bounds catch both failure modes:
	// still-gated-at-1000ms (≤2) and hot-update ignored entirely.
	if hitsB < 4 || hitsB > 12 {
		t.Errorf("phase 2 (hot-updated 200ms interval): /metrics hits = %d in 1250ms, want 4..12 — SetIntervals did not take effect", hitsB)
	}

	// Hardware interval hot-update must not disturb engine polling; the
	// collector stays online and keeps serving state throughout.
	requireOnline(t, c)
	if got := len(c.RequestList()); got != 0 {
		t.Errorf("idle RequestList len = %d, want 0", got)
	}

	// Invalid provider values (0,0) are ignored (polling.go: e>0||h>0 gate) —
	// the last valid 200ms interval must remain in force.
	c.SetIntervals(collector.Intervals(func() (int, int) { return 0, 0 }))
	fe.ResetHits()
	driveRealTime(t, c, 650*time.Millisecond)
	hitsC := fe.Hits("/metrics")
	if hitsC < 2 || hitsC > 6 {
		t.Errorf("after (0,0) provider: /metrics hits = %d in 650ms, want 2..6 (200ms interval must persist)", hitsC)
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// Scenario 25: 模式切换 (demo↔basalt 重建 — CollectorHub.SetCollector)
// ---------------------------------------------------------------------------

// countingListener records collector events for the switch assertion.
type countingListener struct {
	mu  sync.Mutex
	n   int
	typ map[string]int
}

func (l *countingListener) OnCollectorEvent(ev collector.Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.n++
	if l.typ == nil {
		l.typ = map[string]int{}
	}
	l.typ[ev.Type]++
}

func (l *countingListener) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.n
}

func (l *countingListener) countType(typ string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.typ[typ]
}

// Contract §7-25: mode switch rebuilds the collector — the hub stops the old
// collector, resets its cached snapshot, and drives the new one with the same
// parameters. SwapCollector 未归主代理;SetCollector(collector.go:212) is the
// ready wiring, so this test drives the rebuild through it.
func TestScenario25_ModeSwitchRebuild(t *testing.T) {
	db := newTestDB(t)
	fe := newFakeEngine(t)

	// Phase 1: demo (mock) collector drives the hub.
	mock := mock.New(db, 42)
	hub := collector.NewCollectorHub(mock)
	lis := &countingListener{}
	hub.AddListener(lis)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hub.Start(ctx, collector.Intervals(func() (int, int) { return 100, 200 }))
	defer hub.Stop()

	// The mock collector must never touch the fake engine.
	time.Sleep(300 * time.Millisecond)
	if n := fe.Hits("/metrics"); n != 0 {
		t.Errorf("fake-engine hits during mock phase = %d, want 0 (mock must not poll fe)", n)
	}
	eventsBefore := lis.count()

	// Phase 2: rebuild — swap in the basalt collector against the fake engine.
	// SetCollector stops the old collector, resets the snapshot, restarts the
	// loop with the same intervals.
	bc := newTestCollector(t, fe, db)
	hub.SetCollector(bc)

	deadline := time.Now().Add(10 * time.Second)
	var st = hub.EngineStatus()
	for time.Now().Before(deadline) {
		st = hub.EngineStatus()
		if st.Online && st.Model != nil && *st.Model == fixtureModel && fe.Hits("/metrics") > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !st.Online {
		t.Fatalf("after switch: hub engine not online (LastError=%q)", lastErrorString(st))
	}
	if st.Model == nil || *st.Model != fixtureModel {
		t.Errorf("after switch: hub Model = %v, want %q (basalt collector data, not stale mock cache)",
			derefStr(st.Model), fixtureModel)
	}
	// The hub cache must now carry basalt data (snapshot reset + refill),
	// not the mock's demo state. The cache is refilled by cacheSnapshot only
	// when Tick returns events, so it lags the live EngineStatus by up to one
	// tick — wait for the refill rather than sampling once. Phase 3.5 added
	// pollMonitor inside Tick, widening the [pollMetrics sets Model →
	// cacheSnapshot] window; a single read raced the refill under load
	// (flaky under `go test ./...` / -count=10, green at -p 1).
	cacheDeadline := time.Now().Add(10 * time.Second)
	snap := hub.Snapshot()
	for time.Now().Before(cacheDeadline) {
		snap = hub.Snapshot()
		if snap.Engine.Model != nil && *snap.Engine.Model == fixtureModel {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if snap.Engine.Model == nil || *snap.Engine.Model != fixtureModel {
		t.Errorf("hub snapshot Model = %v, want %q after rebuild", derefStr(snap.Engine.Model), fixtureModel)
	}
	// The basalt collector is live: it polls fe and emits engine events
	// (online transition) through the hub listener.
	if fe.Hits("/metrics") == 0 {
		t.Errorf("fake engine never polled after switch — new collector not driving")
	}
	if lis.count() <= eventsBefore {
		t.Errorf("no new collector events after switch: %d → %d", eventsBefore, lis.count())
	}
	if lis.countType("engine") == 0 {
		t.Errorf("no engine-type events after switch (online transition should emit one)")
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// Scenario 26: 多客户端共享采集(单飞) (multi-client single-flight)
// ---------------------------------------------------------------------------

// Contract §4/§7-26: many clients share ONE collector. Concurrent Tick calls
// (hub loop + internal loop + client-driven ticks) must not multiply engine
// traffic: per-endpoint single-flight (metricsInFlight/slotsInFlight channels,
// waiters re-check due after waking) + interval gating keep fetch frequency
// independent of driver count.
//
// SlotsIntervalMS must be set explicitly: SetIntervals (below) only re-wires
// the engine+hardware intervals, so the constructor default of 1000ms would
// leave /slots gated at ~1 fetch/s — with a ~1s measurement window the second
// fetch lands right at the deadline and a few ms of CPU contention makes it
// miss (the original flake: hits=1 < 2). At 100ms both endpoints are gated at
// ~10 fetches/s and the 2..25 band has real headroom in both directions.
func TestScenario26_MultiClientSingleFlight(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	c := newTestCollectorOpts(t, fe, collectorOpts{DB: db, SlotsIntervalMS: 100})
	startCollector(t, c)
	c.SetIntervals(collector.Intervals(func() (int, int) { return 100, 2000 }))

	const drivers = 4
	var wg sync.WaitGroup
	var panicked int64
	for i := 0; i < drivers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					atomic.AddInt64(&panicked, 1)
					t.Errorf("Tick panicked under concurrency: %v", r)
				}
			}()
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				c.Tick(time.Now())
				time.Sleep(5 * time.Millisecond)
			}
		}()
	}
	wg.Wait()
	if panicked != 0 {
		t.Fatalf("%d driver goroutines panicked", panicked)
	}

	// ~10 fetches/s expected at the 100ms interval, regardless of the 4
	// drivers. Broken single-flight would scale with driver count (≥4×).
	hitsM := fe.Hits("/metrics")
	hitsS := fe.Hits("/slots")
	if hitsM < 2 || hitsM > 25 {
		t.Errorf("/metrics hits with %d concurrent drivers = %d in ~1s, want 2..25 (single-flight/interval gating)", drivers, hitsM)
	}
	if hitsS < 2 || hitsS > 25 {
		t.Errorf("/slots hits with %d concurrent drivers = %d in ~1s, want 2..25", drivers, hitsS)
	}
	// Per-endpoint serialization means at most ~1 in flight globally (metrics
	// and slots never overlap for the same driver); a generous ≤2 still
	// catches uncoordinated fan-out (4+).
	if mi := fe.MaxInflight(); mi > 2 {
		t.Errorf("max concurrent in-flight engine requests = %d, want ≤2 (single-flight broken)", mi)
	}

	requireOnline(t, c)
	if got := len(c.RequestList()); got != 0 {
		t.Errorf("RequestList len = %d, want 0 (idle fixture)", got)
	}
	if rows := requestLogRows(t, db); len(rows) != 0 {
		t.Errorf("request_log rows = %d, want 0 (no completions in fixture)", len(rows))
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// Scenario 27: 重复快照幂等 (duplicate snapshot idempotency)
// ---------------------------------------------------------------------------

// Contract §7-27: re-applying the SAME engine snapshot (re-poll after
// interval elapse, duplicate fetch, hub re-drive) must not duplicate rows,
// display entries, or today usage. The ring-diff dedup keys on request id
// within the instance prefix — a refetched completion is skipped, not
// re-committed.
func TestScenario27_DuplicateSnapshotIdempotent(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	t0 := recentEpoch(-2)
	fe.AddCompletedRequest(metricsRequestEntry("r_0050", 0, t0, 0.5, "stop", 50, 0, 25, 100.0, 50.0, 0.02))

	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)

	driveOnline(t, c, clk)
	rows := driveUntilRows(t, c, clk, db, 1)
	reqsBefore := c.RequestList()
	todayBefore := c.Today()
	hitsBefore := fe.Hits("/metrics")

	// (a) Frozen-clock ticks: gate not due → no refetch → state untouched.
	for i := 0; i < 3; i++ {
		tick(t, c, clk.Now())
	}
	if hits := fe.Hits("/metrics"); hits != hitsBefore {
		t.Errorf("frozen-clock ticks refetched /metrics %d times, want 0 (interval gate)", hits-hitsBefore)
	}

	// (b) Advance past the interval and re-poll the SAME snapshot three
	// times: the completion must not be re-committed.
	for i := 0; i < 3; i++ {
		clk.Advance(2 * time.Second)
		tick(t, c, clk.Now())
	}
	if hits := fe.Hits("/metrics"); hits <= hitsBefore {
		t.Errorf("duplicate-snapshot phase did not refetch /metrics (%d → %d)", hitsBefore, hits)
	}

	after := requestLogRows(t, db)
	if len(after) != len(rows) || len(after) != 1 {
		t.Fatalf("request_log rows after 3 duplicate snapshots = %d, want exactly %d (idempotent)", len(after), len(rows))
	}
	if after[0].ID != rows[0].ID || after[0].TotalTokens != rows[0].TotalTokens {
		t.Errorf("row mutated across duplicate snapshots: %q/%d → %q/%d", rows[0].ID, rows[0].TotalTokens, after[0].ID, after[0].TotalTokens)
	}
	reqsAfter := c.RequestList()
	if len(reqsAfter) != len(reqsBefore) || len(reqsBefore) != 1 {
		t.Fatalf("RequestList len = %d after duplicates, want %d", len(reqsAfter), len(reqsBefore))
	}
	if reqsAfter[0].ID != reqsBefore[0].ID {
		t.Errorf("display id changed across duplicate snapshots: %q → %q", reqsBefore[0].ID, reqsAfter[0].ID)
	}
	todayAfter := c.Today()
	if todayAfter.RequestCount != todayBefore.RequestCount || todayAfter.TotalTokens != todayBefore.TotalTokens {
		t.Errorf("Today changed across duplicate snapshots: %+v → %+v", todayBefore, todayAfter)
	}
	assertNoNegativeSpeeds(t, c)
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// Scenario 28: 非等间隔采样(单调时钟) (non-uniform sampling, monotonic guard)
// ---------------------------------------------------------------------------

// Contract §7-28: sampling gaps are irregular (burst, stall, and even a
// backwards clock jump — VM resume, NTP step). The collector must (a) resync
// on backwards time (dueLocked: now.Before(last) → due), (b) never fabricate
// negative rates from skewed anchors (D's SampleRate + mapping negative
// guards), and (c) never lose or duplicate completed-request rows.
func TestScenario28_NonUniformSampling(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	c := newTestCollector(t, fe, db)
	clk := newClock()
	startCollector(t, c)

	driveOnline(t, c, clk)

	// Irregular cadence: burst, stall, micro-gap, long stall.
	irregular := []time.Duration{
		300 * time.Millisecond,
		2700 * time.Millisecond,
		50 * time.Millisecond,
		5 * time.Second,
	}
	for i, gap := range irregular {
		clk.Advance(gap)
		tick(t, c, clk.Now())
		assertNoNegativeSpeeds(t, c)
		if st := c.EngineStatus(); !st.Online {
			t.Fatalf("irregular gap #%d (%v): engine dropped online (LastError=%q)", i+1, gap, lastErrorString(st))
		}
	}

	// Completions interleaved with the irregular gaps.
	fe.AddCompletedRequest(metricsRequestEntry("r_0201", 0, recentEpoch(-4), 0.6, "stop", 70, 20, 30, 150.0, 60.0, 0.04))
	driveUntilRows(t, c, clk, db, 1)
	clk.Advance(1300 * time.Millisecond)
	tick(t, c, clk.Now())
	fe.AddCompletedRequest(metricsRequestEntry("r_0202", 1, recentEpoch(-2), 0.3, "stop", 40, 0, 15, 80.0, 70.0, 0.02))
	driveUntilRows(t, c, clk, db, 2)

	// Backwards jump (-30s, e.g. NTP step / VM resume): dueLocked resyncs
	// (now.Before(last) → due), the refetch must not yield negative rates
	// and must not duplicate or lose rows.
	clk.Set(clk.Now().Add(-30 * time.Second))
	hitsBefore := fe.Hits("/metrics")
	tick(t, c, clk.Now())
	if hits := fe.Hits("/metrics"); hits <= hitsBefore {
		t.Errorf("backwards-jump tick did not resync /metrics (%d → %d)", hitsBefore, hits)
	}
	requireOnline(t, c)
	assertNoNegativeSpeeds(t, c)
	if rows := requestLogRows(t, db); len(rows) != 2 {
		t.Errorf("rows after backwards jump = %d, want 2 (no loss/duplication from resync)", len(rows))
	}

	// Forward again after the jump: sampling continues cleanly.
	clk.Advance(60 * time.Second)
	tick(t, c, clk.Now())
	fe.AddCompletedRequest(metricsRequestEntry("r_0203", 2, recentEpoch(-1), 0.2, "stop", 25, 5, 10, 60.0, 80.0, 0.01))
	rows := driveUntilRows(t, c, clk, db, 3)
	// Instance anchor = <since>-<commit>-<started> (server started, not the
	// request's own start); the collector PRESERVES the engine's own request
	// number (r_0203), it does not renumber by completion order — that is
	// what makes duplicate-snapshot ids stable (§7-27).
	if want := reqID(fixtureEpoch, fixtureCommit, fixtureEpoch, 203); rows[2].ID != want {
		t.Errorf("third row ID = %q, want %q", rows[2].ID, want)
	}
	assertNoNegativeSpeeds(t, c)
	assertNoPrivacyViolations(t, fe)
}
