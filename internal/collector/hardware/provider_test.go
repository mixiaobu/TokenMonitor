// Tests for the GPU providers (Agent A ownership).
//
// Two suites:
//  1. MockProvider unit tests — fully deterministic, no NVML required. They
//     cover the abnormal-scenario building blocks Agent F needs: Init denial,
//     per-index Sample errors (fault isolation, freeze §D7), missing sensors
//     (nil fields, freeze §D6), device disappear/reappear, TCC/WDDM modes.
//  2. Real-NVML smoke test — skipped when no GPU/driver is present. It prints
//     StaticInfo+Sample for every device so the output can be compared against
//     nvidia-smi (cross-check table lives in the Phase 4 report).
package hardware

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"tokenmonitor/internal/collector/hardware/nvml"
)

// Compile-time interface conformance for both providers.
var (
	_ GPUProvider = (*nvmlProvider)(nil)
	_ GPUProvider = (*MockProvider)(nil)
)

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func f64(v float64) *float64 { return &v }
func i64(v int64) *int64     { return &v }
func str(s string) *string   { return &s }

// ---------------------------------------------------------------------------
// MockProvider unit tests (deterministic; no NVML)
// ---------------------------------------------------------------------------

func TestMockProviderHappyPath(t *testing.T) {
	m := NewMockProvider(MockBehavior{
		DeviceCount: 2,
		Devices: []MockDevice{
			{
				Info:   DeviceInfo{Index: 0, Name: str("Tesla V100-PCIE-32GB"), UUID: str("GPU-aaa"), DriverMode: str("TCC")},
				Sample: GPUSample{UtilPct: f64(97), FanPct: nil, PowerW: f64(135.66)},
			},
			{
				Info:   DeviceInfo{Index: 1, Name: str("NVIDIA T400 4GB"), UUID: str("GPU-bbb"), DriverMode: str("WDDM")},
				Sample: GPUSample{UtilPct: f64(1), FanPct: f64(38), PowerW: nil},
			},
		},
	})

	if err := m.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	// Double-Init is a success no-op (mirrors the real provider).
	if err := m.Init(); err != nil {
		t.Fatalf("double Init: %v", err)
	}

	n, err := m.DeviceCount()
	if err != nil || n != 2 {
		t.Fatalf("DeviceCount = (%d, %v), want (2, nil)", n, err)
	}

	info, err := m.StaticInfo(0)
	if err != nil {
		t.Fatalf("StaticInfo(0): %v", err)
	}
	if info.Name == nil || *info.Name != "Tesla V100-PCIE-32GB" {
		t.Errorf("StaticInfo(0).Name = %v", info.Name)
	}
	if info.DriverMode == nil || *info.DriverMode != "TCC" {
		t.Errorf("StaticInfo(0).DriverMode = %v, want TCC", info.DriverMode)
	}

	s, err := m.Sample(0)
	if err != nil {
		t.Fatalf("Sample(0): %v", err)
	}
	if s.UtilPct == nil || *s.UtilPct != 97 {
		t.Errorf("Sample(0).UtilPct = %v, want 97", s.UtilPct)
	}
	if s.FanPct != nil {
		t.Errorf("Sample(0).FanPct = %v, want nil (TCC has no fan sensor)", *s.FanPct)
	}
	if s.PowerW == nil || *s.PowerW != 135.66 {
		t.Errorf("Sample(0).PowerW = %v, want 135.66", s.PowerW)
	}

	// T400: power sensor absent → nil, never 0 (freeze §D6).
	s1, err := m.Sample(1)
	if err != nil {
		t.Fatalf("Sample(1): %v", err)
	}
	if s1.PowerW != nil {
		t.Errorf("Sample(1).PowerW = %v, want nil (T400 has no power sensor)", *s1.PowerW)
	}
	if s1.FanPct == nil || *s1.FanPct != 38 {
		t.Errorf("Sample(1).FanPct = %v, want 38", s1.FanPct)
	}

	st := m.Calls()
	if st.Init != 2 || st.DeviceCount != 1 {
		t.Errorf("Calls = %+v, want Init=2 DeviceCount=1", st)
	}
	if st.SampleByIdx[0] != 1 || st.SampleByIdx[1] != 1 {
		t.Errorf("Calls.SampleByIdx = %v, want {0:1 1:1}", st.SampleByIdx)
	}
}

