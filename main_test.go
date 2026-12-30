package main

// PHASE5 task 3: the single-instance gate — kernel-object primitives.
//
// watchActivations' Wails calls (WindowUnminimise/WindowShow/...) need a live
// window runtime and are verified manually (docs/PHASE5 report); everything
// here is pure Win32 and fully testable: mutex existence detection, the
// activate/activated handshake, timeout behaviour, and promotion after the
// primary exits.
//
// NOTE: the tests mutate the package-level kernel-object name vars, so they
// must NOT run in parallel (no t.Parallel) — each test isolates its names.

import (
	"strings"
	"testing"
	"time"
)

// isolateInstanceNames points the three kernel-object names at test-unique
// values: the Local\ namespace is session-wide, so a RUNNING production
// TokenMonitor.exe would otherwise make the first acquire report
// "already exists" and break the tests.
func isolateInstanceNames(t *testing.T) {
	t.Helper()
	oldM, oldA, oldB := singleInstanceMutexName, activateEventName, activatedEventName
	suffix := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	singleInstanceMutexName = `Local\TokenMonitor.Test.` + suffix + `.mutex`
	activateEventName = `Local\TokenMonitor.Test.` + suffix + `.activate`
	activatedEventName = `Local\TokenMonitor.Test.` + suffix + `.activated`
	t.Cleanup(func() {
		singleInstanceMutexName, activateEventName, activatedEventName = oldM, oldA, oldB
	})
}

// TestSingleInstance_SecondLaunchDetectsPredecessor: the core gate. While the
// primary holds the named mutex, any further acquire (same process here —
// CreateMutexW reports ERROR_ALREADY_EXISTS process-locally too) reports
// first=false, which is exactly what a second EXE launch sees.
func TestSingleInstance_SecondLaunchDetectsPredecessor(t *testing.T) {
	isolateInstanceNames(t)

	si1, err := acquireSingleInstance()
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	if !si1.first {
		si1.release()
		t.Fatalf("first acquire: first=false, want true (no predecessor exists)")
	}
	defer si1.release()

	si2, err := acquireSingleInstance()
	if err != nil {
		t.Fatalf("second acquire: %v", err)
	}
	defer si2.release()
	if si2.first {
		t.Fatalf("second acquire: first=true, want false (predecessor holds the mutex)")
	}
}

// TestSingleInstance_ActivationHandshake: second instance signals Activate,
// primary's waitActivation wakes, ackActivation releases the waiter — the
// exact loop watchActivations runs (minus the Wails window calls).
func TestSingleInstance_ActivationHandshake(t *testing.T) {
	isolateInstanceNames(t)

	si1, err := acquireSingleInstance()
	if err != nil {
		t.Fatalf("primary acquire: %v", err)
	}
	defer si1.release()
	if !si1.first {
		t.Fatalf("primary acquire: first=false, want true")
	}

	si2, err := acquireSingleInstance()
	if err != nil {
		t.Fatalf("secondary acquire: %v", err)
	}
	defer si2.release()
	if si2.first {
		t.Fatalf("secondary acquire: first=true, want false")
	}

	// Simulated watcher (the goroutine body of watchActivations without Wails).
	processed := make(chan bool, 1)
	go func() {
		ok := si1.waitActivation()
		if ok {
			si1.ackActivation()
		}
		processed <- ok
	}()

	if !si2.requestActivation(2 * time.Second) {
		t.Fatalf("requestActivation: timed out — handshake broken")
	}
	select {
	case ok := <-processed:
		if !ok {
			t.Fatalf("waitActivation: false — activation signal lost")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("watcher goroutine stuck in waitActivation")
	}
}

// TestSingleInstance_RequestActivationTimesOutWithoutWatcher: when the
// primary is still starting up (no watcher yet), the second instance must
// NOT hang — it waits at most the timeout, then exits 0 anyway. A manual ack
// (what ackActivation does) releases the next request immediately.
func TestSingleInstance_RequestActivationTimesOutWithoutWatcher(t *testing.T) {
	isolateInstanceNames(t)

	si1, err := acquireSingleInstance()
	if err != nil {
		t.Fatalf("primary acquire: %v", err)
	}
	defer si1.release()

	si2, err := acquireSingleInstance()
	if err != nil {
		t.Fatalf("secondary acquire: %v", err)
	}
	defer si2.release()

	start := time.Now()
	if si2.requestActivation(150 * time.Millisecond) {
		t.Fatalf("requestActivation: true with no watcher — should time out")
	}
	if d := time.Since(start); d < 100*time.Millisecond {
		t.Fatalf("requestActivation returned after %v — did not actually wait", d)
	}

	// Manual ack on the Activated event releases the NEXT request at once.
	// Use si1's handle: si2 opened Activated with SYNCHRONIZE only (no
	// EVENT_MODIFY_STATE), so SetEvent through it fails access-denied. Both
	// handles refer to the same kernel object.
	_, _, _ = procSetEvent.Call(uintptr(si1.activated))
	if !si2.requestActivation(time.Second) {
		t.Fatalf("requestActivation after manual ack: false, want true")
	}
}

// TestSingleInstance_PrimaryExitPromotesNextLaunch: the OS destroys the named
// mutex when the last handle closes (process exit/crash) — the next launch
// then becomes the primary. No stale-mutex cleanup needed, ever.
func TestSingleInstance_PrimaryExitPromotesNextLaunch(t *testing.T) {
	isolateInstanceNames(t)

	si1, err := acquireSingleInstance()
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	if !si1.first {
		si1.release()
		t.Fatalf("first acquire: first=false, want true")
	}
	si1.release() // primary process exits → OS destroys the mutex

	si2, err := acquireSingleInstance()
	if err != nil {
		t.Fatalf("second acquire: %v", err)
	}
	defer si2.release()
	if !si2.first {
		t.Fatalf("after primary exit: first=false, want true (mutex should be gone)")
	}
}
