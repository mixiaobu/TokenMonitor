//go:build windows

package app

// 窗口状态的 Win32 采样/恢复(任务书 §11)。
//
// 为什么绕开 runtime.WindowGetSize/Position 而自己调 Win32:
//   - wails v2.17.4 的 WindowGetPosition 返回物理像素,WindowSetPosition 却会
//     额外加上当前显示器工作区的 Left/Top(controlbase.go SetPos),副屏/负坐标
//     下存取不对称;
//   - 任务书要求显示器断开/分辨率变化时把窗口收敛回可见范围,需要自己取
//     MONITORINFO 工作区;
//   - 物理像素 + GetDpiForWindow 可以精确控制「逻辑尺寸跨显示器一致」。
// 进程已声明 PerMonitorV2 DPI 感知(build/windows/wails.exe.manifest),
// GetWindowRect/SetWindowPos 均为物理像素,语义直接。
//
// HWND 获取:wails v2.17.4 没有 runtime.WindowGetHandle;单实例保证本进程
// 只有一个 "wailsWindow" 类窗口,用 EnumWindows+PID+类名定位,找不到时全部
// 操作优雅降级为 no-op。
// 注意:不能过滤 IsWindowVisible——OnStartup 与窗口创建并发(wails
// frontend.go:228 的 goroutine 在窗口创建后、显示前生成),实测窗口在
// OnStartup 时刻已存在但仍隐藏(约 800ms 后才显示)。按类名+PID 匹配即可;
// 本进程的 WebView2 子窗口类名是 Chrome_WidgetWin_*,不会误匹配。

import (
	"path/filepath"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	wsSampleInterval = 400 * time.Millisecond // 轮询采样间隔(非每帧)
	wsSettleDelay    = 700 * time.Millisecond // 几何变化稳定多久才落盘(防抖)
	// SWP_NOZORDER=0x0004(0x0001 是 SWP_NOSIZE——曾误用导致只恢复位置不恢复尺寸)。
	swpNoZorder      = 0x0004
	swpNoActivate    = 0x0010
	swShowMaximized  = 3
	monDefaultToNull = 0x00
	monDefaultToPrim = 0x02
	wsClassBufSize   = 256
	wsDeviceMaxChars = 64
)

var (
	modUser32Ws = syscall.NewLazyDLL("user32.dll")
	// GetCurrentProcessId 在 kernel32.dll(不在 user32.dll)——声明错 DLL 时
	// LazyProc 只在第一次 Call 才 panic,由 TestWin32ProcsResolve 兜底。
	modKernel32Ws = syscall.NewLazyDLL("kernel32.dll")

	procGetWindowRect            = modUser32Ws.NewProc("GetWindowRect")
	procSetWindowPos             = modUser32Ws.NewProc("SetWindowPos")
	procIsZoomed                 = modUser32Ws.NewProc("IsZoomed")
	procIsIconic                 = modUser32Ws.NewProc("IsIconic")
	procShowWindow               = modUser32Ws.NewProc("ShowWindow")
	procEnumWindows              = modUser32Ws.NewProc("EnumWindows")
	procGetClassNameW            = modUser32Ws.NewProc("GetClassNameW")
	procGetWindowThreadProcessID = modUser32Ws.NewProc("GetWindowThreadProcessId")
	procGetDpiForWindow          = modUser32Ws.NewProc("GetDpiForWindow")
	procMonitorFromPoint         = modUser32Ws.NewProc("MonitorFromPoint")
	procGetMonitorInfoW          = modUser32Ws.NewProc("GetMonitorInfoW")
	procGetCurrentProcessID      = modKernel32Ws.NewProc("GetCurrentProcessId")
)

// wsRect 对应 Win32 RECT(物理像素)。
type wsRect struct {
	Left, Top, Right, Bottom int32
}

// wsPoint 对应 Win32 POINT(x64 ABI 下 8 字节结构体按值传递 = 打包进一个 64 位字)。
type wsPoint struct {
	X, Y int32
}

