//go:build windows

package tray

// Windows 原生系统托盘(任务书 §二/§三/§四/§七)。
//
// 实现方案:
//   - 自建隐藏顶层消息窗口(RegisterClassExW + CreateWindowExW,从不 ShowWindow),
//     跑在专用 OS 线程上(goroutine 内 runtime.LockOSThread):窗口消息归属创建
//     线程,消息循环绝不能借用主线程/Wails 循环。
//   - Shell_NotifyIconW 注册/更新/删除托盘图标;回调从 WndProc 直达
//     (消息线程即回调线程),因此回调必须快(重活由调用方 go 出去)。
//   - 图标复用 wails 编入 EXE 的 build/windows/icon.ico(多尺寸 16–256px):
//     wails v2.17.4 的 CLI 用 tc-hib/winres 打包资源,packager.go 调用
//     rs.SetIcon(winres.RT_ICON, ico) 而 RT_ICON=ID(3),即组图标资源 ID 为 3
//     (对 build/bin/TokenMonitor.exe 实测:RT_GROUP_ICON(14) id=3、
//     RT_ICON(3) id=1..7 共 7 个尺寸)。加载用 LoadImageW + LR_DEFAULTSIZE,
//     系统按 SM_CXICON 选最接近的尺寸,通知区域按托盘大小缩放绘制。
//     资源缺失(裸 go build 无 winres 注入)时降级系统默认图标,不整体报错。
//   - Explorer 重启:WndProc 收 TaskbarCreated 注册消息 → 重新 NIM_ADD。
//     同一 hwnd+uid 重复 ADD 是「替换」语义(Shell_NotifyIcon 按 uid 在
//     hwnd 的通知槽位表里查找,存在则覆盖),不会叠加多个图标;Remove 之后
//     再 ADD 同样正常。
//   - 关机/注销:WM_QUERYENDSESSION 调 Exit 回调后返回 1(允许关机,不阻止);
//     系统随后强杀进程也可接受(退出流程幂等)。
//   - 故障安全:New 任何一步失败(窗口类/图标/NIM_ADD)→ 清理已建资源并返回
//     错误,由调用方回退(保持主窗口显示);全局只允许一个 Tray 实例,
//     重复 New 返回错误。
//   - DPI/多显示器/远程桌面/睡眠:托盘图标由 shell 绘制,与进程 DPI 感知无关;
//     Explorer 重启由 TaskbarCreated 覆盖。其余图标丢失场景(如 shell 内部
//     异常)没有系统事件可挂钩,不做轮询兜底。
//
// Win32 绑定风格与 main.go 一致:syscall.NewLazyDLL + 本地常量/结构体。
// 不用 golang.org/x/sys/windows:本项目锁定的 x/sys v0.50.0 未导出
// MSG/POINT/WNDCLASSEX/WM_* 等 GUI 类型(实测 go doc 无该符号),自行定义
// 反而零依赖、不动 go.mod。

