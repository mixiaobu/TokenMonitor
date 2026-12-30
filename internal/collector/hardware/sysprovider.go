// SysProvider implementation backed by gopsutil (freeze §3.2). The portable
// state lives here; the platform glue lives in cpu_windows.go / cpu_other.go
// (CPU identity + cumulative times) and memory_windows.go / memory_other.go
// (virtual memory + swap/pagefile).
//
// CPUPercent is STATEFUL per freeze §D6: it holds the previous cumulative
// (busy, total) sample inside the provider and computes the delta. The first
// call has no previous value and returns (nil, nil) — callers render null,
// never 0. The package-global cpu.Percent is deliberately NOT used.
package hardware

import (
	"fmt"
	"sync"
)

// cpuSample is one cumulative CPU-time snapshot in seconds. busy = user+system
// (system already excludes idle in gopsutil's Windows path); total = busy+idle
// aggregated across ALL processor groups (96 logical threads > 64 → two groups
// on the reference box; gopsutil cpu.Times(false) sums every group via
// NtQuerySystemInformationEx, so the counters stay monotonic).
type cpuSample struct {
	busy  float64
	total float64
}

// SysProviderImpl implements SysProvider (types.go). Construct with
// NewSysProvider. Safe for concurrent use (the HardwareCollector ticks it from
// its own goroutine; tests may call it concurrently).
type SysProviderImpl struct {
	mu      sync.Mutex
	prev    *cpuSample // previous cumulative sample; nil until the first CPUPercent call
	cpuErr  error
	cpuStat CPUStatic // cached static identity (Name/Sockets/Cores/Threads)
}

// NewSysProvider returns a ready-to-use SysProvider. On non-Windows platforms
// every method fails with ErrNotSupported (stubs in cpu_other.go /
// memory_other.go); on Windows it reads real hardware via gopsutil v4.
func NewSysProvider() *SysProviderImpl {
	return &SysProviderImpl{}
}

// Compile-time interface check.
var _ SysProvider = (*SysProviderImpl)(nil)

// CPUInfo returns the static CPU identity. Results are cached after the first
// successful call (gopsutil's Windows path opens a registry key per logical
// processor, which is far too heavy to repeat every tick). A failed call is
// NOT cached, so the next tick retries.
func (p *SysProviderImpl) CPUInfo() (CPUStatic, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cpuErr == nil && p.cpuStat.Name != nil {
		return p.cpuStat, nil
	}
	name, sockets, cores, threads, err := cpuStaticPlatform()
	if err != nil {
		p.cpuErr = err
		return CPUStatic{}, fmt.Errorf("hardware: cpu info: %w", err)
	}
	p.cpuErr = nil
	p.cpuStat = CPUStatic{Name: &name, Sockets: &sockets, Cores: &cores, Threads: &threads}
	return p.cpuStat, nil
}

// CPUPercent returns total CPU utilization in 0-100 computed from the delta of
// cumulative times since the previous call. First call (no previous sample) →
// (nil, nil) per freeze §D6. A non-advancing counter (totalDelta <= 0, e.g.
// two samples inside one clock tick) also yields nil rather than a bogus 0 or
// a division by zero.
func (p *SysProviderImpl) CPUPercent() (*float64, error) {
	busy, total, err := cpuTimesTotalPlatform()
	if err != nil {
		return nil, fmt.Errorf("hardware: cpu times: %w", err)
	}
	cur := cpuSample{busy: busy, total: total}

	p.mu.Lock()
	prev := p.prev
	p.prev = &cur
	p.mu.Unlock()

	if prev == nil {
		return nil, nil // first sample: nothing to diff against (freeze §D6)
	}
	dTotal := cur.total - prev.total
	dBusy := cur.busy - prev.busy
	if dTotal <= 0 {
		return nil, nil // counter did not advance; cannot compute a rate
	}
	if dBusy < 0 {
		dBusy = 0 // counter reset (rare); clamp rather than report negative
	}
	pct := dBusy / dTotal * 100
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return &pct, nil
}

// MemInfo returns total/used/available physical memory in bytes. Used = total −
// available (freeze §D5), computed here rather than trusting the library's own
// Used field. gopsutil memory.VirtualMemory() reads GlobalMemoryStatusEx, which
// is 64-bit clean (correct on the 255.66 GiB reference box; the 32-bit
// GetGuiResources path would wrap).
func (p *SysProviderImpl) MemInfo() (totalB, usedB, availB *int64, err error) {
	total, avail, err := memInfoPlatform()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("hardware: memory: %w", err)
	}
	used := total - avail
	if used < 0 {
		used = 0 // never observed, but keep the invariant used ≤ total
	}
	return &total, &used, &avail, nil
}

// SwapInfo returns pagefile/swap total and used bytes (freeze §3.2). On
// Windows gopsutil derives total = commitLimit − physicalTotal, i.e. the pagefile
// alone (262144 MB on the reference box); used comes from the
// \Paging File(_Total)\% Usage counter scaled by that total.
func (p *SysProviderImpl) SwapInfo() (totalB, usedB *int64, err error) {
	total, used, err := swapInfoPlatform()
	if err != nil {
		return nil, nil, fmt.Errorf("hardware: swap: %w", err)
	}
	return &total, &used, nil
}
