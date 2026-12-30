// Real GPUProvider backed by runtime-loaded NVML (freeze §3.1). nvml.dll is
// located and mapped at Init time via syscall.NewLazyDLL — no CGO, no CUDA
// toolkit, no env vars, no admin, single binary.
//
// LIFECYCLE OWNERSHIP (0xc0000005 deep dive): the provider does NOT own the
// NVML init/shutdown lifecycle — the process-global nvml lifecycle manager
// (nvml/lifecycle.go) does. Init acquires one reference (the first reference
// runs nvmlInit_v2, later ones only count up) and Shutdown releases it
// (only the LAST release runs nvmlShutdown). Every native query goes through
// the manager's lifecycle gate, which serializes ALL native calls against
// Init/Shutdown under one mutex: a call either completes before the final
// nvmlShutdown or observes refs==0 and returns ErrUninitialized — never a
// use-after-teardown (the historical 0xc0000005: one provider's nvmlShutdown
// freeing driver state another provider's in-flight Sample was dereferencing,
// or a query landing mid-teardown → read AV at address 0x0 inside nvml.dll).
// The provider's own mutex still guards its Go-side fields (ready/static/
// driverVer) and keeps each provider's method sequence internally consistent.
//
// Unit conversions (freeze §D5): NVML memory is bytes (int64 passthrough),
// power is milliwatts → W (÷1000), clocks MHz, temperature °C, utilization
// 0-100, fan 0-100. A nil GPUSample field means the sensor is absent or
// errored — never 0-filled (freeze §D6): V100 fan (TCC, no controllable fan)
// and T400 power draw are the real-world cases on this box.
//
// Fault isolation (freeze §D7): every Sample(idx) error is isolated to that
// GPU; Init failure yields the "NVML unavailable" state (ErrNoPermission).
package hardware

import (
	"errors"
	"fmt"
	"sync"

	"tokenmonitor/internal/collector/hardware/nvml"
)

// nvmlProvider is the real GPUProvider. Construction never touches the DLL
// (NewNVMLProvider is cheap and infallible); nvml.dll is located and mapped
// on the first Init, through the process-global lifecycle manager.
type nvmlProvider struct {
	mu    sync.Mutex // guards all fields below; NVML calls run under this lock AND the manager's lifecycle lock
	ready bool       // true between successful Init and Shutdown; while true this provider holds exactly ONE lifecycle reference

	driverVer string             // nvmlSystemGetDriverVersion — global, cached at Init
	static    map[int]DeviceInfo // per-index StaticInfo cache (freeze: cached at enumeration, refreshed only on re-init)
}

var _ GPUProvider = (*nvmlProvider)(nil) // compile-time interface conformance

// NewNVMLProvider returns a GPUProvider backed by the real NVML driver. It
// never fails and never loads the DLL: call Init to locate nvml.dll and
// initialize the driver. Init returns ErrNoPermission when no DLL is found or
// the driver is unavailable (freeze §3.1/§D7).
func NewNVMLProvider() GPUProvider { return &nvmlProvider{} }

// Init acquires one reference on the process-global NVML lifecycle (the
// FIRST reference runs nvmlInit_v2; a reference held by a coexisting
// provider only counts up — its driver state stays exactly as initialized)
// and caches the global driver version. Double-Init without Shutdown is a
// success no-op; after Shutdown, Init re-acquires from scratch (freeze §D11
// reinit path). A failed Acquire leaves this provider uninitialized and
// holding no reference — the per-tick retry path (retryNVMLInitLocked) is
// safe to run repeatedly.
func (p *nvmlProvider) Init() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ready {
		return nil // idempotent
	}

	if _, err := nvml.Acquire(); err != nil {
		// No DLL found (or unloadable) / nvmlInit_v2 failed: NVML unavailable
		// state (freeze §3.1/§D7). No reference was taken; retry is safe.
		return fmt.Errorf("%w: %w", ErrNoPermission, err)
	}
	p.ready = true
	p.static = make(map[int]DeviceInfo)

	// Driver version is global (nvmlSystemGetDriverVersion) but reported per
	// device (freeze §D5). Failure here is non-fatal: StaticInfo renders a nil
	// DriverVersion instead.
	p.driverVer = ""
	if dv, err := nvml.DriverVersion(); err == nil {
		p.driverVer = dv
	}
	return nil
}

