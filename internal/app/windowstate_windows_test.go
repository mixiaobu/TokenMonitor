//go:build windows

package app

import (
	"testing"
	"unsafe"
)

// TestWin32ProcsResolve 是 Win32 声明的冒烟回归:LazyProc 声明错 DLL(例如把
// GetCurrentProcessId 挂到 user32.dll)时,go vet 和纯逻辑单测都发现不了——
// panic 发生在第一次 Call。本测试真实调用 windowstate_windows.go 的每个
// 过程入口,任何 DLL 归属错误都会在这里炸出来。
func TestWin32ProcsResolve(t *testing.T) {
	// findMainHwnd:GetCurrentProcessId + EnumWindows +
	// GetWindowThreadProcessId + GetClassNameW。测试进程没有 wailsWindow,
	// 预期返回 0,但所有 proc 必须能被解析。
	if got := findMainHwnd(); got != 0 {
		// 不算错误:极端情况下测试进程恰好有同 PID 可见 wailsWindow。
		t.Logf("findMainHwnd 返回非零 hwnd=%d(测试进程存在同名窗口)", got)
	}

	// windowDPI:GetDpiForWindow(hwnd=0) 应失败或返回 0 → 回退 96,不 panic。
	if dpi := windowDPI(0); dpi != 96 {
		t.Errorf("windowDPI(0) = %d,预期回退 96", dpi)
	}

	// sample(hwnd=0):GetWindowRect 对 NULL 失败 → ok=false,优雅降级。
	if st, ok := sample(0); ok {
		t.Errorf("sample(0) 应返回 ok=false,得到 %+v", st)
	}

	// monitorFromPoint + monitorInfo + monitorDeviceName:完整 MONITORINFOEXW
	// (cb=168,szDevice 必须被填充)——主屏一定找得到,设备名非空。
	hmon := monitorFromPoint(wsPoint{X: 10, Y: 10}, monDefaultToPrim)
	if hmon == 0 {
		t.Fatal("MonitorFromPoint(主屏内点) 返回 0")
	}
	mi := monitorInfo(hmon)
	// rcWork 是显示器修正的关键输入:必须拿到非零工作区(cb 尝试链的最终保障)。
	if mi.RcWork.Left == 0 && mi.RcWork.Top == 0 && mi.RcWork.Right == 0 && mi.RcWork.Bottom == 0 {
		t.Errorf("rcWork 全零:GetMonitorInfoW 未生效(cb=%d)", mi.Cb)
	}
	if name := monitorDeviceName(mi); name == "" {
		t.Error("szDevice 为空:GetMonitorInfoW 未填充设备名(检查 cb 尝试链)")
	}
	_ = unsafe.Sizeof(wsMonitorInfoW{}) // 结构体布局(168 字节)仅作诊断参考
}
