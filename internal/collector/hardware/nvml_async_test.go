// nvml_async_test.go — contract v1.0.6 §4: the async NVML init degradation
// guarantees. A blocking/slow NVML Init must never stall the tick path:
//
//   - the first system event (CPU/memory) lands immediately even while Init
//     is still in flight (GPU list empty, nvml_available=false);
//   - GPUs appear on a later tick once Init latches (no manual Reinit);
//   - Stop is bounded: a wedged native call cannot wedge teardown
//     (hwStopGrace), and the DLL stays mapped (no unload path exists).
//
// Pure Go (mock-based): no nvml.dll, no GPU, deterministic.
package hardware

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"tokenmonitor/internal/model"
)

// slowInitGPUProvider wraps a MockProvider and delays Init by initDelay (or
// blocks on release when blockCh != nil). Everything else delegates.
type slowInitGPUProvider struct {
	inner     *MockProvider
	initDelay time.Duration
	blockCh   chan struct{} // when non-nil, Init blocks until this is closed
	initCalls int
	mu        sync.Mutex
}

var _ GPUProvider = (*slowInitGPUProvider)(nil)

func (p *slowInitGPUProvider) Init() error {
	p.mu.Lock()
	p.initCalls++
	p.mu.Unlock()
	if p.blockCh != nil {
		<-p.blockCh
	} else if p.initDelay > 0 {
		time.Sleep(p.initDelay)
	}
	return p.inner.Init()
}

func (p *slowInitGPUProvider) Shutdown() error { return p.inner.Shutdown() }

func (p *slowInitGPUProvider) DeviceCount() (int, error) { return p.inner.DeviceCount() }

func (p *slowInitGPUProvider) StaticInfo(idx int) (DeviceInfo, error) {
	return p.inner.StaticInfo(idx)
}

func (p *slowInitGPUProvider) Sample(idx int) (GPUSample, error) { return p.inner.Sample(idx) }

// newAsyncRig builds a collector over the slow-init wrapper + fake sys provider
// with a fast cadence (the test polls; the 50ms interval keeps waits short).
func newAsyncRig(t *testing.T, p GPUProvider) (*HardwareCollector, *eventRecorder) {
	t.Helper()
	rec := &eventRecorder{}
	hw := NewHardwareCollector(p, &fakeSysProvider{},
		func() (int, int) { return 1000, 50 },
		rec.add)
	return hw, rec
}

