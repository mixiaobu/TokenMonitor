// Phase 5 engine-event bug (Agent F part1 KNOWN_BUG #1/#2): after a collector
// rebuild (PUT /settings → ReloadCollector → hub.SetCollector), the FIRST tick
// of the fresh collector must emit an engine event carrying the new connection
// state — online=false when the engine is unreachable, online=true when it
// recovers. F's 06:20 EXE evidence showed neither transition reaching SSE
// clients (the top bar stayed "engine online" forever).
//
// Root-cause trace (current source, polling.go:541-548): a fresh
// BasaltCollector starts with lastEngineSig="" (zero value), so its first Tick
// ALWAYS emits (sig != ""), and a Connecting→Online edge emits regardless.
// These tests pin that contract at two levels:
//
//   - Mode A (manual synchronous ticks): the emission contract itself —
//     first-failure emits offline, first-success emits online, steady state
//     stays silent (no per-second spam).
//   - Mode B (CollectorHub.SetCollector on a live loop): the exact production
//     rebuild chain — the listener (the SSE hub's role) observes the
//     online → offline → online transition sequence across two rebuilds.
//
// Red lines respected: fake engine only (never 127.0.0.1:9091), temp DB, no
// real NVML.
package basalt

import (
	"context"
	"sync"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/model"
)

// engineEventOf extracts the model.EngineStatus payload of the first "engine"
// event in evs, reporting whether one was present.
func engineEventOf(evs []collector.Event) (model.EngineStatus, bool) {
	for _, ev := range evs {
		if ev.Type != "engine" {
			continue
		}
		st, ok := ev.Data.(model.EngineStatus)
		return st, ok
	}
	return model.EngineStatus{}, false
}

// ---------------------------------------------------------------------------
// Mode A: the emission contract on a manually driven fresh collector.
// ---------------------------------------------------------------------------

// TestPhase5RebuildFirstFailureEmitsOffline: a FRESH collector pointed at a
// DOWN engine must emit an engine event with Online=false + a LastError reason
// on its very first Tick (F KNOWN_BUG #1: the old binary emitted nothing, so
// SSE clients never learned the engine was gone).
func TestPhase5RebuildFirstFailureEmitsOffline(t *testing.T) {
	fe := newFakeEngine(t)
	fe.SetDown(true) // engine "offline": every connection reset
	db := newTestDB(t)
	c := newTestCollector(t, fe, db)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx) // required: Tick returns nil before Start (polling.go:506)
	// Stop BEFORE the temp-DB cleanup runs (LIFO): the internal loop must not
	// outlive db.Close().
	defer c.Stop()

	// The internal loop's 200ms grace (collector.go:344) leaves the first
	// window to this manual tick — the emission is claimed here, deterministically.
	st, ok := engineEventOf(tick(t, c, time.Now()))
	if !ok {
		t.Fatalf("first Tick of a fresh offline collector emitted NO engine event — " +
			"rebuild-path clients would never see online=false (F KNOWN_BUG #1)")
	}
	if st.Online {
		t.Errorf("first Tick emitted Online=true against a downed engine: %+v", st)
	}
	if st.LastError == nil || *st.LastError == "" {
		t.Errorf("offline engine event must carry a LastError reason, got nil")
	}
	// Steady state: further failing Ticks must NOT re-emit (sig unchanged).
	for i := 0; i < 3; i++ {
		if st2, ok := engineEventOf(tick(t, c, time.Now().Add(time.Duration(i+1)*time.Second))); ok {
			t.Errorf("tick %d re-emitted engine event while state is unchanged: %+v", i+2, st2)
		}
	}
}

