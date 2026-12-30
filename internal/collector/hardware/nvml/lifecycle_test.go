package nvml

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

// Pure-logic lifecycle tests: every test injects hooks so NO nvml.dll, GPU or
// driver is required (they run hermetically even on GPU-less hosts). Real
// driver behaviour (refcounting against the actual DLL, query churn) lives in
// the hardware package's provider_lifecycle_test.go.

func TestLifecycleRefcountSingleInitShutdown(t *testing.T) {
	var initCalls, shutCalls atomic.Int64
	m := newLifecycleManager(lifecycleHooks{
		newLib:  func() (*Library, error) { return &Library{}, nil },
		initLib: func(*Library) error { initCalls.Add(1); return nil },
		shutLib: func(*Library) error { shutCalls.Add(1); return nil },
	})

	if got := m.Refs(); got != 0 {
		t.Fatalf("initial Refs = %d, want 0", got)
	}
	if _, err := m.Acquire(); err != nil {
		t.Fatalf("Acquire 1: %v", err)
	}
	if _, err := m.Acquire(); err != nil {
		t.Fatalf("Acquire 2: %v", err)
	}
	if got := m.Refs(); got != 2 {
		t.Fatalf("Refs after 2 Acquires = %d, want 2", got)
	}
	if got := initCalls.Load(); got != 1 {
		t.Fatalf("init calls after 2 Acquires = %d, want 1 (second must be count-only)", got)
	}
	if got := shutCalls.Load(); got != 0 {
		t.Fatalf("shutdown calls after 2 Acquires = %d, want 0", got)
	}
	if err := m.Release(); err != nil {
		t.Fatalf("Release 1: %v", err)
	}
	if got := m.Refs(); got != 1 {
		t.Fatalf("Refs after 1 Release = %d, want 1", got)
	}
	if got := shutCalls.Load(); got != 0 {
		t.Fatalf("shutdown calls after non-final Release = %d, want 0 (other holders keep state alive)", got)
	}
	if err := m.Release(); err != nil {
		t.Fatalf("Release 2: %v", err)
	}
	if got := m.Refs(); got != 0 {
		t.Fatalf("Refs after 2 Releases = %d, want 0", got)
	}
	if got := shutCalls.Load(); got != 1 {
		t.Fatalf("shutdown calls after final Release = %d, want 1", got)
	}
}

func TestLifecycleReleaseWithoutAcquireIsNoOp(t *testing.T) {
	// Double-Shutdown is impossible by construction: a Release with refs==0
	// never reaches shutLib — this is the structural answer to "two
	// collectors shutting down concurrently".
	var shutCalls atomic.Int64
	m := newLifecycleManager(lifecycleHooks{
		shutLib: func(*Library) error { shutCalls.Add(1); return nil },
	})
	for i := 0; i < 3; i++ {
		if err := m.Release(); err != nil {
			t.Fatalf("Release %d with refs==0 = %v, want nil (no-op)", i+1, err)
		}
	}
	if got := shutCalls.Load(); got != 0 {
		t.Fatalf("shutLib calls = %d, want 0", got)
	}
	if got := m.Refs(); got != 0 {
		t.Fatalf("Refs = %d, want 0", got)
	}
}

func TestLifecycleInitFailureKeepsRetrySafe(t *testing.T) {
	// A failed init must leave refs==0 and retry-safe: the next Acquire
	// re-runs the failed step instead of half-initializing. This is the
	// "cleanup after NVML init failure" audit item — nothing to clean up.
	var initCalls atomic.Int64
	failFirst := true
	m := newLifecycleManager(lifecycleHooks{
		newLib: func() (*Library, error) { return &Library{}, nil },
		initLib: func(*Library) error {
			initCalls.Add(1)
			if failFirst {
				failFirst = false
				return errors.New("nvml: injected init failure")
			}
			return nil
		},
		shutLib: func(*Library) error { return nil },
	})
	if _, err := m.Acquire(); err == nil {
		t.Fatal("Acquire with failing init = nil error, want injected failure")
	}
	if got := m.Refs(); got != 0 {
		t.Fatalf("Refs after failed Acquire = %d, want 0", got)
	}
	if err := m.Release(); err != nil {
		t.Fatalf("Release after failed Acquire = %v, want nil (no-op)", err)
	}
	lib, err := m.Acquire() // retry
	if err != nil {
		t.Fatalf("Acquire retry after failed init: %v", err)
	}
	if lib == nil {
		t.Fatal("Acquire retry returned nil lib")
	}
	if got := initCalls.Load(); got != 2 {
		t.Fatalf("init calls = %d, want 2 (failed attempt + retry)", got)
	}
	if err := m.Release(); err != nil {
		t.Fatalf("final Release: %v", err)
	}
}

