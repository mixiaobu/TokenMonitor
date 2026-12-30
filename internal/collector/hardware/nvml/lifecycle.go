// Process-global, reference-counted NVML lifecycle (0xc0000005 deep dive).
//
// NVML's init/shutdown state is a PROCESS-WIDE SINGLETON inside nvml.dll,
// and the DLL does NOT reference-count it: a second nvmlInit_v2 while
// initialized returns NVML_ERROR_ALREADY_INITIALIZED, and a single
// nvmlShutdown tears the whole driver state down no matter how many clients
// consider themselves initialized. (Windows LoadLibrary only refcounts the
// MODULE MAPPING — every nvml.dll handle in the process shares one copy of
// the driver's internal state: device table, per-device structs, RM client.)
//
// Before this manager, each nvmlProvider ran its own independent lifecycle
// (nvml.New() per Init, unconditional nvmlShutdown per Shutdown). Whenever
// two provider lifecycles overlapped — demo↔real hot swap, Reinit racing
// Stop, parallel tests — one provider's nvmlShutdown could free the driver
// internals another provider's in-flight query was dereferencing. The
// result was a read access violation (0xc0000005, address 0x0) INSIDE
// nvml.dll, e.g. in nvmlDeviceGetUtilizationRates, with a device handle
// that had been fetched successfully microseconds earlier.
//
// This manager makes ownership explicit and closes that hole structurally:
//
//   - ONE shared *Library for the process lifetime. The DLL mapping is
//     resolved once (syscall.LazyDLL is refcounted by Windows anyway) and
//     kept even after the last Release, so a later Acquire re-Inits without
//     re-mapping — and a failed Init never leaks a mapping.
//   - Reference-counted Acquire/Release: the FIRST Acquire runs nvmlInit_v2,
//     the LAST Release runs nvmlShutdown. Double-Shutdown is impossible by
//     construction (Release with refs==0 is a no-op success), and a
//     coexisting provider's queries stay valid while any ref is held.
//   - ONE mutex (m.mu) serializes EVERY native call against Init/Shutdown:
//     an in-flight call either completes before the last Release (driver
//     state still alive) or observes refs==0 and gets ErrUninitialized.
//     A native call can NEVER overlap nvmlShutdown — callers do not need
//     to drain goroutines themselves to be safe, and no recover() is used
//     to mask access violations.
//
// The package-level functions (Acquire, Release, Refs, DeviceCount, ...)
// delegate to globalLifecycle; they are the ONLY sanctioned path from the
// hardware package into the driver. Library methods stay exported for
// tests and direct use, but production code must go through the manager so
// the lifecycle invariants hold.
package nvml

import (
	"errors"
	"sync"
)

// ---------------------------------------------------------------------------
// Test seams.
// ---------------------------------------------------------------------------

// lifecycleHooks are the injectable seams for pure-logic lifecycle tests
// (no nvml.dll required). A nil field means "use the real implementation".
type lifecycleHooks struct {
	// newLib replaces New (DLL locate + map + proc bind).
	newLib func() (*Library, error)
	// initLib replaces (*Library).Init (nvmlInit_v2).
	initLib func(*Library) error
	// shutLib replaces (*Library).Shutdown (nvmlShutdown).
	shutLib func(*Library) error
}

// ---------------------------------------------------------------------------
// The manager.
// ---------------------------------------------------------------------------

// lifecycleManager owns the process-global NVML lifecycle: one shared
// *Library, a reference count, and one mutex that serializes every native
// call against Init/Shutdown. All fields are guarded by mu.
type lifecycleManager struct {
	mu    sync.Mutex
	lib   *Library // shared library; kept after the last Release (see Acquire)
	refs  int      // number of live holders; nvmlShutdown runs on the 1→0 edge
	hooks lifecycleHooks
}

// newLifecycleManager creates a manager with the given test seams (all nil
// = real DLL behavior).
func newLifecycleManager(hooks lifecycleHooks) *lifecycleManager {
	return &lifecycleManager{hooks: hooks}
}

// globalLifecycle is THE lifecycle owner for the process. Only it Inits and
// ShutsDown NVML; every provider and every query goes through it.
var globalLifecycle = newLifecycleManager(lifecycleHooks{})

