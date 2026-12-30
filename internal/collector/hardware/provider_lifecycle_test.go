package hardware

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/collector/hardware/nvml"
)

// Real-NVML integration tests for the process-global lifecycle manager.
// These exercise the ACTUAL nvml.dll + driver (unlike the hermetic hook tests
// in nvml/lifecycle_test.go) and skip cleanly on hosts without a usable
// NVML stack. They are the regression tests for the 0xc0000005 crash:
// before the shared lifecycle, overlapping provider lifecycles (demo hot-swap,
// Reinit racing Stop, parallel stress) let one provider's nvmlShutdown free
// driver internals another provider's in-flight query was dereferencing.

// gpuGateSkip applies the environment gates for real-NVML tests and reports
// the capability-detection outcome:
//
//   - err == nil            → NVML is available; return (test proceeds).
//   - TM_REQUIRE_GPU=1      → FAIL instead of skipping: the run explicitly
//     demands a GPU (GPU-required verification on a GPU box).
//   - otherwise             → skip with the reason (expected on GPU-less CI
//     hosts; the package must stay green without a GPU).
//
// The companion gate TM_NO_GPU=1 (checked by callers before probing) forces
// the skip path even on a GPU machine, so the gating itself is testable.
func gpuGateSkip(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil {
		return
	}
	if os.Getenv("TM_REQUIRE_GPU") == "1" {
		t.Fatalf("TM_REQUIRE_GPU=1 but %s: %v", what, err)
	}
	t.Skipf("%s (expected on GPU-less hosts; TM_REQUIRE_GPU=1 turns this into a failure): %v", what, err)
}

// requireNVML skips the test when this host has no usable NVML DLL+driver.
// A present DLL is not enough — the probe must also INITIALIZE (driver loaded,
// permission granted).
func requireNVML(t *testing.T) {
	t.Helper()
	if os.Getenv("TM_NO_GPU") == "1" {
		t.Skip("TM_NO_GPU=1: real-NVML test skipped by request (simulated GPU-less host)")
	}
	if _, err := nvml.FindDLL(); err != nil {
		gpuGateSkip(t, "nvml.dll not found", err)
	}
	if _, err := nvml.Acquire(); err != nil {
		gpuGateSkip(t, "NVML init unavailable (no GPU/permission)", err)
	}
	if err := nvml.Release(); err != nil {
		t.Skipf("probe Release: %v", err)
	}
}

