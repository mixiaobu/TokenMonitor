// Package nvml provides runtime-loaded bindings to NVIDIA's NVML library
// (nvml.dll) via stdlib syscall.NewLazyDLL — no CGO, no CUDA toolkit, no
// build-time dependency, no env vars, no admin (freeze §D1, §3.1).
//
// DLL search order (freeze §3.1):
//  1. %SystemRoot%\System32\nvml.dll
//  2. C:\Program Files\NVIDIA Corporation\NVSMI\nvml.dll (+ x86 variant)
//  3. Driver store: %SystemRoot%\System32\DriverStore\FileRepository\nvml.inf_*\nvml.dll
//
// If no DLL is found, New returns ErrNoDLL — never a panic. Procedure lookup
// is lazy (syscall.LazyProc), and every call first ensures the DLL is loaded,
// so an unloadable DLL degrades gracefully into an error return.
//
// NVML return codes are mapped to sentinel errors (MapErr / NvmlError.Is):
// ErrNotSupported for absent sensors, ErrNoPermission, ErrUnknownDevice, etc.
// The hardware package's provider maps these onto the frozen sentinels in
// types.go.
package nvml

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// ---------------------------------------------------------------------------
// NVML return codes (nvml.h).
// ---------------------------------------------------------------------------

const (
	codeSuccess               = 0   // NVML_SUCCESS
	codeUninitialized         = 1   // NVML_ERROR_UNINITIALIZED
	codeInvalidArgument       = 2   // NVML_ERROR_INVALID_ARGUMENT
	codeNotSupported          = 3   // NVML_ERROR_NOT_SUPPORTED
	codeNoPermission          = 4   // NVML_ERROR_NO_PERMISSION
	codeAlreadyInitialized    = 5   // NVML_ERROR_ALREADY_INITIALIZED
	codeNotFound              = 6   // NVML_ERROR_NOT_FOUND
	codeInsufficientSize      = 7   // NVML_ERROR_INSUFFICIENT_SIZE
	codeInsufficientPower     = 8   // NVML_ERROR_INSUFFICIENT_POWER
	codeDriverNotLoaded       = 9   // NVML_ERROR_DRIVER_NOT_LOADED
	codeTimeout               = 10  // NVML_ERROR_TIMEOUT
	codeIrqIssue              = 11  // NVML_ERROR_IRQ_ISSUE
	codeLibraryNotFound       = 12  // NVML_ERROR_LIBRARY_NOT_FOUND
	codeFunctionNotFound      = 13  // NVML_ERROR_FUNCTION_NOT_FOUND
	codeCorruptedInforom      = 14  // NVML_ERROR_CORRUPTED_INFOROM
	codeGpuIsLost             = 15  // NVML_ERROR_GPU_IS_LOST
	codeResetRequired         = 16  // NVML_ERROR_RESET_REQUIRED
	codeOperatingSystem       = 17  // NVML_ERROR_OPERATING_SYSTEM
	codeLibRmVersionMismatch  = 18  // NVML_ERROR_LIB_RM_VERSION_MISMATCH
	codeInUse                 = 19  // NVML_ERROR_IN_USE
	codeMemory                = 20  // NVML_ERROR_MEMORY
	codeNoData                = 21  // NVML_ERROR_NO_DATA
	codeVgpuEccNotSupported   = 22  // NVML_ERROR_VGPU_ECC_NOT_SUPPORTED
	codeInsufficientResources = 23  // NVML_ERROR_INSUFFICIENT_RESOURCES
	codeUnknown               = 999 // NVML_ERROR_UNKNOWN
)

// ---------------------------------------------------------------------------
// Sentinel errors (package-local; provider_nvml.go maps these onto the frozen
// hardware sentinels in types.go).
// ---------------------------------------------------------------------------