func TestMockProviderInitDenied(t *testing.T) {
	m := NewMockProvider(MockBehavior{
		InitErr:     ErrNoPermission,
		DeviceCount: 2,
	})
	err := m.Init()
	if !errors.Is(err, ErrNoPermission) {
		t.Fatalf("Init err = %v, want ErrNoPermission", err)
	}
	// Every method must report ErrUninitialized after a denied Init.
	if _, err := m.DeviceCount(); !errors.Is(err, ErrUninitialized) {
		t.Errorf("DeviceCount err = %v, want ErrUninitialized", err)
	}
	if _, err := m.StaticInfo(0); !errors.Is(err, ErrUninitialized) {
		t.Errorf("StaticInfo err = %v, want ErrUninitialized", err)
	}
	if _, err := m.Sample(0); !errors.Is(err, ErrUninitialized) {
		t.Errorf("Sample err = %v, want ErrUninitialized", err)
	}
}

func TestMockProviderSampleFaultIsolation(t *testing.T) {
	// Freeze §D7: Sample(idx) error isolates to that GPU only.
	m := NewMockProvider(MockBehavior{
		DeviceCount: 2,
		Devices: []MockDevice{
			{Sample: GPUSample{UtilPct: f64(50)}},
			{SampleErr: ErrUnknownDevice}, // device 1 "gone"
		},
	})
	if err := m.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	s0, err := m.Sample(0)
	if err != nil {
		t.Fatalf("Sample(0): %v, want success (isolation)", err)
	}
	if s0.UtilPct == nil || *s0.UtilPct != 50 {
		t.Errorf("Sample(0).UtilPct = %v, want 50", s0.UtilPct)
	}
	if _, err := m.Sample(1); !errors.Is(err, ErrUnknownDevice) {
		t.Errorf("Sample(1) err = %v, want ErrUnknownDevice", err)
	}
	// Device 0 still samples fine afterwards.
	if _, err := m.Sample(0); err != nil {
		t.Errorf("Sample(0) after device-1 failure: %v", err)
	}
}

func TestMockProviderDisappearReappear(t *testing.T) {
	m := NewMockProvider(MockBehavior{
		DeviceCount: 1,
		Devices: []MockDevice{
			{Info: DeviceInfo{UUID: str("GPU-x")}, Sample: GPUSample{UtilPct: f64(10)}},
		},
	})
	if err := m.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if _, err := m.Sample(0); err != nil {
		t.Fatalf("Sample(0) before disappear: %v", err)
	}

	// Device disappears: Present=false, but DeviceCount still reports 1.
	m.SetDevice(0, MockDevice{Present: BoolPtr(false)})
	if n, _ := m.DeviceCount(); n != 1 {
		t.Errorf("DeviceCount after disappear = %d, want 1 (count unchanged)", n)
	}
	if _, err := m.StaticInfo(0); !errors.Is(err, ErrUnknownDevice) {
		t.Errorf("StaticInfo(0) after disappear err = %v, want ErrUnknownDevice", err)
	}
	if _, err := m.Sample(0); !errors.Is(err, ErrUnknownDevice) {
		t.Errorf("Sample(0) after disappear err = %v, want ErrUnknownDevice", err)
	}

	// Device reappears.
	m.SetDevice(0, MockDevice{Info: DeviceInfo{UUID: str("GPU-x")}, Sample: GPUSample{UtilPct: f64(20)}})
	s, err := m.Sample(0)
	if err != nil {
		t.Fatalf("Sample(0) after reappear: %v", err)
	}
	if s.UtilPct == nil || *s.UtilPct != 20 {
		t.Errorf("Sample(0).UtilPct after reappear = %v, want 20", s.UtilPct)
	}
}