// Shutdown releases this provider's lifecycle reference and drops the
// StaticInfo cache. The driver's nvmlShutdown runs ONLY when this was the
// last reference — a coexisting provider's queries stay valid, and
// double-Shutdown is impossible by construction (manager.Release with
// refs==0 is a no-op success). Idempotent: Shutdown without (or after a
// previous) Init succeeds. The next Init re-enumerates devices from scratch
// (freeze §D11).
func (p *nvmlProvider) Shutdown() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.ready {
		return nil // idempotent: this provider holds no reference
	}
	p.ready = false
	p.static = nil
	p.driverVer = ""
	if err := nvml.Release(); err != nil && !errors.Is(err, nvml.ErrUninitialized) {
		return err
	}
	return nil
}

// DeviceCount returns the number of GPUs visible to NVML.
func (p *nvmlProvider) DeviceCount() (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.ready {
		return 0, ErrUninitialized
	}
	n, err := nvml.DeviceCount()
	if err != nil {
		return 0, mapNVMLErr(err)
	}
	return n, nil
}

// StaticInfo returns a GPU's static identity, cached at enumeration and
// refreshed only on re-init (freeze §D4/D11). Name, UUID and PCI bus ID are
// required (errors propagate); DriverVersion and DriverMode are best-effort
// (nil when unreadable — never 0-filled, freeze §D6).
func (p *nvmlProvider) StaticInfo(idx int) (DeviceInfo, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.ready {
		return DeviceInfo{}, ErrUninitialized
	}
	if idx < 0 {
		return DeviceInfo{}, ErrUnknownDevice
	}
	if info, ok := p.static[idx]; ok {
		return info, nil // cached (freeze §D4)
	}

	h, err := nvml.GetHandleByIndex(idx)
	if err != nil {
		return DeviceInfo{}, mapNVMLErr(err)
	}

	info := DeviceInfo{Index: idx}
	name, err := nvml.GetName(h)
	if err != nil {
		return DeviceInfo{}, mapNVMLErr(err)
	}
	info.Name = &name

	uuid, err := nvml.GetUUID(h)
	if err != nil {
		return DeviceInfo{}, mapNVMLErr(err)
	}
	info.UUID = &uuid

	pci, err := nvml.GetPciInfo(h)
	if err != nil {
		return DeviceInfo{}, mapNVMLErr(err)
	}
	pciID := nvml.FormatPCIBusID(pci)
	info.PCIBusID = &pciID

	if p.driverVer != "" {
		v := p.driverVer
		info.DriverVersion = &v
	}
	if cur, _, err := nvml.GetDriverModel(h); err == nil {
		mode := cur.String() // "TCC" | "WDDM"
		info.DriverMode = &mode
	}

	p.static[idx] = info
	return info, nil
}

