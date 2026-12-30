// Package hardware collects Windows-native hardware metrics (GPU via NVML,
// CPU/memory via gopsutil) independently of the Basalt engine. It is the sole
// hardware data source in REAL mode; demo mode keeps using the mock collector's
// fake hardware. See docs/PHASE4-FREEZE.md for the full contract.
//
// This file holds the FROZEN shared contract (interfaces + value types + errors)
// owned by the lead. Implementations live in per-agent files:
//   - provider_nvml.go / provider_mock.go + nvml/ (Agent A): real + mock GPUProvider
//   - sysprovider.go + cpu*/memory* (Agent B): gopsutil SysProvider
//   - collector.go / history.go / static.go (Agent C): HardwareCollector + ring
//
// Do NOT edit the declarations here without lead sign-off — every agent codes
// against these exact signatures.
package hardware

import (
	"errors"
	"time"

	"tokenmonitor/internal/model"
)

// ---------------------------------------------------------------------------
// Sentinel errors (freeze §3.1). Map to NVML error codes / not-supported states.
// ---------------------------------------------------------------------------

var (
	// ErrNoPermission: NVML init/access denied (driver not loaded, insufficient
	// rights, or GPU in a state NVML cannot query).
	ErrNoPermission = errors.New("hardware: NVML permission denied or driver unavailable")
	// ErrNotSupported: the sensor/field is absent on this device (e.g. fan on
	// TCC, power draw on T400). Callers render null, never 0.
	ErrNotSupported = errors.New("hardware: sensor not supported")
	// ErrUninitialized: provider used before Init (or after Shutdown).
	ErrUninitialized = errors.New("hardware: provider not initialized")
	// ErrUnknownDevice: device index out of range / device disappeared.
	ErrUnknownDevice = errors.New("hardware: unknown or disappeared device")
)

// ---------------------------------------------------------------------------
// GPU provider contract (Agent A implements; freeze §3.1).
// ---------------------------------------------------------------------------

// DeviceInfo is a GPU's static identity, cached at enumeration and refreshed
// only on re-init. UUID is the stable primary key for history (freeze §D4).
type DeviceInfo struct {
	Index         int
	Name          *string
	UUID          *string // primary identity key
	PCIBusID      *string
	DriverVersion *string
	DriverMode    *string // "TCC" | "WDDM" | nil
}

// GPUSample is one GPU's dynamic metrics at an instant. A nil field means the
// sensor is absent or errored — NEVER 0-filled (freeze §D6). Units per §D5.
type GPUSample struct {
	UtilPct      *float64 // GPU utilization 0-100
	MemUtilPct   *float64 // memory-bandwidth ACTIVITY 0-100 (NVML utilization.memory)
	MemTotalB    *int64   // bytes
	MemUsedB     *int64   // bytes (= total - free)
	MemFreeB     *int64   // bytes
	TempC        *float64 // degrees C
	CoreClockMHZ *float64
	MemClockMHZ  *float64
	FanPct       *float64 // nil on TCC / no fan sensor
	PowerW       *float64 // nil when no power sensor (e.g. T400)
	PerfState    *string  // "P0".."P12" | nil
}

// GPUProvider is the GPU metrics source. The real implementation loads nvml.dll
// at runtime (no CGO); MockProvider (Agent A) injects failures for tests.
// Per-GPU fault isolation (freeze §D7): Sample(idx) error isolates to that GPU;
// Init error yields an empty GPU list + status.nvml_available=false.
type GPUProvider interface {
	Init() error               // nvmlInit; ErrNoPermission on access denied
	Shutdown() error           // nvmlShutdown (idempotent)
	DeviceCount() (int, error) // visible GPU count
	StaticInfo(idx int) (DeviceInfo, error)
	Sample(idx int) (GPUSample, error) // dynamic metrics; error isolates to idx
}

// ---------------------------------------------------------------------------
// System (CPU/memory) provider contract (Agent B implements; freeze §3.2).
// ---------------------------------------------------------------------------

// CPUStatic is the CPU's static identity. This box is dual-socket
// (2× Xeon 8168): Sockets=2, Cores=48, Threads=96 (processor groups >64).
type CPUStatic struct {
	Name    *string
	Sockets *int
	Cores   *int // physical cores total
	Threads *int // logical processors total
}

// SysProvider is the CPU/memory source. CPUPercent is stateful (holds the
// previous cumulative sample internally; returns nil on the first call — no
// previous value). Use gopsutil cpu.Times deltas, NOT the package-global
// cpu.Percent. used = total - available (freeze §D5/D6).
type SysProvider interface {
	CPUInfo() (CPUStatic, error)
	CPUPercent() (*float64, error) // 0-100; nil on first call / no previous sample
	MemInfo() (totalB, usedB, availB *int64, err error)
	SwapInfo() (totalB, usedB *int64, err error)
}

// ---------------------------------------------------------------------------
// Hub integration contract (Agent C implements; freeze §D2/§D10).
// ---------------------------------------------------------------------------

// HardwareSource is the hardware collector's face to the CollectorHub. In real
// mode the hub delegates SystemStatus/SystemHistory to it and filters the
// Basalt collector's "system" events; in demo mode it stays nil (mock collector
// supplies hardware).
type HardwareSource interface {
	SystemStatus() *model.SystemStatus
	SystemHistory(metric string, window time.Duration, gpuIdx int) []model.HistPoint
}

// ---------------------------------------------------------------------------
// System-history metric names (freeze §D9). Frozen set.
// ---------------------------------------------------------------------------

const (
	MetricGPUUtil = "gpu_util" // GPU utilization %
	MetricGPUMem  = "gpu_mem"  // GPU memory CAPACITY percent (used/total×100)
	MetricGPUTemp = "gpu_temp" // GPU temperature °C
	MetricCPU     = "cpu"      // CPU utilization %
	MetricMem     = "mem"      // system memory capacity percent
)

// HistoryMetrics is the ordered set of valid metric names for
// GET /api/v1/system/history.
var HistoryMetrics = []string{MetricGPUUtil, MetricGPUMem, MetricGPUTemp, MetricCPU, MetricMem}

// IsValidMetric reports whether m is a known history metric.
func IsValidMetric(m string) bool {
	for _, x := range HistoryMetrics {
		if x == m {
			return true
		}
	}
	return false
}
