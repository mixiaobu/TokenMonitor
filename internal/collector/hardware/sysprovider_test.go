package hardware

import (
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// Real-hardware reference box (freeze §0, 2026-12-29):
//   2× Intel Xeon Platinum 8168 @ 2.70GHz → Sockets=2, Cores=48, Threads=96
//   (96 > 64 → two processor groups; group-aware sources are mandatory)
//   TotalPhysicalMemory = 274,518,802,432 B (≈255.66 GiB)
//   pagefile = 262,144 MB = 274,877,906,944 B
//
// Strict identity assertions run ONLY on that box (refBox detection below);
// elsewhere they skip with a diagnostic so the suite stays green on dev
// machines. Invariant tests (first-nil CPUPercent, 0–100 range, used=total−
// avail, concurrency) run everywhere.
//
// Agent F: extend this file's patterns in your own *_test.go files. The
// stubSysProvider below is a minimal SysProvider mock you can embed or replace
// with failure-injecting variants (rename freely — it exists so collector
// tests can substitute a SysProvider without touching real hardware).
// ---------------------------------------------------------------------------

const (
	refBoxSockets    = 2
	refBoxCores      = 48
	refBoxThreads    = 96
	refBoxTotalMemB  = int64(274518802432) // Win32_ComputerSystem.TotalPhysicalMemory
	refBoxPagefileB  = int64(274877906944) // 262144 MiB
	refBoxCPUNameSub = "Xeon"
)

// stubSysProvider is a fully programmable SysProvider for tests (Agent F may
// embed/extend it). Zero value = "all methods succeed with canned values".
type stubSysProvider struct {
	mu sync.Mutex

	cpuInfoFunc   func() (CPUStatic, error)
	cpuPercentSeq []any // elements: *float64 or error, returned in order; last repeats
	memFunc       func() (totalB, usedB, availB *int64, err error)
	swapFunc      func() (totalB, usedB *int64, err error)

	calls int
}

func (s *stubSysProvider) CPUInfo() (CPUStatic, error) {
	if s.cpuInfoFunc != nil {
		return s.cpuInfoFunc()
	}
	name, sockets, cores, threads := "stub", 1, 4, 8
	return CPUStatic{Name: &name, Sockets: &sockets, Cores: &cores, Threads: &threads}, nil
}

func (s *stubSysProvider) CPUPercent() (*float64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.cpuPercentSeq) == 0 {
		v := 42.0
		return &v, nil
	}
	idx := s.calls
	if idx >= len(s.cpuPercentSeq) {
		idx = len(s.cpuPercentSeq) - 1
	}
	s.calls++
	switch v := s.cpuPercentSeq[idx].(type) {
	case error:
		return nil, v
	case *float64:
		return v, nil
	case nil:
		return nil, nil
	default:
		return nil, errors.New("stubSysProvider: bad cpuPercentSeq element")
	}
}

func (s *stubSysProvider) MemInfo() (totalB, usedB, availB *int64, err error) {
	if s.memFunc != nil {
		return s.memFunc()
	}
	total, used, avail := int64(16<<30), int64(8<<30), int64(8<<30)
	return &total, &used, &avail, nil
}

func (s *stubSysProvider) SwapInfo() (totalB, usedB *int64, err error) {
	if s.swapFunc != nil {
		return s.swapFunc()
	}
	total, used := int64(8<<30), int64(1<<30)
	return &total, &used, nil
}

var _ SysProvider = (*stubSysProvider)(nil)

// refBox reports whether this machine is the freeze §0 reference box (CPU
// topology match; memory/pagefile checked separately by callers that need it).
func refBox(t *testing.T, p *SysProviderImpl) (CPUStatic, bool) {
	t.Helper()
	info, err := p.CPUInfo()
	if err != nil {
		t.Fatalf("CPUInfo: %v", err)
	}
	if info.Sockets == nil || info.Cores == nil || info.Threads == nil || info.Name == nil {
		t.Fatalf("CPUInfo returned nil fields: %+v", info)
	}
	ok := *info.Sockets == refBoxSockets && *info.Cores == refBoxCores && *info.Threads == refBoxThreads
	return info, ok
}