func TestLifecycleAlreadyInitTolerated(t *testing.T) {
	// NVML_ERROR_ALREADY_INITIALIZED is tolerated on the 0→1 edge (defensive:
	// state left initialized outside the manager, e.g. a legacy direct
	// nvmlInit_v2 call). The acquire must still succeed and count.
	m := newLifecycleManager(lifecycleHooks{
		newLib:  func() (*Library, error) { return &Library{}, nil },
		initLib: func(*Library) error { return ErrAlreadyInit },
		shutLib: func(*Library) error { return nil },
	})
	if _, err := m.Acquire(); err != nil {
		t.Fatalf("Acquire tolerating ErrAlreadyInit: %v", err)
	}
	if got := m.Refs(); got != 1 {
		t.Fatalf("Refs = %d, want 1", got)
	}
}

func TestLifecycleShutdownErrorSurfacesButStateStaysConsistent(t *testing.T) {
	// A failing nvmlShutdown surfaces to the caller, but refs still drops to 0
	// — a later Acquire must work (retry-safe, no stuck state). The failure is
	// injected ONCE (transient): the final Release of the recovery cycle must
	// succeed, proving the failed shutdown left nothing behind.
	var initCalls, shutCalls atomic.Int64
	shutFailFirst := true
	m := newLifecycleManager(lifecycleHooks{
		newLib: func() (*Library, error) { return &Library{}, nil },
		// initLib MUST be injected too: the zero-value &Library{} above has a
		// nil *LazyDLL, so the default (*Library).Init would dereference it
		// (0xc0000005 at addr=0x8 — the same signal code as the production
		// crash, but a pure-Go nil deref here).
		initLib: func(*Library) error { initCalls.Add(1); return nil },
		shutLib: func(*Library) error {
			shutCalls.Add(1)
			if shutFailFirst {
				shutFailFirst = false
				return errors.New("nvml: injected shutdown failure")
			}
			return nil
		},
	})
	if _, err := m.Acquire(); err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if err := m.Release(); err == nil {
		t.Fatal("Release with failing shutLib = nil, want injected failure")
	}
	if got := m.Refs(); got != 0 {
		t.Fatalf("Refs after failed shutdown = %d, want 0", got)
	}
	if _, err := m.Acquire(); err != nil {
		t.Fatalf("Acquire after shutdown failure: %v", err)
	}
	if err := m.Release(); err != nil {
		t.Fatalf("final Release after recovery: %v", err)
	}
	if got := m.Refs(); got != 0 {
		t.Fatalf("Refs after recovery cycle = %d, want 0", got)
	}
	if got := initCalls.Load(); got != 2 {
		t.Errorf("init calls = %d, want 2 (one per Acquire cycle)", got)
	}
	if got := shutCalls.Load(); got != 2 {
		t.Errorf("shutdown calls = %d, want 2 (one per final Release)", got)
	}
}

func TestLifecycleQueriesGatedWithoutRefs(t *testing.T) {
	// THE structural guarantee against the 0xc0000005: with refs==0 every
	// query wrapper returns ErrUninitialized WITHOUT touching the DLL. The
	// manager here has a nil lib (never acquired), so any wrapper that tried
	// to delegate would panic with a nil dereference — passing this test
	// proves no native call can overlap the final nvmlShutdown (the last
	// Release takes the same mutex the wrappers hold for the whole call).
	var newLibCalls atomic.Int64
	m := newLifecycleManager(lifecycleHooks{
		newLib: func() (*Library, error) {
			newLibCalls.Add(1)
			return &Library{}, nil
		},
	})
	var h DeviceHandle
	if _, err := m.DeviceCount(); !errors.Is(err, ErrUninitialized) {
		t.Errorf("DeviceCount = %v, want ErrUninitialized", err)
	}
	if _, err := m.GetHandleByIndex(0); !errors.Is(err, ErrUninitialized) {
		t.Errorf("GetHandleByIndex = %v, want ErrUninitialized", err)
	}
	if _, err := m.GetUUID(h); !errors.Is(err, ErrUninitialized) {
		t.Errorf("GetUUID = %v, want ErrUninitialized", err)
	}
	if _, err := m.GetName(h); !errors.Is(err, ErrUninitialized) {
		t.Errorf("GetName = %v, want ErrUninitialized", err)
	}
	if _, err := m.GetPciInfo(h); !errors.Is(err, ErrUninitialized) {
		t.Errorf("GetPciInfo = %v, want ErrUninitialized", err)
	}
	if _, err := m.DriverVersion(); !errors.Is(err, ErrUninitialized) {
		t.Errorf("DriverVersion = %v, want ErrUninitialized", err)
	}
	if _, _, err := m.GetDriverModel(h); !errors.Is(err, ErrUninitialized) {
		t.Errorf("GetDriverModel = %v, want ErrUninitialized", err)
	}
	if _, err := m.GetUtilization(h); !errors.Is(err, ErrUninitialized) {
		t.Errorf("GetUtilization = %v, want ErrUninitialized", err)
	}
	if _, err := m.GetMemoryInfo(h); !errors.Is(err, ErrUninitialized) {
		t.Errorf("GetMemoryInfo = %v, want ErrUninitialized", err)
	}
	if _, err := m.GetTemperature(h, 0); !errors.Is(err, ErrUninitialized) {
		t.Errorf("GetTemperature = %v, want ErrUninitialized", err)
	}
	if _, err := m.GetClockInfo(h, 0); !errors.Is(err, ErrUninitialized) {
		t.Errorf("GetClockInfo = %v, want ErrUninitialized", err)
	}
	if _, err := m.GetFanSpeed(h); !errors.Is(err, ErrUninitialized) {
		t.Errorf("GetFanSpeed = %v, want ErrUninitialized", err)
	}
	if _, err := m.GetPowerUsage(h); !errors.Is(err, ErrUninitialized) {
		t.Errorf("GetPowerUsage = %v, want ErrUninitialized", err)
	}
	if _, err := m.GetPerformanceState(h); !errors.Is(err, ErrUninitialized) {
		t.Errorf("GetPerformanceState = %v, want ErrUninitialized", err)
	}
	if got := newLibCalls.Load(); got != 0 {
		t.Errorf("newLib calls = %d, want 0 (gated wrappers must not load the DLL)", got)
	}
}