func TestMockProviderOutOfRange(t *testing.T) {
	m := NewMockProvider(MockBehavior{DeviceCount: 1})
	if err := m.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if _, err := m.StaticInfo(5); !errors.Is(err, ErrUnknownDevice) {
		t.Errorf("StaticInfo(5) err = %v, want ErrUnknownDevice", err)
	}
	if _, err := m.Sample(-1); !errors.Is(err, ErrUnknownDevice) {
		t.Errorf("Sample(-1) err = %v, want ErrUnknownDevice", err)
	}
}

func TestMockProviderShutdownReinit(t *testing.T) {
	m := NewMockProvider(MockBehavior{DeviceCount: 1})
	if err := m.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	// Idempotent Shutdown (freeze: Shutdown without Init succeeds).
	if err := m.Shutdown(); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if err := m.Shutdown(); err != nil {
		t.Fatalf("double Shutdown: %v", err)
	}
	if _, err := m.Sample(0); !errors.Is(err, ErrUninitialized) {
		t.Errorf("Sample after Shutdown err = %v, want ErrUninitialized", err)
	}
	// Re-init (freeze §D11 reinit path).
	if err := m.Init(); err != nil {
		t.Fatalf("re-Init: %v", err)
	}
	if _, err := m.DeviceCount(); err != nil {
		t.Errorf("DeviceCount after re-Init: %v", err)
	}
}

func TestMockProviderCountError(t *testing.T) {
	m := NewMockProvider(MockBehavior{CountErr: errors.New("boom")})
	if err := m.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if _, err := m.DeviceCount(); err == nil || err.Error() != "boom" {
		t.Errorf("DeviceCount err = %v, want boom", err)
	}
}

// ---------------------------------------------------------------------------
// NVML error-mapping unit tests (no DLL required — pure code paths)
// ---------------------------------------------------------------------------

func TestNVMLMapErrMapping(t *testing.T) {
	cases := []struct {
		code uint32
		want error
	}{
		{6, ErrUnknownDevice}, // NVML_ERROR_NOT_FOUND
		{2, ErrUnknownDevice}, // NVML_ERROR_INVALID_ARGUMENT → unknown device surface
		{3, ErrNotSupported},  // NVML_ERROR_NOT_SUPPORTED
		{22, ErrNotSupported}, // NVML_ERROR_VGPU_ECC_NOT_SUPPORTED
		{4, ErrNoPermission},  // NVML_ERROR_NO_PERMISSION
		{9, ErrNoPermission},  // NVML_ERROR_DRIVER_NOT_LOADED
		{1, ErrUninitialized}, // NVML_ERROR_UNINITIALIZED
	}
	for _, c := range cases {
		err := mapNVMLErr(nvml.MapErr("test", c.code))
		if !errors.Is(err, c.want) {
			t.Errorf("mapNVMLErr(code %d) = %v, want %v", c.code, err, c.want)
		}
	}
	// Success maps to nil.
	if err := mapNVMLErr(nvml.MapErr("test", 0)); err != nil {
		t.Errorf("mapNVMLErr(success) = %v, want nil", err)
	}
	// Non-mapped codes keep their detail (errors.Is on sentinels is false).
	err := mapNVMLErr(nvml.MapErr("test", 999))
	if err == nil || errors.Is(err, ErrUnknownDevice) || errors.Is(err, ErrNotSupported) {
		t.Errorf("mapNVMLErr(code 999) = %v, want passthrough detail error", err)
	}
}

func TestNVMLFormatPCIBusID(t *testing.T) {
	// Freeze §0: V100 PCI 00000000:3B:00.0, T400 PCI 00000000:AF:00.0.
	got := nvml.FormatPCIBusID(nvml.PciInfo{Domain: 0, Bus: 0x3B, Device: 0})
	if got != "00000000:3B:00.0" {
		t.Errorf("FormatPCIBusID(V100) = %q, want 00000000:3B:00.0", got)
	}
	got = nvml.FormatPCIBusID(nvml.PciInfo{Domain: 0, Bus: 0xAF, Device: 0})
	if got != "00000000:AF:00.0" {
		t.Errorf("FormatPCIBusID(T400) = %q, want 00000000:AF:00.0", got)
	}
}