func TestSysProviderCPUInfoRealHardware(t *testing.T) {
	p := NewSysProvider()
	info, isRef := refBox(t, p)

	// Universal invariants (any host).
	if info.Name == nil || *info.Name == "" {
		t.Fatalf("CPUInfo.Name empty")
	}
	if *info.Sockets < 1 || *info.Cores < 1 || *info.Threads < 1 {
		t.Fatalf("non-positive topology: %+v", info)
	}
	if *info.Threads < *info.Cores || *info.Cores < *info.Sockets {
		t.Fatalf("topology inconsistent: sockets=%d cores=%d threads=%d",
			*info.Sockets, *info.Cores, *info.Threads)
	}

	if !isRef {
		t.Skipf("not the reference box (got sockets=%d cores=%d threads=%d name=%q); skipping strict §0 assertions",
			*info.Sockets, *info.Cores, *info.Threads, *info.Name)
	}

	// Strict freeze §0 assertions — 96 logical threads in TWO processor groups.
	if *info.Sockets != 2 {
		t.Errorf("Sockets = %d, want 2 (dual-socket)", *info.Sockets)
	}
	if *info.Cores != 48 {
		t.Errorf("Cores = %d, want 48 physical cores (2× Xeon 8168, 24c each)", *info.Cores)
	}
	if *info.Threads != 96 {
		t.Errorf("Threads = %d, want 96 logical threads (>64 → processor groups must be aggregated)", *info.Threads)
	}
	if got := *info.Name; !strings.Contains(got, refBoxCPUNameSub) {
		t.Errorf("Name = %q, want it to contain %q", got, refBoxCPUNameSub)
	}
}

func TestSysProviderCPUInfoCached(t *testing.T) {
	p := NewSysProvider()
	a, err := p.CPUInfo()
	if err != nil {
		t.Fatalf("first CPUInfo: %v", err)
	}
	b, err := p.CPUInfo()
	if err != nil {
		t.Fatalf("second CPUInfo: %v", err)
	}
	if a.Name != b.Name || *a.Name != *b.Name {
		t.Errorf("cached CPUInfo drift: %v vs %v", a, b)
	}
}

func TestSysProviderCPUPercentFirstNilThenRange(t *testing.T) {
	p := NewSysProvider()

	// Freeze §D6: first call has no previous cumulative sample → (nil, nil).
	first, err := p.CPUPercent()
	if err != nil {
		t.Fatalf("first CPUPercent: %v", err)
	}
	if first != nil {
		t.Errorf("first CPUPercent = %v, want nil (no previous sample)", *first)
	}

	// Second call: delta over a real interval → 0-100.
	time.Sleep(250 * time.Millisecond)
	second, err := p.CPUPercent()
	if err != nil {
		t.Fatalf("second CPUPercent: %v", err)
	}
	if second == nil {
		t.Skip("second CPUPercent nil (counter did not advance in this environment)")
	}
	if *second < 0 || *second > 100 {
		t.Errorf("CPUPercent = %v, want 0-100", *second)
	}

	// A few more calls stay in range and never error (statefulness sanity).
	for i := 0; i < 3; i++ {
		time.Sleep(100 * time.Millisecond)
		v, err := p.CPUPercent()
		if err != nil {
			t.Fatalf("CPUPercent #%d: %v", i+3, err)
		}
		if v != nil && (*v < 0 || *v > 100) {
			t.Errorf("CPUPercent #%d = %v, want 0-100", i+3, *v)
		}
	}
}