// pollUntil polls fn until done(fn()) is true or the deadline; returns the last
// value (callers assert on it for the failure message).
func pollUntil[T any](deadline time.Duration, fn func() T, done func(T) bool) T {
	var last T
	end := time.Now().Add(deadline)
	for {
		last = fn()
		if done(last) {
			return last
		}
		if time.Now().After(end) {
			return last
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestBlockingNVMLInitDoesNotStallSampling is the contract §4 degradation
// guarantee: while Init blocks (1.5s), the first system event still lands with
// CPU/memory present and an EMPTY GPU list; GPUs flow in after Init latches.
func TestBlockingNVMLInitDoesNotStallSampling(t *testing.T) {
	p := &slowInitGPUProvider{inner: NewMockProvider(twoGPUHealthy()), initDelay: 1500 * time.Millisecond}
	hw, _ := newAsyncRig(t, p)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hw.Start(ctx)

	// First event within 400ms — long before the 1.5s Init completes.
	st := pollUntil(400*time.Millisecond, func() *model.SystemStatus {
		return hw.SystemStatus()
	}, func(s *model.SystemStatus) bool {
		return s != nil && s.Status != nil && s.CollectedAt > 0
	})
	if st == nil || st.Status == nil || st.CollectedAt == 0 {
		t.Fatal("no system event within 400ms while NVML Init blocks")
	}
	if len(st.GPUs) != 0 {
		t.Errorf("GPUs = %d while Init in flight, want 0 (empty list, never a stall)", len(st.GPUs))
	}
	if st.Status.NVMLAvailable {
		t.Error("NVMLAvailable = true while Init still in flight")
	}
	if st.CPU.Percent == nil || st.Mem.TotalMB == nil {
		t.Errorf("CPU/Mem starved while Init blocks: cpu=%v mem=%v", st.CPU.Percent, st.Mem.TotalMB)
	}
	if !st.Status.CPUOK || !st.Status.MemOK {
		t.Errorf("cpu_ok/mem_ok = %v/%v while only NVML blocks", st.Status.CPUOK, st.Status.MemOK)
	}

	// After Init latches, GPUs appear on a later tick without Reinit.
	st = pollUntil(4*time.Second, func() *model.SystemStatus { return hw.SystemStatus() },
		func(s *model.SystemStatus) bool {
			return s != nil && s.Status != nil && s.Status.NVMLAvailable && len(s.GPUs) == 2
		})
	if st.Status.NVMLAvailable != true || len(st.GPUs) != 2 {
		t.Fatalf("GPUs never appeared after Init latched: nvml=%v gpus=%d",
			st.Status.NVMLAvailable, len(st.GPUs))
	}
	hw.Stop()
}

// TestStopDuringWedgedInitIsBounded: a native call that never returns must not
// wedge Stop. With hwStopGrace shortened, Stop returns within the grace and
// skips NVML Shutdown (the wedged call may hold the lifecycle mutex; the DLL
// stays mapped either way).
func TestStopDuringWedgedInitIsBounded(t *testing.T) {
	old := hwStopGrace
	hwStopGrace = 300 * time.Millisecond
	defer func() { hwStopGrace = old }()

	release := make(chan struct{})
	p := &slowInitGPUProvider{inner: NewMockProvider(twoGPUHealthy()), blockCh: release}
	hw, _ := newAsyncRig(t, p)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hw.Start(ctx)
	time.Sleep(100 * time.Millisecond) // let Init wedge

	done := make(chan struct{})
	go func() { defer close(done); hw.Stop() }()
	select {
	case <-done:
	case <-time.After(hwStopGrace + 2*time.Second):
		t.Fatal("Stop did not return within grace while Init wedged (unbounded teardown)")
	}
	// Shutdown skipped (wedged): the mock must NOT have been shut down.
	if calls := p.inner.Calls(); calls.Shutdown != 0 {
		t.Errorf("Shutdown calls = %d while Init wedged, want 0 (skip teardown)", calls.Shutdown)
	}
	close(release) // let the wedged goroutine finish
	time.Sleep(100 * time.Millisecond)
}

// TestInitFailureKeepsRetryingWithoutReinit: with a failing Init the collector
// keeps retrying automatically and LastError stays visible; after the provider
// recovers, GPUs flow without a manual Reinit (contract §D2/§D7 + §4).
func TestInitFailureKeepsRetryingWithoutReinit(t *testing.T) {
	inner := NewMockProvider(twoGPUHealthy())
	inner.SetBehavior(MockBehavior{InitErr: errors.New("nvml: injected")})
	p := &slowInitGPUProvider{inner: inner}
	hw, _ := newAsyncRig(t, p)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hw.Start(ctx)
	time.Sleep(200 * time.Millisecond)

	st := hw.SystemStatus()
	if st.Status.NVMLAvailable {
		t.Error("NVMLAvailable = true with a failing Init")
	}
	if st.Status.LastError == nil {
		t.Error("LastError = nil while Init keeps failing (UI cannot explain the empty GPU list)")
	}
	// Recover the provider; the retry loop must latch on its own.
	inner.SetBehavior(twoGPUHealthy())
	st = pollUntil(3*time.Second, func() *model.SystemStatus { return hw.SystemStatus() },
		func(s *model.SystemStatus) bool {
			return s != nil && s.Status != nil && s.Status.NVMLAvailable && len(s.GPUs) == 2
		})
	if st.Status.NVMLAvailable != true || len(st.GPUs) != 2 {
		t.Fatalf("auto-recovery never latched: nvml=%v gpus=%d", st.Status.NVMLAvailable, len(st.GPUs))
	}
	hw.Stop()
}