import (
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

const (
	wmTrayTip  = wmApp + 1 // 自定义:刷新悬停提示(不携带参数,读内部状态)
	wmTrayMenu = wmApp + 2 // 自定义:右键弹菜单(把 TrackPopupMenu 挪出 WndProc)

	wmApp         = 0x8000
	wmUser        = 0x0400
	wmQuit        = 0x0012
	wmLButtonUp   = 0x0202
	wmLButtonDbl  = 0x0203
	wmRButtonUp   = 0x0205
	wmContextMenu = 0x007B
	wmQueryEnd    = 0x0011

	nimAdd    = 0x00000000 // NIM_ADD
	nimModify = 0x00000001 // NIM_MODIFY
	nimDelete = 0x00000002 // NIM_DELETE

	nifMessage = 0x00000001 // NIF_MESSAGE
	nifIcon    = 0x00000002 // NIF_ICON
	nifTip     = 0x00000004 // NIF_TIP

	imageIcon      = 0x00000001 // IMAGE_ICON(LoadImage 类型)
	lrDefaultSize  = 0x00000040 // LR_DEFAULTSIZE:cx/cy=0 时用 SM_CXICON/SM_CYICON
	lrShared       = 0x00008000 // LR_SHARED:系统缓存,进程内共享,无需 DestroyIcon
	idiApplication = 32512      // IDI_APPLICATION:系统默认应用图标

	tpmRightButton = 0x0002 // TPM_RIGHTBUTTON
	tpmReturnCmd   = 0x0100 // TPM_RETURNCMD:选中项 ID 作返回值
	tpmLeftAlign   = 0x0000 // TPM_LEFTALIGN(值为 0,显式写出便于阅读)

	mfString    = 0x00000000 // MF_STRING
	mfSeparator = 0x00000800 // MF_SEPARATOR

	menuOpen    = 1 // 菜单命令 ID:打开 TokenMonitor
	menuBrowser = 2 // 菜单命令 ID:浏览器打开
	menuExit    = 3 // 菜单命令 ID:退出

	trayClassName   = "TokenMonitorTrayWindow"
	trayUid         = 1001        // Shell_NotifyIcon 的 uID(单实例,固定)
	trayTipMaxChars = 127         // szTip[128] 含 NUL,UTF-16 安全上限
	tooltipInterval = time.Second // 悬停提示节流:≥1s 最多一次 Win32 更新
)

var (
	modUser32   = syscall.NewLazyDLL("user32.dll")
	modKernel32 = syscall.NewLazyDLL("kernel32.dll")

	procRegisterClassExW   = modUser32.NewProc("RegisterClassExW")
	procUnregisterClassW   = modUser32.NewProc("UnregisterClassW")
	procCreateWindowExW    = modUser32.NewProc("CreateWindowExW")
	procDestroyWindow      = modUser32.NewProc("DestroyWindow")
	procDefWindowProcW     = modUser32.NewProc("DefWindowProcW")
	procGetMessageW        = modUser32.NewProc("GetMessageW")
	procTranslateMessage   = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW   = modUser32.NewProc("DispatchMessageW")
	procPostMessageW       = modUser32.NewProc("PostMessageW")
	procLoadImageW         = modUser32.NewProc("LoadImageW")
	procLoadIconW          = modUser32.NewProc("LoadIconW")
	procCreatePopupMenu    = modUser32.NewProc("CreatePopupMenu")
	procAppendMenuW        = modUser32.NewProc("AppendMenuW")
	procTrackPopupMenu     = modUser32.NewProc("TrackPopupMenu")
	procDestroyMenu        = modUser32.NewProc("DestroyMenu")
	procGetCursorPos       = modUser32.NewProc("GetCursorPos")
	procRegisterWindowMsgW = modUser32.NewProc("RegisterWindowMessageW")

	// Shell_NotifyIconW 在 shell32.dll;GetModuleHandleW 在 kernel32.dll。
	modShell32           = syscall.NewLazyDLL("shell32.dll")
	procShellNotifyIconW = modShell32.NewProc("Shell_NotifyIconW")
	procGetModuleHandleW = modKernel32.NewProc("GetModuleHandleW")

	procGetCurrentThreadId = modKernel32.NewProc("GetCurrentThreadId")
)

// msg 对应 Win32 MSG(x64 布局,48 字节;Pt 在本实现中不使用但必须占位)。
type msg struct {
	Hwnd    uintptr
	Message uint32
	_       uint32 // 对齐 padding
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	_       uint32
	Pt      [2]int32
}

// point 对应 Win32 POINT。
type point struct {
	X, Y int32
}

// wndClassEx 对应 Win32 WNDCLASSEXW(x64 布局,80 字节)。
type wndClassEx struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

// notifyIconDataW 对应 Win32 NOTIFYICONDATAW(Windows SDK shellapi.h 布局)。
// 注意首字段是 DWORD cbSize(shell 据此判断结构体版本/尺寸,缺失或不符会
// 直接 E_FAIL);CallbackMessage 后与 cbSize 后各有一个对齐 padding。
type notifyIconDataW struct {
	CbSize           uint32
	_                uint32 // 对齐 padding
	HWnd             uintptr
	UID              uint32
	Flags            uint32
	CallbackMessage  uint32
	_                uint32 // 对齐 padding
	Icon             uintptr
	Tip              [128]uint16
	State            uint32
	StateMask        uint32
	Info             [256]uint16
	TimeoutOrVersion uint32
	InfoTitle        [64]uint16
	InfoFlags        uint32
	GuidItem         [16]byte // 本实现不用,占位保证后续字段偏移正确
	BalloonIcon      uintptr
}

// Tray 是一个已注册的托盘图标。消息线程持有窗口与图标;SetTooltip/Remove
// 可从任意 goroutine 调用(内部经 PostMessage 收敛回消息线程)。
type Tray struct {
	cb             Callbacks
	hwnd           uintptr
	wndProc        uintptr // syscall.NewCallback 结果,须保活防 GC(类注册的原生引用 GC 不认识)
	icon           uintptr // LR_SHARED 加载,进程退出前无需 DestroyIcon
	taskbarCreated uint32
	threadID       uint32 // 消息线程 ID(Remove 的同线程检测用)
	ready          chan error
	done           chan struct{} // 消息线程退出确认

	mu             sync.Mutex
	tip            string    // 最近一次请求的提示文案
	appliedTip     string    // 最近一次实际写入 Win32 的文案
	lastWin32      time.Time // 最近一次 Win32 更新时刻(节流基准)
	flushScheduled bool      // 已有一条待处理的 wmTrayTip
	menuPending    bool      // 已有一条待处理的 wmTrayMenu(右键双消息去重)

	removeOnce sync.Once
}

// active 是包级单例守卫:全局只允许一个托盘(通知槽位按 hwnd+uid 唯一,
// 两个实例会互相覆盖提示/菜单回调,不如直接拒绝)。
var (
	activeMu sync.Mutex
	active   *Tray
)

// New 创建托盘:专用消息线程 + 隐藏消息窗口 + Shell_NotifyIconW 注册图标。
// 成功后托盘图标存在直到 Remove;任何一步失败都清理已建资源并返回错误
// (调用方回退为显示主窗口)。重复调用(上一个未 Remove)返回错误。
func New(cb Callbacks) (*Tray, error) {
	activeMu.Lock()
	defer activeMu.Unlock()
	if active != nil {
		return nil, fmt.Errorf("托盘已创建:全局只允许一个 Tray 实例")
	}
	t := &Tray{
		cb:    cb,
		ready: make(chan error, 1),
		done:  make(chan struct{}),
	}
	go t.run()
	if err := <-t.ready; err != nil {
		return nil, err
	}
	active = t
	return t, nil
}

// SetTooltip 更新悬停提示。内部做:与上次相同 → 直接返回(不调 Win32);
// 节流(≥1s 最多一次 Win32 更新;节流窗口内的最后一次文案经延时投递兜底,
// 不会被更早的丢弃);UTF-16 编码;按 NOTIFYICONDATAW.szTip 上限截断。
// 空串 = 清除提示。
func (t *Tray) SetTooltip(text string) {
	t.mu.Lock()
	if text == t.tip {
		t.mu.Unlock()
		return
	}
	t.tip = text
	if !t.flushScheduled {
		t.flushScheduled = true
		delay := tooltipInterval - time.Since(t.lastWin32)
		t.mu.Unlock()
		if delay > 0 {
			// 节流窗口内的变更延时投递;flush 时读的是最新 t.tip,天然去重。
			time.AfterFunc(delay, func() { t.post(wmTrayTip) })
		} else {
			t.post(wmTrayTip)
		}
		return
	}
	t.mu.Unlock()
	// 已有待处理 flush:它执行时会读到最新 tip,无需再投递。
}

// Remove 删除托盘图标并销毁消息窗口(等消息线程确认退出,避免 goroutine 泄漏)。
// 幂等(多次调用安全);Remove 之后 New 可再次成功。
func (t *Tray) Remove() {
	t.removeOnce.Do(func() {
		// 先撤包级单例,允许后续 New(消息线程可能尚未退出,但新实例
		// 的窗口/图标句柄独立,互不影响)。
		activeMu.Lock()
		if active == t {
			active = nil
		}
		activeMu.Unlock()

		// WM_QUIT 让 GetMessage 返回 0,消息线程随后做清理并关闭 done。
		procPostMessageW.Call(t.hwnd, wmQuit, 0, 0)
		// 同线程调用(如 Exit 回调里同步 Remove)时 WM_QUIT 已排队、要等当前
		// 回调返回才会被处理,此处不能等 done(否则死锁)。
		if currentThreadID() != t.threadID {
			<-t.done
		}
	})
}

// post 向消息窗口投递自定义消息(窗口已销毁时投递失败,静默即可)。
func (t *Tray) post(m uint32) {
	procPostMessageW.Call(t.hwnd, uintptr(m), 0, 0)
}

// postMenu 投递菜单请求(带去重:已有待处理请求时跳过)。
func (t *Tray) postMenu() {
	t.mu.Lock()
	if t.menuPending {
		t.mu.Unlock()
		return
	}
	t.menuPending = true
	t.mu.Unlock()
	t.post(wmTrayMenu)
}

// run 是消息线程主体:锁定 OS 线程 → 建窗口/图标 → 泵消息 → 清理退出。
func (t *Tray) run() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if err := t.setup(); err != nil {
		t.ready <- err
		return
	}
	t.ready <- nil

	var m msg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), t.hwnd, 0, 0)
		if int(r) <= 0 {
			// 0 = WM_QUIT(正常退出);-1 = 取消息失败(窗口已被外部销毁)。
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}

	// 清理必须在消息线程上做(窗口归属该线程)。
	_, _ = t.shellNotify(nimDelete, 0, nil)
	t.destroyWindow()
	close(t.done)
}

