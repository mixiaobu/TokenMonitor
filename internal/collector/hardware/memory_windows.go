//go:build windows

// Windows memory glue for SysProviderImpl (freeze §3.2). gopsutil
// memory.VirtualMemory() reads GlobalMemoryStatusEx (64-bit clean — required
// for the 255.66 GiB reference box: TotalPhysicalMemory=274,518,802,432 B),
// and memory.SwapMemory() derives the pagefile size from GetPerformanceInfo
// (total = commitLimit − physicalTotal; on the reference box that is exactly
// 262,144 MB = 274,877,906,944 B) with used scaled from the
// \Paging File(_Total)\% Usage counter.
package hardware

import (
	"fmt"

	"github.com/shirou/gopsutil/v4/mem"
)

// memInfoPlatform returns total and available physical memory in bytes.
// used = total − available is computed by the caller (freeze §D5).
func memInfoPlatform() (total, available int64, err error) {
	vm, err := mem.VirtualMemory()
	if err != nil {
		return 0, 0, err
	}
	if vm.Total == 0 {
		return 0, 0, fmt.Errorf("memory: VirtualMemory reported Total=%d", vm.Total)
	}
	// gopsutil v4 reports uint64; values here are far below int64 max.
	total = int64(vm.Total)
	available = int64(vm.Available)
	if available < 0 {
		available = 0
	}
	if available > total {
		available = total
	}
	return total, available, nil
}

// swapInfoPlatform returns pagefile/swap total and used bytes.
func swapInfoPlatform() (total, used int64, err error) {
	sm, err := mem.SwapMemory()
	if err != nil {
		return 0, 0, err
	}
	if sm.Total == 0 {
		return 0, 0, fmt.Errorf("swap: SwapMemory reported Total=%d", sm.Total)
	}
	// gopsutil v4 reports uint64; values here are far below int64 max.
	total = int64(sm.Total)
	used = int64(sm.Used)
	if used < 0 {
		used = 0
	}
	if used > total {
		used = total
	}
	return total, used, nil
}