var (
	// ErrNoDLL: nvml.dll not found (or present but unloadable). The caller
	// renders this as the "NVML unavailable" state (freeze §3.1).
	ErrNoDLL = errors.New("nvml: nvml.dll not found")
	// ErrNoPermission: NVML access denied / driver not loaded.
	ErrNoPermission = errors.New("nvml: permission denied or driver unavailable")
	// ErrNotSupported: the sensor/field is absent on this device.
	ErrNotSupported = errors.New("nvml: sensor not supported")
	// ErrUninitialized: NVML used before Init or after Shutdown.
	ErrUninitialized = errors.New("nvml: not initialized")
	// ErrUnknownDevice: device index out of range / device disappeared.
	ErrUnknownDevice = errors.New("nvml: unknown or disappeared device")
	// ErrInvalidArg: invalid argument.
	ErrInvalidArg = errors.New("nvml: invalid argument")
	// ErrAlreadyInit: nvmlInit called twice without Shutdown between.
	ErrAlreadyInit = errors.New("nvml: already initialized")
	// ErrNotFound: generic not-found.
	ErrNotFound = errors.New("nvml: not found")
	// ErrTimeout: operation timed out.
	ErrTimeout = errors.New("nvml: timeout")
	// ErrGpuLost: GPU is lost (hardware failure / reset required).
	ErrGpuLost = errors.New("nvml: GPU is lost")
	// ErrMemory: out of memory.
	ErrMemory = errors.New("nvml: out of memory")
	// ErrUnknown: unspecified error.
	ErrUnknown = errors.New("nvml: unknown error")
)

// NvmlError carries a raw NVML return code plus the failing function name.
type NvmlError struct {
	Code uint32
	Func string
}

func (e *NvmlError) Error() string {
	return fmt.Sprintf("nvml: %s: %s (code %d)", e.Func, ErrorString(e.Code), e.Code)
}

// Is enables errors.Is against this package's sentinels.
func (e *NvmlError) Is(target error) bool {
	switch target {
	case ErrNoPermission:
		return e.Code == codeNoPermission || e.Code == codeDriverNotLoaded
	case ErrNotSupported:
		return e.Code == codeNotSupported || e.Code == codeVgpuEccNotSupported
	case ErrUninitialized:
		return e.Code == codeUninitialized
	case ErrUnknownDevice:
		return e.Code == codeNotFound
	case ErrInvalidArg:
		return e.Code == codeInvalidArgument
	case ErrAlreadyInit:
		return e.Code == codeAlreadyInitialized
	case ErrNotFound:
		return e.Code == codeNotFound
	case ErrTimeout:
		return e.Code == codeTimeout
	case ErrGpuLost:
		return e.Code == codeGpuIsLost
	case ErrMemory:
		return e.Code == codeMemory
	case ErrUnknown:
		return e.Code == codeUnknown
	}
	return false
}

// MapErr converts a raw NVML return code to a Go error (nil for success).
// Non-success yields *NvmlError; errors.Is matches the sentinels above.
func MapErr(fn string, code uint32) error {
	if code == codeSuccess {
		return nil
	}
	return &NvmlError{Code: code, Func: fn}
}

// ErrorString returns the human-readable string for an NVML return code
// (nvmlErrorString). Falls back to a code-based description when the DLL is
// unavailable or the symbol is missing.
func ErrorString(code uint32) string {
	l, err := shared()
	if err == nil {
		if p := l.procErrorString; p != nil {
			if ret, _, lerr := p.Call(uintptr(code)); lerr == nil && ret != 0 {
				return readCString(ret)
			}
		}
	}
	return fmt.Sprintf("NVML error %d", code)
}

// ---------------------------------------------------------------------------
// DLL search (freeze §3.1).
// ---------------------------------------------------------------------------

