//go:build windows

// cpu_windows.go — 进程级 CPU 时间采样（GetProcessTimes，100ns 单位 → ms）。
// 口径：本进程全部 goroutine 的 user+kernel CPU；带载下包含背景负载发生器的
// 贡献（quiet 轮精确到单请求）。
package main

import (
	"syscall"
	"unsafe"
)

var (
	modKernel32           = syscall.NewLazyDLL("kernel32.dll")
	procGetProcessTimes   = modKernel32.NewProc("GetProcessTimes")
	procGetCurrentProcess = modKernel32.NewProc("GetCurrentProcess")
)

// processCPUMs 返回当前进程累计 CPU 时间（毫秒，user+kernel）。
func processCPUMs() int64 {
	h, _, _ := procGetCurrentProcess.Call()
	var creation, exit, kernel, user syscall.Filetime
	r, _, err := procGetProcessTimes.Call(
		h,
		uintptr(unsafe.Pointer(&creation)),
		uintptr(unsafe.Pointer(&exit)),
		uintptr(unsafe.Pointer(&kernel)),
		uintptr(unsafe.Pointer(&user)),
	)
	if r == 0 {
		_ = err
		return 0
	}
	total := int64(kernel.HighDateTime)<<32 | int64(kernel.LowDateTime)
	total += int64(user.HighDateTime)<<32 | int64(user.LowDateTime)
	return total / 10000 // 100ns → ms
}