// waitForRefs polls nvml.Refs() until it reaches want or the deadline passes.
func waitForRefs(want int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if nvml.Refs() == want {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return nvml.Refs() == want
}

func testIntervals() func() (int, int) { return func() (int, int) { return 1000, 2000 } }

func discardEvent(collector.Event) {}

// TestNVMLSharedLifecycleTwoProviders is the direct regression test for the
// crash mechanism: two providers (the demo↔real hot-swap / parallel-collector
// pattern) coexist; the FIRST one's Shutdown must NOT tear down driver state
// the second one is still querying. Under the old per-provider lifecycle this
// failed with garbage data or a 0xc0000005 inside nvmlDeviceGetUtilizationRates.
func TestNVMLSharedLifecycleTwoProviders(t *testing.T) {
	requireNVML(t)

	a := NewNVMLProvider()
	b := NewNVMLProvider()

	if err := a.Init(); err != nil {
		t.Skipf("NVML init failed: %v", err)
	}
	if err := b.Init(); err != nil {
		t.Fatalf("second provider Init: %v", err)
	}
	if got := nvml.Refs(); got != 2 {
		t.Fatalf("nvml.Refs after two Inits = %d, want 2", got)
	}

	// A releases its reference. B must be UNAFFECTED: no nvmlShutdown ran
	// (refs 2→1), so B's driver state is exactly as initialized.
	if err := a.Shutdown(); err != nil {
		t.Fatalf("A.Shutdown: %v", err)
	}
	if got := nvml.Refs(); got != 1 {
		t.Fatalf("nvml.Refs after A.Shutdown = %d, want 1", got)
	}
	n, err := b.DeviceCount()
	if err != nil {
		t.Fatalf("B.DeviceCount after A.Shutdown: %v (old code: driver state already torn down)", err)
	}
	if n > 0 {
		if _, err := b.Sample(0); err != nil {
			t.Errorf("B.Sample(0) after A.Shutdown: %v", err)
		}
		if _, err := b.StaticInfo(0); err != nil {
			t.Errorf("B.StaticInfo(0) after A.Shutdown: %v", err)
		}
	}

	// Double-Shutdown: B's second and third releases are no-op successes.
	if err := b.Shutdown(); err != nil {
		t.Fatalf("first B.Shutdown: %v", err)
	}
	if err := b.Shutdown(); err != nil {
		t.Fatalf("second B.Shutdown (must be no-op): %v", err)
	}
	if got := nvml.Refs(); got != 0 {
		t.Fatalf("nvml.Refs after full release = %d, want 0", got)
	}

	// After the LAST release, queries are gated with ErrUninitialized —
	// never a native call into torn-down state.
	if _, err := b.DeviceCount(); !errors.Is(err, ErrUninitialized) {
		t.Errorf("DeviceCount after last Release = %v, want ErrUninitialized", err)
	}

	// Re-acquire after full release: nvmlInit_v2 runs again, queries work.
	if err := a.Init(); err != nil {
		t.Fatalf("A re-Init after full release: %v", err)
	}
	if _, err := a.DeviceCount(); err != nil {
		t.Errorf("A.DeviceCount after re-Init: %v", err)
	}
	if err := a.Shutdown(); err != nil {
		t.Fatalf("A.Shutdown (final): %v", err)
	}
	if got := nvml.Refs(); got != 0 {
		t.Fatalf("nvml.Refs = %d, want 0", got)
	}
}

// TestNVMLConcurrentProviderChurn hammers the lifecycle from many goroutines:
// each runs Init → query-all-devices → Shutdown in a tight loop, so at every
// instant an unpredictable number of lifecycles overlap — exactly the
// "multiple collectors initializing/shutting down concurrently" audit item
// and the pattern that produced the 0xc0000005. With the shared refcounted
// lifecycle this is safe by construction: a query overlaps nvmlShutdown only
// while another ref is held. Run under -race for the lock ordering too.
func TestNVMLConcurrentProviderChurn(t *testing.T) {
	requireNVML(t)

	const (
		workers = 4
		rounds  = 30
	)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			p := NewNVMLProvider()
			for r := 0; r < rounds; r++ {
				if err := p.Init(); err != nil {
					errs[w] = fmt.Errorf("round %d Init: %w", r, err)
					return
				}
				n, err := p.DeviceCount()
				if err != nil {
					errs[w] = fmt.Errorf("round %d DeviceCount: %w", r, err)
					return
				}
				for i := 0; i < n; i++ {
					if _, err := p.StaticInfo(i); err != nil {
						errs[w] = fmt.Errorf("round %d StaticInfo(%d): %w", r, i, err)
						return
					}
					if _, err := p.Sample(i); err != nil {
						errs[w] = fmt.Errorf("round %d Sample(%d): %w", r, i, err)
						return
					}
				}
				if err := p.Shutdown(); err != nil {
					errs[w] = fmt.Errorf("round %d Shutdown: %w", r, err)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	for w, err := range errs {
		if err != nil {
			t.Errorf("churn worker %d: %v", w, err)
		}
	}
	if got := nvml.Refs(); got != 0 {
		t.Errorf("nvml.Refs after churn = %d, want 0 (every Acquire matched by a Release)", got)
	}
}

// TestCollectorStartStopOwnsLifecycleRef verifies the app-level ownership
// contract end-to-end with a REAL provider: a started collector holds exactly
// one lifecycle reference; Stop drains the sampling goroutine and releases it;
// a second Stop does not double-release.
func TestCollectorStartStopOwnsLifecycleRef(t *testing.T) {
	requireNVML(t)

	p := NewNVMLProvider()
	h := NewHardwareCollector(p, &fakeSysProvider{}, testIntervals(), discardEvent)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h.Start(ctx)
	if !waitForRefs(1, 3*time.Second) {
		h.Stop()
		t.Fatalf("nvml.Refs while running = %d, want 1 (collector holds the only ref)", nvml.Refs())
	}
	h.Stop()
	if got := nvml.Refs(); got != 0 {
		t.Fatalf("nvml.Refs after Stop = %d, want 0 (Stop released the lifecycle)", got)
	}
	h.Stop() // idempotent — no negative refs, no double nvmlShutdown
	if got := nvml.Refs(); got != 0 {
		t.Fatalf("nvml.Refs after double Stop = %d, want 0", got)
	}
}

// TestReinitAfterStopDoesNotReAcquireLifecycle covers the Stop↔Reinit race
// window (a REST /api/v1/system/reinit landing after stopHardware but before
// hub.SetHardwareProvider(nil)): Reinit on a stopped collector must be a
// no-op, otherwise it re-acquires a reference nobody will ever release and
// pins NVML initialized after shutdown (demo mode would keep the driver alive).
// A NEVER-started collector, by contrast, may still boot via Reinit (the
// newRig test pattern).
func TestReinitAfterStopDoesNotReAcquireLifecycle(t *testing.T) {
	requireNVML(t)

	// Stopped collector: Start → Stop → Reinit must not re-acquire.
	p := NewNVMLProvider()
	h := NewHardwareCollector(p, &fakeSysProvider{}, testIntervals(), discardEvent)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.Start(ctx)
	if !waitForRefs(1, 3*time.Second) {
		h.Stop()
		t.Fatalf("precondition: nvml.Refs = %d, want 1", nvml.Refs())
	}
	h.Stop()
	if err := h.Reinit(); err != nil {
		t.Fatalf("Reinit after Stop: %v", err)
	}
	if got := nvml.Refs(); got != 0 {
		t.Fatalf("nvml.Refs after Reinit-on-stopped-collector = %d, want 0 (guard must block re-acquire)", got)
	}

	// Never-started collector: Reinit boots the provider (rig pattern).
	p2 := NewNVMLProvider()
	h2 := NewHardwareCollector(p2, &fakeSysProvider{}, testIntervals(), discardEvent)
	if err := h2.Reinit(); err != nil {
		t.Fatalf("Reinit on never-started collector: %v", err)
	}
	if got := nvml.Refs(); got != 1 {
		t.Fatalf("nvml.Refs after Reinit-on-never-started = %d, want 1", got)
	}
	// Release the boot ref (the collector never ran, so Stop is a no-op).
	if err := p2.Shutdown(); err != nil {
		t.Fatalf("provider Shutdown after never-started Reinit: %v", err)
	}
	if got := nvml.Refs(); got != 0 {
		t.Fatalf("nvml.Refs = %d, want 0", got)
	}
}

// TestReinitConcurrentWithStopChurn drives the exact interleaving the tickMu
// drain fixes: a goroutine hammers Reinit while the main goroutine Stops and
// restarts the collector. No native call may overlap nvmlShutdown, and the
// lifecycle must end fully released.
func TestReinitConcurrentWithStopChurn(t *testing.T) {
	requireNVML(t)

	p := NewNVMLProvider()
	h := NewHardwareCollector(p, &fakeSysProvider{}, testIntervals(), discardEvent)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var reinitErr error
	var reinitDone sync.WaitGroup
	reinitDone.Add(1)
	go func() {
		defer reinitDone.Done()
		for i := 0; i < 20; i++ {
			if err := h.Reinit(); err != nil {
				reinitErr = fmt.Errorf("concurrent Reinit %d: %w", i, err)
				return
			}
		}
	}()

	h.Start(ctx)
	if !waitForRefs(1, 3*time.Second) {
		t.Logf("note: refs = %d while running (Reinit churn in flight)", nvml.Refs())
	}
	// Let the collector sample a few ticks alongside the Reinit storm.
	time.Sleep(150 * time.Millisecond)
	h.Stop()
	reinitDone.Wait()
	if reinitErr != nil {
		t.Error(reinitErr)
	}
	if got := nvml.Refs(); got != 0 {
		t.Errorf("nvml.Refs after churn = %d, want 0", got)
	}
	// Final state must be queryable after a clean re-Init.
	if err := p.Init(); err != nil {
		t.Fatalf("post-churn Init: %v", err)
	}
	if _, err := p.DeviceCount(); err != nil {
		t.Errorf("post-churn DeviceCount: %v", err)
	}
	if err := p.Shutdown(); err != nil {
		t.Fatalf("post-churn Shutdown: %v", err)
	}
}