// setup 在消息线程上创建窗口类、消息窗口、加载图标并 NIM_ADD 注册。
// 任何一步失败都回滚已建资源并返回错误。
func (t *Tray) setup() error {
	t.taskbarCreated = registerWindowMessage("TaskbarCreated")
	t.threadID = currentThreadID()

	classPtr, err := syscall.UTF16PtrFromString(trayClassName)
	if err != nil {
		return fmt.Errorf("托盘窗口类名编码失败: %w", err)
	}
	titlePtr, err := syscall.UTF16PtrFromString("TokenMonitor Tray")
	if err != nil {
		return fmt.Errorf("托盘窗口标题编码失败: %w", err)
	}
	hInst := getModuleHandle()

	var wc wndClassEx
	wc.CbSize = uint32(unsafe.Sizeof(wc))
	t.wndProc = syscall.NewCallback(t.wndProcFunc)
	wc.LpfnWndProc = t.wndProc
	wc.HInstance = hInst
	wc.LpszClassName = classPtr
	// 先注销可能残留的同名类(上次实例异常退出等),保证本次注册的 wndproc
	// 一定生效——RegisterClassExW 对已存在类名的行为不更新 wndproc。
	procUnregisterClassW.Call(uintptr(unsafe.Pointer(classPtr)), hInst)
	if atom, _, lastErr := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); atom == 0 {
		return fmt.Errorf("RegisterClassExW(%s): %w", trayClassName, lastErr)
	}

	// 隐藏顶层窗口(父=NULL、无 WS_VISIBLE、从不 ShowWindow):
	// 必须用顶层窗口而非 HWND_MESSAGE 消息专用窗口——WM_QUERYENDSESSION 与
	// TaskbarCreated 都广播给桌面顶层窗口,消息专用窗口收不到。
	hwnd, _, lastErr := procCreateWindowExW.Call(
		0, // dwExStyle
		uintptr(unsafe.Pointer(classPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		0,          // dwStyle:无 WS_VISIBLE → 永不显示
		0, 0, 0, 0, // X, Y, nWidth, nHeight
		0, // hwndParent = NULL(顶层)
		0, // hMenu
		hInst,
		0, // lpParam
	)
	if hwnd == 0 {
		procUnregisterClassW.Call(uintptr(unsafe.Pointer(classPtr)), hInst)
		return fmt.Errorf("CreateWindowExW(%s): %w", trayClassName, lastErr)
	}
	t.hwnd = hwnd

	icon, err := loadTrayIcon()
	if err != nil {
		t.destroyWindow()
		return err
	}
	t.icon = icon

	// NIM_ADD 注册图标(回调消息 + 图标 + 初始空提示)。失败 = shell 通知区域不可用。
	if ok, err := t.shellNotify(nimAdd, nifMessage|nifIcon|nifTip, nil); !ok {
		t.destroyWindow()
		return fmt.Errorf("Shell_NotifyIconW(NIM_ADD) 失败:通知区域不可用: %w", err)
	}
	return nil
}

// destroyWindow 销毁窗口并注销窗口类(setup 失败回滚与 run 收尾共用)。
func (t *Tray) destroyWindow() {
	procDestroyWindow.Call(t.hwnd)
	if classPtr, err := syscall.UTF16PtrFromString(trayClassName); err == nil {
		procUnregisterClassW.Call(uintptr(unsafe.Pointer(classPtr)), getModuleHandle())
	}
}

// wndProcFunc 是消息窗口过程。只做轻量分发:回调必须快速返回(消息线程即
// 回调线程,阻塞这里 = 阻塞托盘消息泵)。
func (t *Tray) wndProcFunc(hwnd uintptr, m uint32, wParam, lParam uintptr) uintptr {
	switch m {
	case t.taskbarCreated:
		// Explorer 重启:重新注册图标。同 hwnd+uid 重复 NIM_ADD 是替换语义
		// (shell 按 uid 查槽位,存在即覆盖),不会叠加。带上当前提示:
		// NIM_ADD 的 szTip 为空会清掉已显示的 tooltip。
		t.mu.Lock()
		tip := t.appliedTip
		t.mu.Unlock()
		_, _ = t.shellNotify(nimAdd, nifMessage|nifIcon|nifTip, tipUTF16(tip))
	case wmTrayTip:
		t.flushTooltip()
	case wmTrayMenu:
		t.mu.Lock()
		t.menuPending = false
		t.mu.Unlock()
		t.showContextMenu()
	case wmLButtonUp, wmLButtonDbl:
		// 左键单击与双击都直接调幂等的 Open(「显示并激活」永不含隐藏语义):
		// 双击时 shell 发 UP+DBLCLK(+可能再一个 UP),多次 Open 结果一致,
		// 不存在「先显示再隐藏」的闪烁。不做 GetDoubleClickTime 去抖——
		// 那会让每次单击响应延迟 ~500ms,只为省掉双击期间 1–2 次幂等轻调用,
		// 得不偿失。
		if t.cb.Open != nil {
			t.cb.Open()
		}
	case wmRButtonUp, wmContextMenu:
		// TrackPopupMenu 内部自带模态消息泵,若在 WndProc 里直接调用会嵌套
		// 泵消息;改为 PostMessage 回消息循环,在循环层取光标位置再弹菜单。
		// 右键可能同时到达 WM_RBUTTONUP 与 WM_CONTEXTMENU:menuPending 去重,
		// 避免连弹两次菜单。
		t.postMenu()
	case wmQueryEnd:
		// 关机/注销:调退出回调(幂等、快速)后返回 1 允许关机,绝不阻止。
		if t.cb.Exit != nil {
			t.cb.Exit()
		}
		return 1
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(m), wParam, lParam)
	return r
}

// showContextMenu 在消息循环层弹出右键菜单并分发选择(见 wmTrayMenu 注释)。
func (t *Tray) showContextMenu() {
	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))

	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)

	appendMenu := func(id uint32, text string) {
		textPtr, err := syscall.UTF16PtrFromString(text)
		if err != nil {
			return
		}
		procAppendMenuW.Call(menu, mfString, uintptr(id), uintptr(unsafe.Pointer(textPtr)))
	}
	appendMenu(menuOpen, "打开 TokenMonitor")
	appendMenu(menuBrowser, "浏览器打开")
	procAppendMenuW.Call(menu, mfSeparator, 0, 0)
	appendMenu(menuExit, "退出")

	// TPM_RETURNCMD:选择结果作返回值(0 = 关闭菜单未选),免去 WM_COMMAND 转发。
	// 参数序:hMenu, uFlags, x, y, nReserved(0), hWnd(属主窗口), rclPr(0)——
	// 属主缺失(NULL)时菜单无捕获/激活归属,表现为一闪即关。
	sel, _, _ := procTrackPopupMenu.Call(
		menu,
		tpmRightButton|tpmReturnCmd|tpmLeftAlign,
		uintptr(pt.X), uintptr(pt.Y),
		0, uintptr(t.hwnd), 0,
	)
	switch int(sel) {
	case menuOpen:
		if t.cb.Open != nil {
			t.cb.Open()
		}
	case menuBrowser:
		if t.cb.Browser != nil {
			t.cb.Browser()
		}
	case menuExit:
		if t.cb.Exit != nil {
			t.cb.Exit()
		}
	}
}