// Acquire pins the process-global NVML library and returns it. The first
// Acquire loads the DLL (once) and runs nvmlInit_v2; later Acquires only
// bump the reference count — a coexisting holder's driver state stays
// exactly as initialized. NVML_ERROR_ALREADY_INITIALIZED is tolerated
// (defensive: it can only appear if state was left initialized outside the
// manager, e.g. a previous Shutdown erroring mid-teardown).
//
// On failure refs stays 0 and the manager stays retry-safe: the next Acquire
// re-runs the failed step. The returned *Library is only valid while at
// least one ref is held AND the call that uses it goes through this manager
// (the query wrappers enforce both).
func (m *lifecycleManager) Acquire() (*Library, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refs == 0 {
		if m.lib == nil {
			newLib := m.hooks.newLib
			if newLib == nil {
				newLib = New
			}
			lib, err := newLib()
			if err != nil {
				return nil, err
			}
			m.lib = lib
		}
		initLib := m.hooks.initLib
		if initLib == nil {
			initLib = (*Library).Init
		}
		if err := initLib(m.lib); err != nil && !errors.Is(err, ErrAlreadyInit) {
			return nil, err
		}
	}
	m.refs++
	return m.lib, nil
}

// Release unpins one reference. The LAST release (1→0 edge) runs
// nvmlShutdown; any other release only decrements. Releasing with refs==0
// is a no-op success — double-Shutdown is impossible by construction.
//
// The shared *Library is deliberately KEPT after the last release so the
// next Acquire re-Inits without re-resolving the DLL mapping. The manager
// mutex means an in-flight query either finished before this call (state
// was alive) or now sees refs==0 (ErrUninitialized) — never a call racing
// nvmlShutdown.
func (m *lifecycleManager) Release() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refs == 0 {
		return nil // idempotent: no double-Shutdown, ever
	}
	m.refs--
	if m.refs > 0 {
		return nil // other holders keep the driver state alive
	}
	shutLib := m.hooks.shutLib
	if shutLib == nil {
		shutLib = (*Library).Shutdown
	}
	return shutLib(m.lib)
}

// Refs reports the current reference count (tests and diagnostics).
func (m *lifecycleManager) Refs() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.refs
}

// ---------------------------------------------------------------------------
// Query wrappers — the ONLY path from production code into native calls.
//
// Every wrapper holds m.mu for the whole native call and rejects refs==0
// with ErrUninitialized BEFORE touching the DLL. That single gate is what
// guarantees "no in-flight native call during the final nvmlShutdown":
// the last Release needs m.mu, so it can only run after the call returned.
// ---------------------------------------------------------------------------

// DeviceCount returns the number of GPUs visible to NVML.
func (m *lifecycleManager) DeviceCount() (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refs == 0 {
		return 0, ErrUninitialized
	}
	return m.lib.DeviceCount()
}

// GetHandleByIndex resolves a device index to its opaque handle.
func (m *lifecycleManager) GetHandleByIndex(idx int) (DeviceHandle, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refs == 0 {
		return DeviceHandle{}, ErrUninitialized
	}
	return m.lib.GetHandleByIndex(idx)
}

// GetUUID returns a device's globally-unique immutable identifier.
func (m *lifecycleManager) GetUUID(h DeviceHandle) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refs == 0 {
		return "", ErrUninitialized
	}
	return m.lib.GetUUID(h)
}

// GetName returns a device's product name.
func (m *lifecycleManager) GetName(h DeviceHandle) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refs == 0 {
		return "", ErrUninitialized
	}
	return m.lib.GetName(h)
}

// GetPciInfo returns a device's PCI identity.
func (m *lifecycleManager) GetPciInfo(h DeviceHandle) (PciInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refs == 0 {
		return PciInfo{}, ErrUninitialized
	}
	return m.lib.GetPciInfo(h)
}

// DriverVersion returns the installed NVIDIA driver version (global).
func (m *lifecycleManager) DriverVersion() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refs == 0 {
		return "", ErrUninitialized
	}
	return m.lib.DriverVersion()
}

// GetDriverModel returns a device's current and pending driver model.
func (m *lifecycleManager) GetDriverModel(h DeviceHandle) (current, pending DriverModel, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refs == 0 {
		return 0, 0, ErrUninitialized
	}
	return m.lib.GetDriverModel(h)
}

// GetUtilization returns core + memory-bandwidth utilization (0-100).
func (m *lifecycleManager) GetUtilization(h DeviceHandle) (Utilization, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refs == 0 {
		return Utilization{}, ErrUninitialized
	}
	return m.lib.GetUtilization(h)
}

// GetMemoryInfo returns device memory in bytes.
func (m *lifecycleManager) GetMemoryInfo(h DeviceHandle) (MemoryInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refs == 0 {
		return MemoryInfo{}, ErrUninitialized
	}
	return m.lib.GetMemoryInfo(h)
}