func TestNVMLProviderUninitialized(t *testing.T) {
	// No Init at all: every method must report ErrUninitialized, never panic.
	p := NewNVMLProvider()
	if _, err := p.DeviceCount(); !errors.Is(err, ErrUninitialized) {
		t.Errorf("DeviceCount err = %v, want ErrUninitialized", err)
	}
	if _, err := p.StaticInfo(0); !errors.Is(err, ErrUninitialized) {
		t.Errorf("StaticInfo err = %v, want ErrUninitialized", err)
	}
	if _, err := p.Sample(0); !errors.Is(err, ErrUninitialized) {
		t.Errorf("Sample err = %v, want ErrUninitialized", err)
	}
	// Shutdown without Init is a no-op success (idempotent).
	if err := p.Shutdown(); err != nil {
		t.Errorf("Shutdown without Init = %v, want nil", err)
	}
}

func TestNVMLFindDLL(t *testing.T) {
	if os.Getenv("TM_NO_GPU") == "1" {
		t.Skip("TM_NO_GPU=1: real-NVML test skipped by request (simulated GPU-less host)")
	}
	path, err := nvml.FindDLL()
	if err != nil {
		gpuGateSkip(t, "nvml.dll not found on this machine", err)
	}
	t.Logf("nvml.dll found at %s", path)
	if !strings.HasSuffix(strings.ToLower(path), "nvml.dll") {
		t.Errorf("FindDLL path %q does not end in nvml.dll", path)
	}
}

// ---------------------------------------------------------------------------
// Real-NVML smoke test (skips when no GPU/driver)
// ---------------------------------------------------------------------------