func TestLifecycleSharedLibraryReusedAcrossCycles(t *testing.T) {
	// The shared *Library is KEPT after the last Release: a later Acquire
	// re-Inits without re-mapping the DLL (newLib runs exactly once), and a
	// failed Init never leaks a mapping.
	var newLibCalls, initCalls, shutCalls atomic.Int64
	m := newLifecycleManager(lifecycleHooks{
		newLib: func() (*Library, error) {
			newLibCalls.Add(1)
			return &Library{}, nil
		},
		initLib: func(*Library) error { initCalls.Add(1); return nil },
		shutLib: func(*Library) error { shutCalls.Add(1); return nil },
	})
	for cycle := 0; cycle < 3; cycle++ {
		lib1, err := m.Acquire()
		if err != nil {
			t.Fatalf("cycle %d Acquire: %v", cycle, err)
		}
		lib2, err := m.Acquire()
		if err != nil {
			t.Fatalf("cycle %d second Acquire: %v", cycle, err)
		}
		if lib1 != lib2 {
			t.Fatalf("cycle %d: Acquire returned different libs (must be the one shared *Library)", cycle)
		}
		if err := m.Release(); err != nil {
			t.Fatalf("cycle %d Release: %v", cycle, err)
		}
		if err := m.Release(); err != nil {
			t.Fatalf("cycle %d final Release: %v", cycle, err)
		}
	}
	if got := newLibCalls.Load(); got != 1 {
		t.Errorf("newLib calls = %d, want 1 (shared lib kept across cycles)", got)
	}
	if got := initCalls.Load(); got != 3 {
		t.Errorf("init calls = %d, want 3 (one per cycle)", got)
	}
	if got := shutCalls.Load(); got != 3 {
		t.Errorf("shutdown calls = %d, want 3 (one per cycle)", got)
	}
}

func TestLifecycleConcurrentAcquireReleaseChurn(t *testing.T) {
	// "Multiple collectors initializing/shutting down concurrently": churn
	// Acquire/Release from many goroutines. Every 0→1 edge runs init exactly
	// once and every 1→0 edge runs shutdown exactly once, so at quiescence
	// initCalls == shutCalls and Refs() == 0. Run under -race (scripts\race-env.ps1).
	var initCalls, shutCalls atomic.Int64
	m := newLifecycleManager(lifecycleHooks{
		newLib:  func() (*Library, error) { return &Library{}, nil },
		initLib: func(*Library) error { initCalls.Add(1); return nil },
		shutLib: func(*Library) error { shutCalls.Add(1); return nil },
	})
	const (
		workers = 8
		rounds  = 200
	)
	var wg sync.WaitGroup
	errCh := make(chan error, workers*rounds)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := 0; r < rounds; r++ {
				if _, err := m.Acquire(); err != nil {
					errCh <- err
					return
				}
				// A gated query would delegate to &Library{} here (refs>0);
				// skip delegation — this test is about refcount mechanics.
				if err := m.Release(); err != nil {
					errCh <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("churn: %v", err)
	}
	if got := m.Refs(); got != 0 {
		t.Errorf("Refs after churn = %d, want 0", got)
	}
	if got, want := initCalls.Load(), shutCalls.Load(); got != want {
		t.Errorf("init calls (%d) != shutdown calls (%d): every init must be matched by a final release", got, want)
	}
	if got := initCalls.Load(); got == 0 {
		t.Error("init calls = 0, want > 0 (churn must have exercised the lifecycle)")
	}
}