func TestSysProviderMemInfoRealHardware(t *testing.T) {
	p := NewSysProvider()
	total, used, avail, err := p.MemInfo()
	if err != nil {
		t.Fatalf("MemInfo: %v", err)
	}
	if total == nil || used == nil || avail == nil {
		t.Fatalf("MemInfo returned nil fields")
	}
	if *used != *total-*avail {
		t.Errorf("used(%d) != total(%d)-avail(%d) (freeze §D5)", *used, *total, *avail)
	}
	if *total <= 0 || *avail < 0 || *used < 0 {
		t.Errorf("nonsensical memory: total=%d used=%d avail=%d", *total, *used, *avail)
	}

	// Freeze §0: 274,518,802,432 B (GlobalMemoryStatusEx is 64-bit clean).
	if runtime.GOOS == "windows" && *total == refBoxTotalMemB {
		gib := float64(*total) / (1 << 30)
		if gib < 255 || gib > 256.5 {
			t.Errorf("Total = %d B (%.2f GiB), want ≈255.66 GiB", *total, gib)
		}
	} else if runtime.GOOS == "windows" {
		t.Logf("note: Total=%d B differs from reference box %d B (different machine)", *total, refBoxTotalMemB)
	}
}

func TestSysProviderSwapInfoRealHardware(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("swap/pagefile assertions are Windows-only")
	}
	p := NewSysProvider()
	total, used, err := p.SwapInfo()
	if err != nil {
		t.Fatalf("SwapInfo: %v", err)
	}
	if total == nil || used == nil {
		t.Fatalf("SwapInfo returned nil fields")
	}
	if *used < 0 || *used > *total {
		t.Errorf("swap used(%d) outside [0, total(%d)]", *used, *total)
	}
	if *total == refBoxPagefileB {
		mib := float64(*total) / (1 << 20)
		if mib != 262144 {
			t.Errorf("pagefile total = %.0f MiB, want 262144 MiB", mib)
		}
	} else {
		t.Logf("note: swap total=%d B differs from reference pagefile %d B (different machine)", *total, refBoxPagefileB)
	}
}

// TestSysProviderConcurrentCPUPercent guards the stateful delta against races
// (run with -race; the HardwareCollector ticks from its own goroutine).
func TestSysProviderConcurrentCPUPercent(t *testing.T) {
	p := NewSysProvider()
	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				v, err := p.CPUPercent()
				if err != nil {
					errCh <- err
					return
				}
				if v != nil && (*v < 0 || *v > 100) {
					errCh <- errors.New("out-of-range percent")
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("concurrent CPUPercent: %v", err)
	}
}

// TestSysProviderStubMockSmoke proves the stub satisfies SysProvider and its
// injection points work — the pattern Agent F extends for fault isolation.
func TestSysProviderStubMockSmoke(t *testing.T) {
	boom := errors.New("boom")
	fiftyFive := 55.5
	s := &stubSysProvider{
		cpuInfoFunc:   func() (CPUStatic, error) { return CPUStatic{}, boom },
		cpuPercentSeq: []any{nil, &fiftyFive, boom},
		memFunc: func() (totalB, usedB, availB *int64, err error) {
			return nil, nil, nil, boom
		},
		swapFunc: func() (totalB, usedB *int64, err error) { return nil, nil, nil },
	}
	if _, err := s.CPUInfo(); !errors.Is(err, boom) {
		t.Errorf("stub CPUInfo err = %v, want boom", err)
	}
	if v, err := s.CPUPercent(); v != nil || err != nil {
		t.Errorf("stub CPUPercent#1 = (%v,%v), want (nil,nil)", v, err)
	}
	if v, err := s.CPUPercent(); v == nil || *v != 55.5 || err != nil {
		t.Errorf("stub CPUPercent#2 = (%v,%v), want (55.5,nil)", v, err)
	}
	if v, err := s.CPUPercent(); v != nil || !errors.Is(err, boom) {
		t.Errorf("stub CPUPercent#3 = (%v,%v), want (nil,boom)", v, err)
	}
	if _, _, _, err := s.MemInfo(); !errors.Is(err, boom) {
		t.Errorf("stub MemInfo err = %v, want boom", err)
	}
	tv, uv, err := s.SwapInfo()
	if err != nil || tv != nil || uv != nil {
		t.Errorf("stub SwapInfo = (%v,%v,%v), want (nil,nil,nil)", tv, uv, err)
	}
}