// TestPhase5RebuildFirstSuccessEmitsOnline: a FRESH collector pointed at a
// LIVE engine must emit Online=true on its first Tick (F KNOWN_BUG #2's
// mirror: after the engine recovers and the collector is rebuilt, clients
// must see the top bar come back online).
func TestPhase5RebuildFirstSuccessEmitsOnline(t *testing.T) {
	fe := newFakeEngine(t) // default fixtures: engine live
	db := newTestDB(t)
	c := newTestCollector(t, fe, db)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.Start(ctx)
	defer c.Stop()

	st, ok := engineEventOf(tick(t, c, time.Now()))
	if !ok {
		t.Fatalf("first Tick of a fresh live collector emitted NO engine event — " +
			"rebuild-path clients would never see online=true (F KNOWN_BUG #2)")
	}
	if !st.Online {
		t.Errorf("first Tick emitted Online=false against a live engine: %+v (LastError=%v)",
			st, lastErrorString(st))
	}
	if st.LastError != nil {
		t.Errorf("online engine event should carry no LastError, got %q", *st.LastError)
	}
}

// ---------------------------------------------------------------------------
// Mode B: the production rebuild chain (CollectorHub.SetCollector).
// ---------------------------------------------------------------------------

// recordingListener stands in for the SSE hub: it records every event the
// CollectorHub loop forwards to listeners.
type recordingListener struct {
	mu     sync.Mutex
	events []collector.Event
}

func (l *recordingListener) OnCollectorEvent(ev collector.Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, ev)
}

// engineEventsAfter returns the engine-event payloads delivered from index n
// onward, waiting up to timeout for the first one to arrive.
func (l *recordingListener) engineEventsAfter(t *testing.T, n int, timeout time.Duration) []model.EngineStatus {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		l.mu.Lock()
		var out []model.EngineStatus
		for _, ev := range l.events[n:] {
			if ev.Type != "engine" {
				continue
			}
			if st, ok := ev.Data.(model.EngineStatus); ok {
				out = append(out, st)
			}
		}
		l.mu.Unlock()
		if len(out) > 0 || time.Now().After(deadline) {
			return out
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestPhase5CollectorHubRebuildTransitionChain drives the exact production
// sequence: live engine → PUT a dead URL (rebuild) → engine recovers (rebuild
// again). The listener — the SSE hub's position in the chain — must observe
// online=true, then online=false after the first rebuild, then online=true
// after the second. This is F's part1 scenario minus the HTTP layer.
func TestPhase5CollectorHubRebuildTransitionChain(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	l := &recordingListener{}

	hub := collector.NewCollectorHub(newTestCollector(t, fe, db))
	hub.AddListener(l)
	hub.Start(context.Background(), func() (int, int) { return 50, 50 })
	defer hub.Stop()

	// Phase 1: initial connect — listener must see online=true.
	got := l.engineEventsAfter(t, 0, 5*time.Second)
	if len(got) == 0 {
		t.Fatalf("no engine event after hub.Start — SSE clients would hang on the startup snapshot")
	}
	if !got[0].Online {
		t.Errorf("phase 1: first engine event Online=false against a live engine: %+v", got[0])
	}

	// Phase 2: engine goes down AND the collector is rebuilt (ReloadCollector
	// → SetCollector). The fresh collector's first failing tick must emit
	// online=false. Events delivered before SetCollector returned belong to
	// the old loop (collector.go:331-334 drains it first), so marking here is
	// race-free.
	mark := func() int {
		l.mu.Lock()
		defer l.mu.Unlock()
		return len(l.events)
	}()
	fe.SetDown(true)
	hub.SetCollector(newTestCollector(t, fe, db))

	got = l.engineEventsAfter(t, mark, 5*time.Second)
	if len(got) == 0 {
		t.Fatalf("rebuild against a dead engine emitted NO engine event — " +
			"the UI top bar would stay 'engine online' forever (F KNOWN_BUG #1)")
	}
	if got[0].Online {
		t.Errorf("phase 2: first engine event after rebuild Online=true against a dead engine: %+v", got[0])
	}
	if got[0].LastError == nil || *got[0].LastError == "" {
		t.Errorf("phase 2: offline event must carry LastError, got nil")
	}

	// Phase 3: engine recovers AND the collector is rebuilt again. The fresh
	// collector's first successful tick must emit online=true.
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
	t.Logf("rebuild chain verified: online=true → offline(1st rebuild) → online(2nd rebuild); "+
		"total engine events observed: %d", len(l.engineEventsAfter(t, 0, 50*time.Millisecond)))
}