func TestNVMLRealSmoke(t *testing.T) {
	if os.Getenv("TM_NO_GPU") == "1" {
		t.Skip("TM_NO_GPU=1: real-NVML test skipped by request (simulated GPU-less host)")
	}
	p := NewNVMLProvider()
	if err := p.Init(); err != nil {
		gpuGateSkip(t, "NVML unavailable (no GPU/driver, or no permission)", err)
	}

	n, err := p.DeviceCount()
	if err != nil {
		t.Fatalf("DeviceCount: %v", err)
	}
	if n == 0 {
		t.Skip("NVML initialized but reports 0 devices")
	}
	t.Logf("DeviceCount = %d", n)

	for idx := 0; idx < n; idx++ {
		info, err := p.StaticInfo(idx)
		if err != nil {
			t.Errorf("StaticInfo(%d): %v", idx, err)
			continue
		}
		t.Logf("--- GPU %d static ---", idx)
		t.Logf("  Name=%s UUID=%s PCI=%s Driver=%s Mode=%s",
			derefStr(info.Name), derefStr(info.UUID), derefStr(info.PCIBusID),
			derefStr(info.DriverVersion), derefStr(info.DriverMode))

		// Universal invariants.
		if info.UUID == nil || !strings.HasPrefix(*info.UUID, "GPU-") {
			t.Errorf("GPU %d UUID = %v, want GPU-... prefix", idx, info.UUID)
		}
		if info.DriverMode != nil && *info.DriverMode != "TCC" && *info.DriverMode != "WDDM" && *info.DriverMode != "MCDM" {
			t.Errorf("GPU %d DriverMode = %q, want TCC|WDDM|MCDM", idx, *info.DriverMode)
		}

		s, err := p.Sample(idx)
		if err != nil {
			t.Errorf("Sample(%d): %v", idx, err)
			continue
		}
		t.Logf("--- GPU %d sample ---", idx)
		t.Logf("  util=%s memUtil=%s memTotalB=%s memUsedB=%s memFreeB=%s",
			derefF(s.UtilPct), derefF(s.MemUtilPct), derefI(s.MemTotalB), derefI(s.MemUsedB), derefI(s.MemFreeB))
		t.Logf("  tempC=%s coreMHZ=%s memMHZ=%s fan%%=%s powerW=%s pstate=%s",
			derefF(s.TempC), derefF(s.CoreClockMHZ), derefF(s.MemClockMHZ),
			derefF(s.FanPct), derefF(s.PowerW), derefStr(s.PerfState))

		// Range invariants (freeze §D5 units).
		checkRange(t, idx, "UtilPct", s.UtilPct, 0, 100)
		checkRange(t, idx, "MemUtilPct", s.MemUtilPct, 0, 100)
		checkRange(t, idx, "FanPct", s.FanPct, 0, 100)
		checkRange(t, idx, "TempC", s.TempC, -40, 120)
		checkPositive(t, idx, "MemTotalB", s.MemTotalB)
		checkNonNegative(t, idx, "PowerW", s.PowerW)
		if s.PerfState != nil {
			if !strings.HasPrefix(*s.PerfState, "P") || len(*s.PerfState) > 3 {
				t.Errorf("GPU %d PerfState = %q, want P0..P12", idx, *s.PerfState)
			}
		}

		// Freeze §0 hardware-specific expectations (no-op on other machines).
		name := ""
		if info.Name != nil {
			name = *info.Name
		}
		if strings.Contains(name, "V100") {
			if s.FanPct != nil {
				t.Errorf("V100 (TCC) FanPct = %v, want nil (freeze §0: fan N/A)", *s.FanPct)
			}
			if s.PowerW == nil {
				t.Errorf("V100 PowerW = nil, want a reading (freeze §0: power sensor present)")
			}
			if info.DriverMode == nil || *info.DriverMode != "TCC" {
				t.Errorf("V100 DriverMode = %v, want TCC", derefStr(info.DriverMode))
			}
		}
		if strings.Contains(name, "T400") {
			if s.PowerW != nil {
				t.Errorf("T400 PowerW = %v, want nil (freeze §0: power N/A)", *s.PowerW)
			}
			if s.FanPct == nil {
				t.Errorf("T400 FanPct = nil, want a reading (freeze §0: fan 38%%)")
			}
			if info.DriverMode == nil || *info.DriverMode != "WDDM" {
				t.Errorf("T400 DriverMode = %v, want WDDM", derefStr(info.DriverMode))
			}
		}
	}

	// Reinit cycle (freeze §D11): Shutdown + Init must re-enumerate cleanly.
	if err := p.Shutdown(); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if err := p.Init(); err != nil {
		t.Fatalf("re-Init: %v", err)
	}
	n2, err := p.DeviceCount()
	if err != nil || n2 != n {
		t.Errorf("DeviceCount after reinit = (%d, %v), want (%d, nil)", n2, err, n)
	}
	if err := p.Shutdown(); err != nil {
		t.Fatalf("final Shutdown: %v", err)
	}
}

func checkRange(t *testing.T, idx int, field string, v *float64, lo, hi float64) {
	t.Helper()
	if v == nil {
		return // nil = sensor absent (freeze §D6), not a failure
	}
	if *v < lo || *v > hi {
		t.Errorf("GPU %d %s = %v, want [%g, %g]", idx, field, *v, lo, hi)
	}
}

func checkPositive(t *testing.T, idx int, field string, v *int64) {
	t.Helper()
	if v == nil {
		return
	}
	if *v <= 0 {
		t.Errorf("GPU %d %s = %d, want > 0", idx, field, *v)
	}
}

func checkNonNegative(t *testing.T, idx int, field string, v *float64) {
	t.Helper()
	if v == nil {
		return
	}
	if *v < 0 {
		t.Errorf("GPU %d %s = %v, want >= 0", idx, field, *v)
	}
}

func derefF(v *float64) string {
	if v == nil {
		return "nil"
	}
	return fmt.Sprintf("%.2f", *v)
}

func derefI(v *int64) string {
	if v == nil {
		return "nil"
	}
	return fmt.Sprintf("%d", *v)
}

func derefStr(v *string) string {
	if v == nil {
		return "nil"
	}
	return *v
}