// flushTooltip 在消息线程上把最新 tip 写入 Win32(变更检测 + 节流在此收敛)。
func (t *Tray) flushTooltip() {
	t.mu.Lock()
	t.flushScheduled = false
	tip := t.tip
	if tip == t.appliedTip {
		t.mu.Unlock()
		return
	}
	units := tipUTF16(tip)
	t.mu.Unlock()

	// NIM_MODIFY 只带 NIF_TIP:未置位的 NIF_* 字段 shell 不会重置
	// (图标/回调消息保持原值)。
	if ok, _ := t.shellNotify(nimModify, nifTip, units); !ok {
		return
	}
	t.mu.Lock()
	t.appliedTip = tip
	t.lastWin32 = time.Now()
	t.mu.Unlock()
}

// shellNotify 调 Shell_NotifyIconW。op = NIM_ADD/NIM_MODIFY/NIM_DELETE;
// flags 控制本次更新哪些字段;tip 非 nil 时写入 szTip(截断由调用方保证)。
func (t *Tray) shellNotify(op uint32, flags uint32, tip []uint16) (bool, error) {
	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.HWnd = t.hwnd
	nid.UID = trayUid
	nid.Flags = flags | nifMessage
	nid.CallbackMessage = wmUser
	nid.TimeoutOrVersion = 4 // NOTIFYICON_VERSION_4:按 Win10+ 布局解释结构体
	if flags&nifIcon != 0 {
		nid.Icon = t.icon
	}
	if flags&nifTip != 0 {
		copy(nid.Tip[:], tip) // 零值尾部即 NUL 终止符
	}
	r, _, lastErr := procShellNotifyIconW.Call(uintptr(op), uintptr(unsafe.Pointer(&nid)))
	if r == 0 {
		return false, lastErr
	}
	return true, nil
}