// wsMonitorInfoW 对应完整的 MONITORINFOEXW(cb 必须报满 168,否则
// GetMonitorInfoW 不会填充 szDevice)。
type wsMonitorInfoW struct {
	Cb        uint32
	RcMonitor wsRect
	RcWork    wsRect
	DwFlags   uint32
	SzDevice  [wsDeviceMaxChars]uint16
}

// windowSession 持有一扇窗口的状态记忆会话。newWindowSession 创建;
// Restore/Start 在 OnStartup(窗口已创建)里调用;Shutdown 在 OnBeforeClose
// 里同步落盘并停轮询;隐藏收托再恢复显示时 Resume 重启轮询(v1.0.4 窗口
// 状态机:隐藏只落盘不停记忆)。全部方法线程安全、可重复调用、失败静默降级。
type windowSession struct {
	path string // window-state.json 绝对路径

	mu       sync.Mutex
	hwnd     uintptr // 0 = 未定位/定位失败
	last     WindowState
	haveLast bool
	pending  bool // 有未落盘的几何变化
	stopped  bool
	stopCh   chan struct{}
}

// newWindowSession 只记录路径,不触碰 Win32(窗口尚未存在)。
func newWindowSession(dataDir string) *windowSession {
	return &windowSession{
		path:   filepath.Join(dataDir, windowStateFile),
		stopCh: make(chan struct{}),
	}
}

// pointPacked 把 POINT 打包成 x64 按值传递需要的单个 64 位字
// (小端:低 32 位 = X,高 32 位 = Y)。
func pointPacked(p wsPoint) uintptr {
	return uintptr(uint64(uint32(p.Y))<<32 | uint64(uint32(p.X)))
}

// findMainHwnd 定位本进程的主窗口(单实例 → 唯一 wailsWindow;不过滤
// 可见性,OnStartup 时窗口可能尚未显示,见文件头注释)。
func findMainHwnd() uintptr {
	pid, _, _ := procGetCurrentProcessID.Call()
	var found uintptr
	cb := syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		var wpid uint32
		_, _, _ = procGetWindowThreadProcessID.Call(hwnd, uintptr(unsafe.Pointer(&wpid)))
		if wpid == uint32(pid) {
			buf := make([]uint16, wsClassBufSize)
			n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), wsClassBufSize)
			if n > 0 && syscall.UTF16ToString(buf[:n]) == "wailsWindow" {
				found = hwnd
				return 0 // 停止枚举
			}
		}
		return 1 // 继续枚举
	})
	procEnumWindows.Call(cb, 0)
	return found
}

// windowDPI 返回窗口当前 DPI;GetDpiForWindow 不可用(Win10 1607 前)时回退 96。
func windowDPI(hwnd uintptr) int {
	dpi, _, lastErr := procGetDpiForWindow.Call(hwnd)
	if lastErr != nil || dpi == 0 {
		return 96
	}
	return int(dpi)
}

// monitorInfo 填充 MONITORINFOEXW(rcWork/dwFlags/szDevice)。
//
// cb 必须按 user32 实际接受的尺寸上报:本机(Win11 25H2)实测只接受
// cb=40(MONITORINFO,不填 szDevice)或 cb=104(MONITORINFOEXW,szDevice 按
// 32 个 WCHAR=64 字节计);cb=108/168 等一律 error 87(ERROR_INVALID_PARAMETER)。
// 旧版 Windows 的 MONITORINFOEXW 尺寸可能不同,故按 104→108→40 依次尝试,
// 保证 rcWork(显示器修正的关键输入)总能拿到;全部失败时返回 cb=40 的空结构
// (rcWork 全零,Restore 侧按「工作区未知」降级)。
func monitorInfo(hmon uintptr) *wsMonitorInfoW {
	for _, cb := range [...]uint32{104, 108, 40} {
		mi := &wsMonitorInfoW{Cb: cb}
		ok, _, _ := procGetMonitorInfoW.Call(hmon, uintptr(unsafe.Pointer(mi)))
		if ok != 0 {
			return mi
		}
	}
	return &wsMonitorInfoW{Cb: 40}
}

