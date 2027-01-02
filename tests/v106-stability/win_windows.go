//go:build windows

// win_windows.go — 进程级指标采样（Win32：CPU/内存/句柄/线程/子进程）。
package main

import (
	"strings"
	"syscall"
	"unsafe"
)

// webview2NamePrefix 是 msedgewebview2.exe 的名称前缀（14 字符；注意不是 15——
// 历史 bug：name[:15] 与 14 字符常量比较恒假，全机/子进程计数恒 0）。
const webview2NamePrefix = "msedgewebview2"

var (
	modKernel32               = syscall.NewLazyDLL("kernel32.dll")
	modPsapi                  = syscall.NewLazyDLL("psapi.dll")
	procGetProcessTimes       = modKernel32.NewProc("GetProcessTimes")
	procGetProcessHandleCount = modKernel32.NewProc("GetProcessHandleCount")
	procOpenProcess           = modKernel32.NewProc("OpenProcess")
	procCloseHandle           = modKernel32.NewProc("CloseHandle")
	procGetProcessMemoryInfo  = modPsapi.NewProc("GetProcessMemoryInfo")

	procCreateToolhelp32Snapshot = modKernel32.NewProc("CreateToolhelp32Snapshot")
	procThread32First            = modKernel32.NewProc("Thread32First")
	procThread32Next             = modKernel32.NewProc("Thread32Next")
	// 显式 W 版本：裸名 Process32First 在此环境解析到 A 版本（szExeFile 为
	// CHAR[260]），写入的 ANSI 字节被按 uint16 读取会产生乱码名称。
	procProcess32First = modKernel32.NewProc("Process32FirstW")
	procProcess32Next  = modKernel32.NewProc("Process32NextW")
)

const (
	processQueryLimitedInformation = 0x1000
	TH32CS_SNAPPROCESS             = 0x00000002
	TH32CS_SNAPTHREAD              = 0x00000004
	invalidHandle                  = ^uintptr(0)
)

// pmc 对应 PROCESS_MEMORY_COUNTERS_EX 前缀 + PrivateUsage（Win8+）。
type pmc struct {
	CB                      uint32
	PageFaultCount          uint32
	PeakWorkingSetSize      uintptr
	WorkingSetSize          uintptr
	QuotaPeakPagedPoolUsage uintptr
	QuotaPagedPoolUsage     uintptr
	QuotaPeakNonPagedPool   uintptr
	QuotaNonPagedPool       uintptr
	PagefileUsage           uintptr
	PeakPagefileUsage       uintptr
	PrivateUsage            uintptr
}

func openProcess(pid int) syscall.Handle {
	h, _, _ := procOpenProcess.Call(processQueryLimitedInformation, 0, uintptr(pid))
	if h == 0 || h == invalidHandle {
		return 0
	}
	return syscall.Handle(h)
}

func processAlive(pid int) bool {
	h := openProcess(pid)
	if h == 0 {
		return false
	}
	defer procCloseHandle.Call(uintptr(h))
	// GetProcessTimes 成功 = 进程句柄有效。
	var c, e, k, u syscall.Filetime
	r, _, _ := procGetProcessTimes.Call(uintptr(h),
		uintptr(unsafe.Pointer(&c)), uintptr(unsafe.Pointer(&e)),
		uintptr(unsafe.Pointer(&k)), uintptr(unsafe.Pointer(&u)))
	return r != 0
}

func processCPUMs(pid int) float64 {
	h := openProcess(pid)
	if h == 0 {
		return 0
	}
	defer procCloseHandle.Call(uintptr(h))
	var c, e, k, u syscall.Filetime
	r, _, _ := procGetProcessTimes.Call(uintptr(h),
		uintptr(unsafe.Pointer(&c)), uintptr(unsafe.Pointer(&e)),
		uintptr(unsafe.Pointer(&k)), uintptr(unsafe.Pointer(&u)))
	if r == 0 {
		return 0
	}
	total := int64(k.HighDateTime)<<32 | int64(k.LowDateTime)
	total += int64(u.HighDateTime)<<32 | int64(u.LowDateTime)
	return float64(total) / 10000.0 // 100ns → ms
}

func memoryCounters(pid int) (privateMB, wsMB float64) {
	h := openProcess(pid)
	if h == 0 {
		return -1, -1
	}
	defer procCloseHandle.Call(uintptr(h))
	var m pmc
	m.CB = uint32(unsafe.Sizeof(m))
	r, _, _ := procGetProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&m)), uintptr(m.CB))
	if r == 0 {
		return -1, -1
	}
	return float64(m.PrivateUsage) / (1024 * 1024), float64(m.WorkingSetSize) / (1024 * 1024)
}

