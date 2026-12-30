// hub_sse_test.go — Agent F: multi-client SSE fan-out + hub delegation to the
// hardware source (freeze §D10, task book §19-15 "多客户端 SSE → 各收各的").
// The hub lives in internal/collector; these tests wire a real
// HardwareCollector through CollectorHub and assert every registered
// listener receives its own copy of the "system" event.
package hardware

import (
	"context"
	"sync"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/model"
)

// ---------------------------------------------------------------------------
// Minimal no-op Collector (the hub only forwards events; the hardware source
// supplies everything these tests assert).
// ---------------------------------------------------------------------------

type noopCollector struct{}

func (noopCollector) Name() string                                           { return "noop" }
func (noopCollector) Start(ctx context.Context)                              {}
func (noopCollector) Stop()                                                  {}
func (noopCollector) Tick(now time.Time) []collector.Event                   { return nil }
func (noopCollector) Snapshot() collector.Snapshot                           { return collector.Snapshot{} }
func (noopCollector) EngineStatus() model.EngineStatus                       { return model.EngineStatus{} }
func (noopCollector) RequestList() []model.RequestInfo                       { return nil }
func (noopCollector) SystemStatus() *model.SystemStatus                      { return nil }
func (noopCollector) LiveState() model.LiveState                             { return model.LiveState{} }
func (noopCollector) Today() model.TodayStats                                { return model.TodayStats{} }
func (noopCollector) ThroughputWindow(time.Duration) []model.ThroughputPoint { return nil }
func (noopCollector) SystemHistory(string, time.Duration, int) []model.HistPoint {
	return nil
}
func (noopCollector) SetIntervals(collector.Intervals) {}

// recordingListener counts system events per client (independent channels).
type recordingListener struct {
	mu    sync.Mutex
	name  string
	got   []collector.Event
	ch    chan collector.Event // buffered; non-blocking send
	drops int
}

func newRecordingListener(name string) *recordingListener {
	return &recordingListener{name: name, ch: make(chan collector.Event, 64)}
}

func (l *recordingListener) OnCollectorEvent(ev collector.Event) {
	l.mu.Lock()
	l.got = append(l.got, ev)
	l.mu.Unlock()
	select {
	case l.ch <- ev:
	default:
		l.mu.Lock()
		l.drops++
		l.mu.Unlock()
	}
}

func (l *recordingListener) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.got)
}

func (l *recordingListener) waitFor(n int, timeout time.Duration) bool {
	deadline := time.After(timeout)
	for {
		if l.count() >= n {
			return true
		}
		select {
		case <-l.ch:
		case <-deadline:
			return l.count() >= n
		}
	}
}

// ---------------------------------------------------------------------------
// §19-15: multi-client SSE — every listener receives its own copy.
// ---------------------------------------------------------------------------

func TestHubPublishEventFanOut(t *testing.T) {
	hub := collector.NewCollectorHub(noopCollector{})
	listeners := []*recordingListener{
		newRecordingListener("client-1"),
		newRecordingListener("client-2"),
		newRecordingListener("client-3"),
	}
	for _, l := range listeners {
		hub.AddListener(l)
	}

	// Two "system" events (as the hardware collector would emit them).
	for i := 0; i < 2; i++ {
		hub.PublishEvent(collector.Event{Type: "system", Data: model.SystemStatus{
			CollectedAt: time.Now().UnixMilli(),
			GPUs:        []model.GPUStatus{{Index: 0}},
		}})
	}
	// A non-system event must ALSO fan out (requests/throughput path).
	hub.PublishEvent(collector.Event{Type: "requests", Data: collector.RequestsPayload{}})

	for _, l := range listeners {
		if !l.waitFor(3, 2*time.Second) {
			t.Errorf("%s received %d events, want 3 (fan-out incomplete)", l.name, l.count())
		}
	}
	// Snapshot overlay: the last system event updated the cached snapshot.
	snap := hub.Snapshot()
	if snap.System == nil || len(snap.System.GPUs) != 1 {
		t.Errorf("snapshot.System not overlaid by PublishEvent: %+v", snap.System)
	}

	// RemoveListener stops delivery for that client only.
	hub.RemoveListener(listeners[1])
	hub.PublishEvent(collector.Event{Type: "system", Data: model.SystemStatus{}})
	time.Sleep(50 * time.Millisecond)
	if c := listeners[0].count(); c != 4 {
		t.Errorf("client-1 = %d events, want 4", c)
	}
	if c := listeners[1].count(); c != 3 {
		t.Errorf("removed client-2 = %d events, want 3 (no further delivery)", c)
	}
	if c := listeners[2].count(); c != 4 {
		t.Errorf("client-3 = %d events, want 4", c)
	}
}