// monitorDeviceName 取 szDevice(\\.\DISPLAY1 等,诊断用)。
func monitorDeviceName(mi *wsMonitorInfoW) string {
	n := 0
	for n < len(mi.SzDevice) && mi.SzDevice[n] != 0 {
		n++
	}
	return syscall.UTF16ToString(mi.SzDevice[:n])
}

// sample 读取当前窗口几何 → WindowState(逻辑尺寸 = 物理 × 96/DPI)。
// 最小化时返回 ok=false(GetWindowRect 是 -32000 离屏矩形,不能当几何保存)。
func sample(hwnd uintptr) (WindowState, bool) {
	var r wsRect
	okRect, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	if okRect == 0 {
		return WindowState{}, false
	}
	iconic, _, _ := procIsIconic.Call(hwnd)
	if iconic != 0 {
		return WindowState{}, false
	}
	dpi := windowDPI(hwnd)
	zoomed, _, _ := procIsZoomed.Call(hwnd)
	s := WindowState{
		X:         int(r.Left),
		Y:         int(r.Top),
		Width:     int(r.Right-r.Left) * 96 / dpi,
		Height:    int(r.Bottom-r.Top) * 96 / dpi,
		Maximized: zoomed != 0,
		DPI:       dpi,
	}
	if hmon := monitorFromPoint(wsPoint{X: (r.Left + r.Right) / 2, Y: (r.Top + r.Bottom) / 2}, monDefaultToPrim); hmon != 0 {
		s.Monitor = monitorDeviceName(monitorInfo(hmon))
	}
	return s, true
}

// monitorFromPoint 按点找显示器;flags=0(DEFAULTTONULL)找不到返回 0。
func monitorFromPoint(p wsPoint, flags uint32) uintptr {
	hmon, _, _ := procMonitorFromPoint.Call(pointPacked(p), uintptr(flags))
	return hmon
}

// Restore 把上次保存的几何应用到窗口(OnStartup 里同步调用)。
// 不恢复最小化状态:上次最小化的窗口这里以正常状态显示。
func (ws *windowSession) Restore() {
	ws.mu.Lock()
	if ws.stopped {
		ws.mu.Unlock()
		return
	}
	ws.mu.Unlock()

	hwnd := findMainHwnd()
	if hwnd == 0 {
		return
	}
	ws.mu.Lock()
	ws.hwnd = hwnd
	ws.mu.Unlock()

	st, ok := loadWindowState(ws.path)
	if !ok {
		return // 无历史状态:保持 wails options 的默认几何
	}

	dpi := windowDPI(hwnd)
	// 逻辑尺寸 → 当前 DPI 下的物理尺寸(跨显示器视觉尺寸一致)。
	physW := st.Width * dpi / 96
	physH := st.Height * dpi / 96

	if st.Maximized {
		procShowWindow.Call(hwnd, uintptr(swShowMaximized))
		return
	}

	// 显示器修正:按保存的中心点找显示器;找不到(断开/分辨率变化)→ 主屏,
	// 并把位置收敛到目标工作区,窗口不会跑到屏幕外。
	center := wsPoint{X: int32(st.X + physW/2), Y: int32(st.Y + physH/2)}
	precise := monitorFromPoint(center, monDefaultToNull) != 0
	hmon := monitorFromPoint(center, monDefaultToPrim)
	if hmon == 0 {
		return
	}
	mi := monitorInfo(hmon)
	wa := WorkArea{
		Left:   int(mi.RcWork.Left),
		Top:    int(mi.RcWork.Top),
		Right:  int(mi.RcWork.Right),
		Bottom: int(mi.RcWork.Bottom),
	}
	var cx, cy int
	if precise {
		cx, cy = clampWindowToWorkArea(st.X, st.Y, physW, physH, wa)
	} else {
		// 原显示器已不存在:锚回主屏工作区(保留用户尺寸)。
		cx, cy = clampWindowToWorkArea(wa.Left, wa.Top, physW, physH, wa)
	}
	procSetWindowPos.Call(hwnd, 0, uintptr(int32(cx)), uintptr(int32(cy)), uintptr(physW), uintptr(physH), swpNoZorder|swpNoActivate)

	ws.mu.Lock()
	ws.last = st
	ws.haveLast = true
	ws.mu.Unlock()
}