// Sample reads one GPU's dynamic metrics. Per-GPU fault isolation (freeze
// §D7): a device that vanished or is out of range yields ErrUnknownDevice and
// affects no other GPU; sensors that are absent (ErrNotSupported — V100 fan,
// T400 power) leave the corresponding field nil instead of failing the sample.
func (p *nvmlProvider) Sample(idx int) (GPUSample, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.ready {
		return GPUSample{}, ErrUninitialized
	}
	if idx < 0 {
		return GPUSample{}, ErrUnknownDevice
	}

	h, err := nvml.GetHandleByIndex(idx)
	if err != nil {
		return GPUSample{}, mapNVMLErr(err)
	}

	s := GPUSample{}

	// Utilization: core + memory-bandwidth ACTIVITY (0-100, freeze §D5).
	if u, err := nvml.GetUtilization(h); err == nil {
		s.UtilPct = ptr(float64(u.GPU))
		s.MemUtilPct = ptr(float64(u.Memory))
	} else if !isAbsent(err) {
		return GPUSample{}, mapNVMLErr(err)
	}

	// Memory: bytes (int64 passthrough, freeze §D5).
	if m, err := nvml.GetMemoryInfo(h); err == nil {
		s.MemTotalB = ptr(int64(m.Total))
		s.MemFreeB = ptr(int64(m.Free))
		s.MemUsedB = ptr(int64(m.Used))
	} else if !isAbsent(err) {
		return GPUSample{}, mapNVMLErr(err)
	}

	// Temperature: degrees C (GPU core sensor).
	if t, err := nvml.GetTemperature(h, nvml.TemperatureGPU); err == nil {
		s.TempC = ptr(t)
	} else if !isAbsent(err) {
		return GPUSample{}, mapNVMLErr(err)
	}

	// Clocks: MHz. Core first, then memory (independent sensors).
	// NOTE: under heavy load the V100's NVML_CLOCK_GRAPHICS query has been
	// observed (driver 582.99, ~3 of 8 sampled runs) to transiently report
	// 0 MHz where nvidia-smi's own query reads 1380; it never reproduced in
	// 170+ tight-loop reads. A 0 MHz value is never a meaningful clock for an
	// active GPU (idle clocks are non-zero, and a truly-absent sensor errors
	// out through isAbsent below), so 0 is sanitized to nil — surfaced as N/A
	// rather than a misleading "0 MHz". This matches freeze §D5 nil-on-absent
	// and the mock provider, which already reports nil for the T400 mem clock.
	if mhz, err := nvml.GetClockInfo(h, nvml.ClockTypeCore); err == nil {
		if mhz > 0 {
			s.CoreClockMHZ = ptr(mhz)
		}
	} else if !isAbsent(err) {
		return GPUSample{}, mapNVMLErr(err)
	}
	if mhz, err := nvml.GetClockInfo(h, nvml.ClockTypeMem); err == nil {
		if mhz > 0 {
			s.MemClockMHZ = ptr(mhz)
		}
	} else if !isAbsent(err) {
		return GPUSample{}, mapNVMLErr(err)
	}

	// Fan: percent. Absent on TCC-mode boards (V100) → nil, never 0.
	if fan, err := nvml.GetFanSpeed(h); err == nil {
		s.FanPct = ptr(fan)
	} else if !isAbsent(err) {
		return GPUSample{}, mapNVMLErr(err)
	}

	// Power: NVML reports milliwatts → W (freeze §D5: W = mW ÷ 1000).
	// Absent on boards without a power sensor (T400) → nil.
	if mw, err := nvml.GetPowerUsage(h); err == nil {
		w := mw / 1000.0
		s.PowerW = ptr(w)
	} else if !isAbsent(err) {
		return GPUSample{}, mapNVMLErr(err)
	}

	// Performance state: "P0".."P12".
	if ps, err := nvml.GetPerformanceState(h); err == nil {
		state := ps.String()
		s.PerfState = ptr(state)
	} else if !isAbsent(err) {
		return GPUSample{}, mapNVMLErr(err)
	}

	return s, nil
}

// mapNVMLErr translates nvml package errors onto the frozen hardware
// sentinels (types.go). Unknown-device surface: NVML returns
// INVALID_ARGUMENT/NOT_FOUND for a vanished or out-of-range index; both map
// to ErrUnknownDevice so callers can distinguish "device gone" from "sensor
// absent" (freeze §D7).
func mapNVMLErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, nvml.ErrUnknownDevice), errors.Is(err, nvml.ErrInvalidArg):
		return ErrUnknownDevice
	case errors.Is(err, nvml.ErrNotSupported):
		return ErrNotSupported
	case errors.Is(err, nvml.ErrNoPermission):
		return ErrNoPermission
	case errors.Is(err, nvml.ErrUninitialized):
		return ErrUninitialized
	default:
		return err // preserves the *nvmlError detail for logs/tests
	}
}

// isAbsent reports whether err means "sensor not present on this device"
// (→ nil field, freeze §D6) rather than a real failure.
func isAbsent(err error) bool {
	return errors.Is(err, nvml.ErrNotSupported)
}

// ptr is a small generic helper for taking addresses of literals.
func ptr[T any](v T) *T { return &v }