// FindDLL locates nvml.dll and returns its full path. Search order:
// %SystemRoot%\System32 → Program Files\NVIDIA Corporation\NVSMI →
// DriverStore\FileRepository\nvml.inf_* (most recently written wins).
// Returns ErrNoDLL if nothing is found. Never panics.
func FindDLL() (string, error) {
	systemRoot := os.Getenv("SystemRoot")
	if systemRoot == "" {
		systemRoot = `C:\Windows`
	}

	// 1. System32 (modern drivers install nvml.dll here).
	if p := filepath.Join(systemRoot, "System32", "nvml.dll"); fileExists(p) {
		return p, nil
	}

	// 2. NVSMI directory (older driver layout).
	programFiles := os.Getenv("ProgramFiles")
	if programFiles == "" {
		programFiles = `C:\Program Files`
	}
	if p := filepath.Join(programFiles, "NVIDIA Corporation", "NVSMI", "nvml.dll"); fileExists(p) {
		return p, nil
	}
	programFilesX86 := os.Getenv("ProgramFiles(x86)")
	if programFilesX86 == "" {
		programFilesX86 = `C:\Program Files (x86)`
	}
	if p := filepath.Join(programFilesX86, "NVIDIA Corporation", "NVSMI", "nvml.dll"); fileExists(p) {
		return p, nil
	}

	// 3. Driver store fallback (DCH drivers): nvml.inf_* directories. Several
	//    versions may be present; the most recently written one belongs to the
	//    active driver.
	dsRoot := filepath.Join(systemRoot, "System32", "DriverStore", "FileRepository")
	matches, err := filepath.Glob(filepath.Join(dsRoot, "nvml.inf_*", "nvml.dll"))
	if err == nil && len(matches) > 0 {
		best, bestMod := matches[0], modTime(matches[0])
		for _, m := range matches[1:] {
			if t := modTime(m); t.After(bestMod) {
				best, bestMod = m, t
			}
		}
		return best, nil
	}

	return "", ErrNoDLL
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func modTime(path string) time.Time {
	fi, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}

// ---------------------------------------------------------------------------
// NVML C structs (layout must match nvml.h exactly).
// ---------------------------------------------------------------------------

// nvmlDevice is an opaque device handle (pointer-sized in the C API).
type nvmlDevice uintptr

// nvmlPciInfo mirrors nvmlPciInfo_t. Only domain/bus/device are read; the
// trailing fields keep the struct size/layout aligned with the C definition.
type nvmlPciInfo struct {
	busIdLegacy    [16]byte // deprecated legacy "BB:DD.F" string
	domain         uint32
	bus            uint32
	device         uint32
	pciDeviceID    uint32
	pciSubSystemID uint32
	reserved       [30]uint32
	badPciStatus   uint32
}

// nvmlUtilization mirrors nvmlUtilization_t (both percent, 0-100).
type nvmlUtilization struct {
	gpu    uint32 // GPU core utilization
	memory uint32 // memory-bandwidth ACTIVITY (not capacity)
}

// nvmlMemory mirrors nvmlMemory_t (all values in bytes).
type nvmlMemory struct {
	total uint64
	free  uint64
	used  uint64
}

// ---------------------------------------------------------------------------
// Library: lazy-loaded nvml.dll + bound procedures.
// ---------------------------------------------------------------------------

// Library holds the located nvml.dll and its lazily-bound procedures. All
// methods are safe for concurrent use (NVML is thread-safe; LazyProc.Find and
// LazyDLL.Load are internally synchronized).
type Library struct {
	dll *syscall.LazyDLL

	loadOnce sync.Once
	loadErr  error

	procInit        *syscall.LazyProc
	procShutdown    *syscall.LazyProc
	procErrorString *syscall.LazyProc
	procGetCount    *syscall.LazyProc
	procGetHandle   *syscall.LazyProc
	procGetName     *syscall.LazyProc
	procGetUUID     *syscall.LazyProc
	procGetPciInfo  *syscall.LazyProc
	procDriverVer   *syscall.LazyProc
	procDriverModel *syscall.LazyProc
	procUtilization *syscall.LazyProc
	procMemoryInfo  *syscall.LazyProc
	procTemperature *syscall.LazyProc
	procClockInfoV2 *syscall.LazyProc // nvmlDeviceGetClockInfo_v2 (Linux alias)
	procClockInfo   *syscall.LazyProc // nvmlDeviceGetClockInfo (the ONLY export on Windows DLLs)
	procFanSpeed    *syscall.LazyProc
	procPowerUsage  *syscall.LazyProc
	procPerfState   *syscall.LazyProc
}

// New locates nvml.dll (FindDLL) and prepares lazy procedure bindings. The
// DLL bytes are not mapped until the first call (syscall.LazyDLL), so New
// itself only fails when no DLL file exists.
func New() (*Library, error) {
	path, err := FindDLL()
	if err != nil {
		return nil, err
	}
	dll := syscall.NewLazyDLL(path)
	return &Library{
		dll:             dll,
		procInit:        dll.NewProc("nvmlInit_v2"),
		procShutdown:    dll.NewProc("nvmlShutdown"),
		procErrorString: dll.NewProc("nvmlErrorString"),
		procGetCount:    dll.NewProc("nvmlDeviceGetCount_v2"),
		procGetHandle:   dll.NewProc("nvmlDeviceGetHandleByIndex_v2"),
		procGetName:     dll.NewProc("nvmlDeviceGetName"),
		procGetUUID:     dll.NewProc("nvmlDeviceGetUUID"),
		procGetPciInfo:  dll.NewProc("nvmlDeviceGetPciInfo_v3"),
		procDriverVer:   dll.NewProc("nvmlSystemGetDriverVersion"),
		procDriverModel: dll.NewProc("nvmlDeviceGetDriverModel_v2"),
		procUtilization: dll.NewProc("nvmlDeviceGetUtilizationRates"),
		procMemoryInfo:  dll.NewProc("nvmlDeviceGetMemoryInfo"),
		procTemperature: dll.NewProc("nvmlDeviceGetTemperature"),
		// Windows DLLs export only the unsuffixed nvmlDeviceGetClockInfo
		// (verified on driver 582.99); the _v2 alias exists on Linux. Bind
		// both; GetClockInfo prefers _v2 and falls back.
		procClockInfoV2: dll.NewProc("nvmlDeviceGetClockInfo_v2"),
		procClockInfo:   dll.NewProc("nvmlDeviceGetClockInfo"),
		procFanSpeed:    dll.NewProc("nvmlDeviceGetFanSpeed"),
		procPowerUsage:  dll.NewProc("nvmlDeviceGetPowerUsage"),
		procPerfState:   dll.NewProc("nvmlDeviceGetPerformanceState"),
	}, nil
}

// load ensures the DLL is mapped exactly once, converting a load failure into
// ErrNoDLL so an unloadable DLL degrades gracefully instead of panicking
// (freeze §3.1: "LazyDLL 加载失败不得崩进程").
func (l *Library) load() error {
	l.loadOnce.Do(func() { l.loadErr = l.dll.Load() })
	if l.loadErr != nil {
		return fmt.Errorf("%w: %w", ErrNoDLL, l.loadErr)
	}
	return nil
}

// call invokes a bound procedure exactly once: it loads the DLL first
// (graceful degradation), resolves the proc address, performs the syscall,
// and maps the NVML return code.
func (l *Library) call(p *syscall.LazyProc, fn string, args ...uintptr) (uintptr, error) {
	if err := l.load(); err != nil {
		return 0, err
	}
	return l.callFound(p, fn, args...)
}

// callFound performs the syscall for an already-resolved proc (the DLL is
// known loaded; the symbol's presence is the caller's concern).
func (l *Library) callFound(p *syscall.LazyProc, fn string, args ...uintptr) (uintptr, error) {
	if err := p.Find(); err != nil {
		// DLL loaded but the symbol is absent (very old driver).
		return 0, fmt.Errorf("nvml: %s: symbol not found: %w", fn, err)
	}
	r1, _, _ := syscall.SyscallN(p.Addr(), args...)
	return r1, MapErr(fn, uint32(r1))
}

// ---------------------------------------------------------------------------
// High-level bindings.
// ---------------------------------------------------------------------------

// Init calls nvmlInit_v2.
func (l *Library) Init() error {
	_, err := l.call(l.procInit, "nvmlInit_v2")
	return err
}

// Shutdown calls nvmlShutdown.
func (l *Library) Shutdown() error {
	_, err := l.call(l.procShutdown, "nvmlShutdown")
	return err
}

// DeviceCount calls nvmlDeviceGetCount_v2.
func (l *Library) DeviceCount() (int, error) {
	var count uint32
	_, err := l.call(l.procGetCount, "nvmlDeviceGetCount_v2", uintptr(unsafe.Pointer(&count)))
	if err != nil {
		return 0, err
	}
	return int(count), nil
}

// DeviceHandle is an opaque per-device handle (nvmlDevice_t).
type DeviceHandle struct {
	h nvmlDevice
}

// GetHandleByIndex calls nvmlDeviceGetHandleByIndex_v2.
func (l *Library) GetHandleByIndex(idx int) (DeviceHandle, error) {
	var h nvmlDevice
	_, err := l.call(l.procGetHandle, "nvmlDeviceGetHandleByIndex_v2", uintptr(idx), uintptr(unsafe.Pointer(&h)))
	if err != nil {
		return DeviceHandle{}, err
	}
	return DeviceHandle{h: h}, nil
}

// GetUUID calls nvmlDeviceGetUUID. Buffer 128 ≥ NVML_DEVICE_UUID_V2_BUFFER_SIZE (96).
func (l *Library) GetUUID(h DeviceHandle) (string, error) {
	const bufSize = 128
	buf := make([]byte, bufSize)
	_, err := l.call(l.procGetUUID, "nvmlDeviceGetUUID", uintptr(h.h), uintptr(unsafe.Pointer(&buf[0])), bufSize)
	if err != nil {
		return "", err
	}
	return readCStringSlice(buf), nil
}

// GetName calls nvmlDeviceGetName (product name, e.g. "Tesla V100-PCIE-32GB").
// Buffer 128 ≥ NVML_DEVICE_NAME_V2_BUFFER_SIZE (96).
func (l *Library) GetName(h DeviceHandle) (string, error) {
	const bufSize = 128
	buf := make([]byte, bufSize)
	_, err := l.call(l.procGetName, "nvmlDeviceGetName", uintptr(h.h), uintptr(unsafe.Pointer(&buf[0])), bufSize)
	if err != nil {
		return "", err
	}
	return readCStringSlice(buf), nil
}

// PciInfo is the PCI identity of a device. NVML exposes domain/bus/device but
// not the function number; GPUs enumerated by NVML are function 0, rendered
// as ".0" (matches nvidia-smi pci.bus_id).
type PciInfo struct {
	Domain uint32
	Bus    uint32
	Device uint32
}

// FormatPCIBusID renders the PCI identity in nvidia-smi pci.bus_id format
// "DDDDDDDD:BB:DD.0" (domain:bus:device.function — uppercase hex, function 0).
func FormatPCIBusID(info PciInfo) string {
	return fmt.Sprintf("%08X:%02X:%02X.0", info.Domain, info.Bus, info.Device)
}

// GetPciInfo calls nvmlDeviceGetPciInfo_v3.
func (l *Library) GetPciInfo(h DeviceHandle) (PciInfo, error) {
	var info nvmlPciInfo
	_, err := l.call(l.procGetPciInfo, "nvmlDeviceGetPciInfo_v3", uintptr(h.h), uintptr(unsafe.Pointer(&info)))
	if err != nil {
		return PciInfo{}, err
	}
	return PciInfo{Domain: info.domain, Bus: info.bus, Device: info.device}, nil
}

// DriverVersion calls nvmlSystemGetDriverVersion (global, not per-device).
func (l *Library) DriverVersion() (string, error) {
	const bufSize = 80 // NVML_SYSTEM_DRIVER_VERSION_BUFFER_SIZE
	buf := make([]byte, bufSize)
	_, err := l.call(l.procDriverVer, "nvmlSystemGetDriverVersion", uintptr(unsafe.Pointer(&buf[0])), bufSize)
	if err != nil {
		return "", err
	}
	return readCStringSlice(buf), nil
}

// DriverModel is the Windows driver model of a device.
//
// NOTE: the nvml.h enum values are the reverse of what the names suggest:
// NVML_DRIVER_WDDM = 0 (display device), NVML_DRIVER_WDM = 1 (the "TCC"
// generic-compute model), NVML_DRIVER_MCDM = 2 (Microsoft Compute Driver
// Model, newer drivers / Win11 23H2+). Verified empirically on driver
// 582.99: V100 (TCC per nvidia-smi) reports 1, T400 (WDDM) reports 0.
type DriverModel uint32

const (
	DriverModelWDDM DriverModel = 0 // NVML_DRIVER_WDDM — GPU treated as a display device
	DriverModelTCC  DriverModel = 1 // NVML_DRIVER_WDM  — "TCC" generic compute device
	DriverModelMCDM DriverModel = 2 // NVML_DRIVER_MCDM — Microsoft Compute Driver Model
)

// String returns "WDDM", "TCC" or "MCDM".
func (m DriverModel) String() string {
	switch m {
	case DriverModelWDDM:
		return "WDDM"
	case DriverModelTCC:
		return "TCC"
	case DriverModelMCDM:
		return "MCDM"
	default:
		return fmt.Sprintf("unknown(%d)", uint32(m))
	}
}

// GetDriverModel calls nvmlDeviceGetDriverModel_v2; returns current + pending.
func (l *Library) GetDriverModel(h DeviceHandle) (current, pending DriverModel, err error) {
	var cur, pend uint32
	_, err = l.call(l.procDriverModel, "nvmlDeviceGetDriverModel_v2",
		uintptr(h.h), uintptr(unsafe.Pointer(&cur)), uintptr(unsafe.Pointer(&pend)))
	if err != nil {
		return 0, 0, err
	}
	return DriverModel(cur), DriverModel(pend), nil
}

// Utilization holds the two NVML utilization rates (percent, 0-100).
type Utilization struct {
	GPU    uint32 // GPU core utilization
	Memory uint32 // memory-bandwidth ACTIVITY (not capacity)
}

// GetUtilization calls nvmlDeviceGetUtilizationRates.
func (l *Library) GetUtilization(h DeviceHandle) (Utilization, error) {
	var u nvmlUtilization
	_, err := l.call(l.procUtilization, "nvmlDeviceGetUtilizationRates", uintptr(h.h), uintptr(unsafe.Pointer(&u)))
	if err != nil {
		return Utilization{}, err
	}
	return Utilization{GPU: u.gpu, Memory: u.memory}, nil
}

// MemoryInfo holds device memory in bytes.
type MemoryInfo struct {
	Total uint64
	Free  uint64
	Used  uint64
}

// GetMemoryInfo calls nvmlDeviceGetMemoryInfo.
func (l *Library) GetMemoryInfo(h DeviceHandle) (MemoryInfo, error) {
	var m nvmlMemory
	_, err := l.call(l.procMemoryInfo, "nvmlDeviceGetMemoryInfo", uintptr(h.h), uintptr(unsafe.Pointer(&m)))
	if err != nil {
		return MemoryInfo{}, err
	}
	return MemoryInfo{Total: m.total, Free: m.free, Used: m.used}, nil
}

// TemperatureSensor selects which temperature sensor to read.
type TemperatureSensor uint32

const (
	TemperatureGPU TemperatureSensor = 0 // GPU core (NVML_TEMPERATURE_GPU)
)

// GetTemperature calls nvmlDeviceGetTemperature (degrees Celsius).
func (l *Library) GetTemperature(h DeviceHandle, sensor TemperatureSensor) (float64, error) {
	var temp uint32
	_, err := l.call(l.procTemperature, "nvmlDeviceGetTemperature",
		uintptr(h.h), uintptr(sensor), uintptr(unsafe.Pointer(&temp)))
	if err != nil {
		return 0, err
	}
	return float64(temp), nil
}

// ClockType selects the clock domain. Values per nvmlClockType_t — NOTE:
// NVML_CLOCK_MEM is 2, not 1 (1 is the SM clock). Verified empirically on
// driver 582.99: V100 type0=1380 (gr), type1=1380 (sm), type2=877 (mem),
// matching nvidia-smi clocks.gr/clocks.sm/clocks.mem exactly.
type ClockType uint32

const (
	ClockTypeCore  ClockType = 0 // graphics clock (NVML_CLOCK_GRAPHICS)
	ClockTypeSM    ClockType = 1 // SM clock (NVML_CLOCK_SM)
	ClockTypeMem   ClockType = 2 // memory clock (NVML_CLOCK_MEM)
	ClockTypeVideo ClockType = 3 // video processor clock (NVML_CLOCK_VIDEO)
)

// GetClockInfo calls nvmlDeviceGetClockInfo_v2 (MHz). Windows DLLs export
// only the unsuffixed nvmlDeviceGetClockInfo (the _v2 alias is Linux-only,
// verified on driver 582.99), so the versioned symbol is preferred when
// present and the unsuffixed one is the fallback. Symbol absence is the only
// reason to fall back; real NVML errors propagate as-is.
func (l *Library) GetClockInfo(h DeviceHandle, ct ClockType) (float64, error) {
	var mhz uint32
	args := []uintptr{uintptr(h.h), uintptr(ct), uintptr(unsafe.Pointer(&mhz))}
	if err := l.load(); err != nil {
		return 0, err
	}
	cands := []struct {
		p  *syscall.LazyProc
		fn string
	}{
		{l.procClockInfoV2, "nvmlDeviceGetClockInfo_v2"},
		{l.procClockInfo, "nvmlDeviceGetClockInfo"},
	}
	for _, c := range cands {
		if c.p == nil {
			continue
		}
		if err := c.p.Find(); err == nil {
			if _, err := l.callFound(c.p, c.fn, args...); err != nil {
				return 0, err
			}
			return float64(mhz), nil
		}
	}
	return 0, fmt.Errorf("nvml: nvmlDeviceGetClockInfo: symbol not found in nvml.dll")
}

// GetFanSpeed calls nvmlDeviceGetFanSpeed (percent, 0-100). ErrNotSupported
// when the device has no controllable fan (e.g. TCC-mode GPUs).
func (l *Library) GetFanSpeed(h DeviceHandle) (float64, error) {
	var speed uint32
	_, err := l.call(l.procFanSpeed, "nvmlDeviceGetFanSpeed", uintptr(h.h), uintptr(unsafe.Pointer(&speed)))
	if err != nil {
		return 0, err
	}
	return float64(speed), nil
}

// GetPowerUsage calls nvmlDeviceGetPowerUsage (milliwatts). ErrNotSupported
// when the board has no power sensor (e.g. T400).
func (l *Library) GetPowerUsage(h DeviceHandle) (float64, error) {
	var mw uint32
	_, err := l.call(l.procPowerUsage, "nvmlDeviceGetPowerUsage", uintptr(h.h), uintptr(unsafe.Pointer(&mw)))
	if err != nil {
		return 0, err
	}
	return float64(mw), nil
}

// PerformanceState is the active performance state (P0..P12).
type PerformanceState uint32

// GetPerformanceState calls nvmlDeviceGetPerformanceState.
func (l *Library) GetPerformanceState(h DeviceHandle) (PerformanceState, error) {
	var ps uint32
	_, err := l.call(l.procPerfState, "nvmlDeviceGetPerformanceState", uintptr(h.h), uintptr(unsafe.Pointer(&ps)))
	if err != nil {
		return 0, err
	}
	return PerformanceState(ps), nil
}

// String returns "P0".."P12" (or "P<n>" for unexpected values).
func (p PerformanceState) String() string {
	return fmt.Sprintf("P%d", uint32(p))
}

// ---------------------------------------------------------------------------
// C string helpers.
// ---------------------------------------------------------------------------

// readCStringSlice reads a NUL-terminated string from a Go-owned buffer.
func readCStringSlice(buf []byte) string {
	for i, b := range buf {
		if b == 0 {
			return string(buf[:i])
		}
	}
	return string(buf)
}

// readCString reads a NUL-terminated string from a C-owned address returned
// by a synchronous DLL call (nvmlErrorString returns a static DLL literal, so
// there is no GC-move concern). The nil-base pointer arithmetic keeps vet's
// unsafeptr pass satisfied — a bare uintptr→unsafe.Pointer conversion is
// flagged unless it is arithmetic on a pointer round-trip.
func readCString(addr uintptr) string {
	if addr == 0 {
		return ""
	}
	// NVML status strings are short; cap the scan to stay safe.
	const max = 256
	ptr := (*[max]byte)(unsafe.Pointer(uintptr(unsafe.Pointer(nil)) + addr))
	for i := 0; i < max; i++ {
		if ptr[i] == 0 {
			return string(ptr[:i])
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// Package-level shared library (process-wide NVML state is a singleton).
// ---------------------------------------------------------------------------

var (
	sharedOnce sync.Once
	sharedLib  *Library
	sharedErr  error
)

// shared returns the process-wide Library, creating it on first use. NVML's
// init/shutdown state is per-process, so a single Library instance avoids
// double-init races between providers.
func shared() (*Library, error) {
	sharedOnce.Do(func() { sharedLib, sharedErr = New() })
	return sharedLib, sharedErr
}