func processPrivateMB(pid int) float64 {
	p, _ := memoryCounters(pid)
	return p
}

func processWorkingSetMB(pid int) float64 {
	_, w := memoryCounters(pid)
	return w
}

func processHandleCount(pid int) int {
	h := openProcess(pid)
	if h == 0 {
		return -1
	}
	defer procCloseHandle.Call(uintptr(h))
	var n uint32
	r, _, _ := procGetProcessHandleCount.Call(uintptr(h), uintptr(unsafe.Pointer(&n)))
	if r == 0 {
		return -1
	}
	return int(n)
}

// threadEntry32 对应 THREADENTRY32。
type threadEntry32 struct {
	Size           uint32
	Usage          uint32
	ThreadID       uint32
	OwnerProcessID uint32
	BasePri        int32
	DeltaPri       int32
	Flags          uint32
}

// processThreadCount 通过线程快照统计属主线程数。
func processThreadCount(pid int) int {
	snap, _, _ := procCreateToolhelp32Snapshot.Call(TH32CS_SNAPTHREAD, 0)
	if snap == invalidHandle || snap == 0 {
		return -1
	}
	defer procCloseHandle.Call(snap)
	var te threadEntry32
	te.Size = uint32(unsafe.Sizeof(te))
	r1, _, _ := procThread32First.Call(snap, uintptr(unsafe.Pointer(&te)))
	if r1 == 0 {
		return 0
	}
	count := 0
	target := uint32(pid)
	for {
		if te.OwnerProcessID == target {
			count++
		}
		r2, _, _ := procThread32Next.Call(snap, uintptr(unsafe.Pointer(&te)))
		if r2 == 0 {
			break
		}
	}
	return count
}

type processEntry32 struct {
	Size            uint32
	Usage           uint32
	ProcessID       uint32
	DefaultHeapID   uintptr
	ModuleID        uint32
	Threads         uint32
	ParentProcessID uint32
	PriClassBase    int32
	Flags           uint32
	ExeFile         [260]uint16
}

// childProcessCounts 统计直接子进程：WebView2 名称数与总数。
func childProcessCounts(pid int) (webview2, total int) {
	names := childProcessNames(pid)
	for _, n := range names {
		total++
		if strings.HasPrefix(n.Name, webview2NamePrefix) {
			webview2++
		}
	}
	return webview2, total
}

// countWebview2All 统计全机 msedgewebview2 进程总数（参考指标：归属不明，
// 与子进程计数对照使用）。
func countWebview2All() int {
	snap, _, _ := procCreateToolhelp32Snapshot.Call(TH32CS_SNAPPROCESS, 0)
	if snap == invalidHandle || snap == 0 {
		return -1
	}
	defer procCloseHandle.Call(snap)
	var pe processEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	r1, _, _ := procProcess32First.Call(snap, uintptr(unsafe.Pointer(&pe)))
	if r1 == 0 {
		return 0
	}
	count := 0
	for {
		name := syscall.UTF16ToString(pe.ExeFile[:])
		if strings.HasPrefix(name, webview2NamePrefix) {
			count++
		}
		r2, _, _ := procProcess32Next.Call(snap, uintptr(unsafe.Pointer(&pe)))
		if r2 == 0 {
			break
		}
	}
	return count
}

type childProcInfo struct {
	Name string
	PID  uint32
	Raw  []uint16 // 诊断：ExeFile 前 24 个原始 uint16
}

// childProcessNames 枚举目标进程的全部直接子进程（诊断与计数共用）。
func childProcessNames(pid int) []childProcInfo {
	snap, _, _ := procCreateToolhelp32Snapshot.Call(TH32CS_SNAPPROCESS, 0)
	if snap == invalidHandle || snap == 0 {
		return nil
	}
	defer procCloseHandle.Call(snap)
	var pe processEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	r1, _, _ := procProcess32First.Call(snap, uintptr(unsafe.Pointer(&pe)))
	if r1 == 0 {
		return nil
	}
	target := uint32(pid)
	var out []childProcInfo
	for {
		if pe.ParentProcessID == target && pe.ProcessID != target {
			raw := make([]uint16, 24)
			copy(raw, pe.ExeFile[:24])
			out = append(out, childProcInfo{Name: syscall.UTF16ToString(pe.ExeFile[:]), PID: pe.ProcessID, Raw: raw})
		}
		r2, _, _ := procProcess32Next.Call(snap, uintptr(unsafe.Pointer(&pe)))
		if r2 == 0 {
			break
		}
	}
	return out
}