// tipUTF16 把提示文案编码为 NOTIFYICONDATAW.szTip 安全的 UTF-16 序列
// (≤127 码元)。截断可能切开代理对:解码回字符串再编码,孤立代理位成为 U+FFFD。
func tipUTF16(text string) []uint16 {
	units := utf16.Encode([]rune(text))
	if len(units) > trayTipMaxChars {
		units = utf16.Encode([]rune(string(utf16.Decode(units[:trayTipMaxChars]))))
	}
	return units
}

// loadTrayIcon 加载托盘图标,三级降级:
//  1. EXE 资源 ID 3(wails v2.17.4 CLI 经 tc-hib/winres 打包 icon.ico 的组图标
//     ID,证据见文件头);
//  2. EXE 资源 ID 1(常见兜底);
//  3. 系统默认图标(IDI_APPLICATION):裸 go build 产物没有 winres 注入的
//     图标资源(wails build 才生成),此时降级保证托盘功能(菜单/提示/点击)
//     可用,开发态不整体报错。
//
// LR_DEFAULTSIZE + cx/cy=0:系统按 SM_CXICON 从多尺寸 ICO 中选最接近的尺寸,
// 通知区域再按托盘大小缩放,16/20/24px 下均清晰。
// 变量而非函数常量:测试二进制没有 wails 资源,注入程序化生成的图标。
var loadTrayIcon = func() (uintptr, error) {
	for _, id := range []uint16{3, 1} {
		h, _, _ := procLoadImageW.Call(
			getModuleHandle(),
			uintptr(id), // MAKEINTRESOURCE(id)
			imageIcon,
			0, 0, // cxDesired/cyDesired = 0
			lrDefaultSize|lrShared,
		)
		if h != 0 {
			return h, nil
		}
	}
	// 系统图标不依赖模块句柄。实测部分 Windows 环境(Lite/精简版)的
	// LoadImageW 系统图标路径返回 1813(ERROR_RESOURCE_TYPE_NOT_FOUND),
	// 而 LoadIconW(0, IDI_APPLICATION) 稳定可用——兜底走 LoadIconW。
	// 返回的句柄归系统所有,不 DestroyIcon。
	h, _, _ := procLoadIconW.Call(0, idiApplication)
	if h != 0 {
		return h, nil
	}
	return 0, fmt.Errorf("加载托盘图标失败:EXE 资源无图标且系统默认图标不可用")
}

// registerWindowMessage 注册(或获取已注册的)窗口消息 ID。
func registerWindowMessage(name string) uint32 {
	namePtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return 0
	}
	r, _, _ := procRegisterWindowMsgW.Call(uintptr(unsafe.Pointer(namePtr)))
	return uint32(r)
}

// getModuleHandle 返回本 EXE 的模块句柄(资源/窗口类归属)。
func getModuleHandle() uintptr {
	h, _, _ := procGetModuleHandleW.Call(0)
	return h
}

// currentThreadID 返回当前 OS 线程 ID。
func currentThreadID() uint32 {
	id, _, _ := procGetCurrentThreadId.Call()
	return uint32(id)
}