// ---------------------------------------------------------------------------
// Hub delegation: with a hardware source registered, SystemStatus/
// SystemHistory/ReinitHardware route to it (freeze §D2/§D11).
// ---------------------------------------------------------------------------

func TestHubDelegatesToHardwareSource(t *testing.T) {
	r := newRig(t, twoGPUHealthy())
	r.tickN(2)

	hub := collector.NewCollectorHub(noopCollector{})
	hub.SetHardwareProvider(r.hw)

	st := hub.SystemStatus()
	if st == r.hw.SystemStatus() {
		// Pointer identity is fine (delegation), but verify content.
		t.Log("delegation returns the hardware snapshot pointer")
	}
	if len(st.GPUs) != 2 || st.CPU.Threads == nil || *st.CPU.Threads != 96 {
		t.Errorf("hub.SystemStatus not the hardware snapshot: %+v", st)
	}
	pts := hub.SystemHistory(MetricGPUUtil, 5*time.Minute, 0)
	if len(pts) != 2 {
		t.Errorf("hub.SystemHistory = %d points, want 2 (delegated)", len(pts))
	}
	ok, err := hub.ReinitHardware()
	if !ok || err != nil {
		t.Errorf("ReinitHardware = (%v, %v), want (true, nil)", ok, err)
	}
	// Demo mode (no hardware source): ReinitHardware reports not-ok, no panic.
	hub2 := collector.NewCollectorHub(noopCollector{})
	if ok, _ := hub2.ReinitHardware(); ok {
		t.Error("ReinitHardware ok=true without a hardware source, want false")
	}
}

// ---------------------------------------------------------------------------
// End-to-end through the hub: HardwareCollector.Start emits → hub listeners
// (the SSE path) see fresh snapshots without a collector tick loop.
// ---------------------------------------------------------------------------

func TestHardwareCollectorEmitsThroughHubToClients(t *testing.T) {
	r := newRig(t, twoGPUHealthy())
	r.hwMS.Store(20)

	hub := collector.NewCollectorHub(noopCollector{})
	hub.SetHardwareProvider(r.hw)
	l1, l2 := newRecordingListener("sse-1"), newRecordingListener("sse-2")
	hub.AddListener(l1)
	hub.AddListener(l2)

	// Wire emit → hub like app.go does.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	wired := NewHardwareCollector(r.mp, r.sys,
		func() (int, int) { return int(r.engine.Load()), int(r.hwMS.Load()) },
		hub.PublishEvent)
	wired.Start(ctx)
	defer wired.Stop()

	time.Sleep(150 * time.Millisecond)
	if !l1.waitFor(3, 2*time.Second) || !l2.waitFor(3, 2*time.Second) {
		t.Errorf("clients got %d/%d system events, want ≥3 each", l1.count(), l2.count())
	}
	// Both clients see the SAME snapshot freshness (CollectedAt advances).
	snap := hub.Snapshot()
	if snap.System == nil || snap.System.Status == nil || snap.System.Status.Samples < 3 {
		t.Errorf("snapshot overlay stale: %+v", snap.System)
	}
}