// GetTemperature returns a device sensor reading in degrees Celsius.
func (m *lifecycleManager) GetTemperature(h DeviceHandle, sensor TemperatureSensor) (float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refs == 0 {
		return 0, ErrUninitialized
	}
	return m.lib.GetTemperature(h, sensor)
}

// GetClockInfo returns a clock domain's frequency in MHz.
func (m *lifecycleManager) GetClockInfo(h DeviceHandle, ct ClockType) (float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refs == 0 {
		return 0, ErrUninitialized
	}
	return m.lib.GetClockInfo(h, ct)
}

// GetFanSpeed returns the fan speed in percent (0-100).
func (m *lifecycleManager) GetFanSpeed(h DeviceHandle) (float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refs == 0 {
		return 0, ErrUninitialized
	}
	return m.lib.GetFanSpeed(h)
}

// GetPowerUsage returns board power in milliwatts.
func (m *lifecycleManager) GetPowerUsage(h DeviceHandle) (float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refs == 0 {
		return 0, ErrUninitialized
	}
	return m.lib.GetPowerUsage(h)
}

// GetPerformanceState returns the active performance state (P0..P12).
func (m *lifecycleManager) GetPerformanceState(h DeviceHandle) (PerformanceState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refs == 0 {
		return 0, ErrUninitialized
	}
	return m.lib.GetPerformanceState(h)
}

// ---------------------------------------------------------------------------
// Package-level API (delegates to globalLifecycle).
// ---------------------------------------------------------------------------

// Acquire pins the process-global NVML lifecycle; see
// lifecycleManager.Acquire. Production callers: the hardware package's
// nvmlProvider.Init only.
func Acquire() (*Library, error) { return globalLifecycle.Acquire() }

// Release unpins one lifecycle reference; see lifecycleManager.Release.
// Production callers: the hardware package's nvmlProvider.Shutdown only.
func Release() error { return globalLifecycle.Release() }

// Refs reports the process-global lifecycle reference count.
func Refs() int { return globalLifecycle.Refs() }

// DeviceCount queries the driver through the lifecycle gate.
func DeviceCount() (int, error) { return globalLifecycle.DeviceCount() }

// GetHandleByIndex queries the driver through the lifecycle gate.
func GetHandleByIndex(idx int) (DeviceHandle, error) { return globalLifecycle.GetHandleByIndex(idx) }

// GetUUID queries the driver through the lifecycle gate.
func GetUUID(h DeviceHandle) (string, error) { return globalLifecycle.GetUUID(h) }

// GetName queries the driver through the lifecycle gate.
func GetName(h DeviceHandle) (string, error) { return globalLifecycle.GetName(h) }

// GetPciInfo queries the driver through the lifecycle gate.
func GetPciInfo(h DeviceHandle) (PciInfo, error) { return globalLifecycle.GetPciInfo(h) }

// DriverVersion queries the driver through the lifecycle gate.
func DriverVersion() (string, error) { return globalLifecycle.DriverVersion() }

// GetDriverModel queries the driver through the lifecycle gate.
func GetDriverModel(h DeviceHandle) (current, pending DriverModel, err error) {
	return globalLifecycle.GetDriverModel(h)
}

// GetUtilization queries the driver through the lifecycle gate.
func GetUtilization(h DeviceHandle) (Utilization, error) { return globalLifecycle.GetUtilization(h) }

// GetMemoryInfo queries the driver through the lifecycle gate.
func GetMemoryInfo(h DeviceHandle) (MemoryInfo, error) { return globalLifecycle.GetMemoryInfo(h) }

// GetTemperature queries the driver through the lifecycle gate.
func GetTemperature(h DeviceHandle, sensor TemperatureSensor) (float64, error) {
	return globalLifecycle.GetTemperature(h, sensor)
}

// GetClockInfo queries the driver through the lifecycle gate.
func GetClockInfo(h DeviceHandle, ct ClockType) (float64, error) {
	return globalLifecycle.GetClockInfo(h, ct)
}

// GetFanSpeed queries the driver through the lifecycle gate.
func GetFanSpeed(h DeviceHandle) (float64, error) { return globalLifecycle.GetFanSpeed(h) }

// GetPowerUsage queries the driver through the lifecycle gate.
func GetPowerUsage(h DeviceHandle) (float64, error) { return globalLifecycle.GetPowerUsage(h) }

// GetPerformanceState queries the driver through the lifecycle gate.
func GetPerformanceState(h DeviceHandle) (PerformanceState, error) {
	return globalLifecycle.GetPerformanceState(h)
}