// Start 启动轮询 goroutine:每 wsSampleInterval 采样一次,几何变化稳定
// wsSettleDelay 后才落盘(防抖——拖动/调整过程中不写文件)。
func (ws *windowSession) Start() {
	ws.mu.Lock()
	if ws.stopped || ws.hwnd == 0 {
		ws.mu.Unlock()
		return
	}
	ws.mu.Unlock()

	go func() {
		ticker := time.NewTicker(wsSampleInterval)
		defer ticker.Stop()
		var lastChange time.Time
		for {
			select {
			case <-ws.stopCh:
				return
			case <-ticker.C:
				ws.mu.Lock()
				if ws.stopped {
					ws.mu.Unlock()
					return
				}
				hwnd := ws.hwnd
				ws.mu.Unlock()

				st, ok := sample(hwnd)
				if !ok {
					continue // 最小化/查询失败:保持上次状态
				}
				ws.mu.Lock()
				changed := !ws.haveLast || st != ws.last
				if changed {
					ws.last = st
					ws.haveLast = true
					ws.pending = true
					lastChange = time.Now()
				}
				shouldWrite := ws.pending && time.Since(lastChange) >= wsSettleDelay
				if shouldWrite {
					ws.pending = false
				}
				snapshot := ws.last
				ws.mu.Unlock()

				if shouldWrite {
					_ = saveWindowState(ws.path, snapshot) // 轮询路径容忍失败
				}
			}
		}
	}()
}

// Shutdown 停轮询并同步落盘当前几何(OnBeforeClose 调用,幂等)。
// 用 stopped 标志而非 sync.Once:隐藏收托后 Resume 会重启会话,Once 不可复用。
// stopped 标志同时充当 stopCh 的 close-once 守卫:Resume 重启时新建 channel,
// 并发/重复 Shutdown 不会二次 close 已关闭的 channel(panic)。
func (ws *windowSession) Shutdown() {
	ws.mu.Lock()
	if ws.stopped {
		ws.mu.Unlock()
		return
	}
	ws.stopped = true
	hwnd := ws.hwnd
	close(ws.stopCh)
	ws.stopCh = nil // Shutdown 后 channel 已关闭;Resume 负责重建
	ws.mu.Unlock()
	if hwnd == 0 {
		return
	}
	if st, ok := sample(hwnd); ok {
		_ = saveWindowState(ws.path, st)
	}
}

// IsMinimized 报告窗口当前是否最小化(IsIconic 语义,调试端点用)。
// 未定位窗口(hwnd=0)时返回 false。
func (ws *windowSession) IsMinimized() bool {
	ws.mu.Lock()
	hwnd := ws.hwnd
	ws.mu.Unlock()
	if hwnd == 0 {
		return false
	}
	iconic, _, _ := procIsIconic.Call(hwnd)
	return iconic != 0
}

// Resume 在 Shutdown 之后重启轮询(窗口从托盘恢复显示时调用,幂等)。
// 已定位过窗口(hwnd != 0)才恢复;未定位过说明窗口从未找到,恢复无意义。
// stopCh 可能为 nil(Shutdown 置空)或已关闭——这里统一重建,Start 的
// select 只读新 channel,无二次 close 风险。
func (ws *windowSession) Resume() {
	ws.mu.Lock()
	if !ws.stopped || ws.hwnd == 0 {
		ws.mu.Unlock()
		return
	}
	ws.stopped = false
	ws.stopCh = make(chan struct{})
	ws.mu.Unlock()
	ws.Start()
}
