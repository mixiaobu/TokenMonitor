// TokenMonitor — a single-binary desktop monitor for Basalt (llama.cpp fork)
// token usage. Wails v2 shell + built-in HTTP service (default
// 127.0.0.1:9191) serving the embedded Web UI and REST/SSE API.
//
// Startup order (docs/architecture.md §7):
//  0. single-instance gate: a second launch signals the
//     first instance to raise its window and exits — no duplicate HTTP
//     listener, NVML collector or SQLite writers ever start;
//  1. load settings (%APPDATA%\TokenMonitor\config.json);
//  2. probe the configured port with net.Listen — on failure show a Windows
//     message box (no console in GUI mode) and exit with code 1;
//  3. hand the pre-bound listener to internal/app (HTTP service first,
//     Wails window second).
package main

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"log"
	"net"
	"os"
	"runtime"
	"strconv"
	"syscall"
	"time"
	"unsafe"

	"tokenmonitor/internal/app"
	"tokenmonitor/internal/config"
)

// Embed the built frontend. The directory must exist at build time; a minimal
// placeholder index.html is committed so `go build` works before the first
// frontend build (the real build overwrites it).
//
//go:embed all:frontend/dist
var embeddedFrontend embed.FS

// 退出记录:环境变量 TM_EXIT_FILE 指定文件路径,设置后进程退出前把
// 「退出码 + 原因」写入该文件(覆盖写),供外部包装器取证偶发退出。
// 未设置时不写。
//
// 覆盖面说明(五类退出判定见 docs 报告):本文件只记录走 main() 的退出
// (0 正常 / 1 启动错误 / 2 panic)。两类第三方退出路径绕过这里,只能靠
// 包装器记录的进程退出码识别:
//   - wails 检测到 WebView2 浏览器进程崩溃 → os.Exit(-1)(4294967295);
//   - go-webview2 的 COM 调用失败(errorCallback)→ 打印 "[WebView2 Error]"
//     到 STDOUT(不是 stderr!)后 os.Exit(1)。
//
// exitReason 是正常退出(code 0)的原因描述,写入 TM_EXIT_FILE 供取证;
// run() 在第二实例短路路径改写它,其余情况保持默认(wails.Run 返回)。
var exitReason = "normal exit (wails.Run returned)"

func main() {
	// 取证时间戳:stdlib log(hardware 首采/停机阶段/退出决策)默认无时间戳,
	// 包装器取证需要时间线;在唯一出口处设置一次。
	log.SetFlags(log.LstdFlags)
	code, reason := guardedRun()
	writeExitRecord(code, reason)
	os.Exit(code)
}

// guardedRun 是 main() 顶层的单点诊断:recover 捕获逃逸出 run() 的 panic
// (含 wails 主循环栈上 go-webview2 COM 对象已释放一类的崩溃),把完整
// stack 与退出原因写到 stderr 后以退出码 2 结束——仅记录,不吞异常:不
// 继续运行、不降级重试。正常路径返回 run() 的结果(0 或 1)。
func guardedRun() (code int, reason string) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintln(os.Stderr, "TokenMonitor: 未捕获 panic(退出码 2)")
			fmt.Fprintf(os.Stderr, "TokenMonitor: %v\n", r)
			stack := make([]byte, 16384)
			n := runtime.Stack(stack, false)
			fmt.Fprintln(os.Stderr, string(stack[:n]))
			code, reason = 2, fmt.Sprintf("panic: %v", r)
		}
	}()
	err := run()
	if err != nil {
		fmt.Fprintln(os.Stderr, "TokenMonitor: "+err.Error())
		return 1, "startup error: " + err.Error()
	}
	// wails.Run 正常返回(窗口关闭放行/托盘退出/系统关机)或第二实例
	// 短路退出:原因见 exitReason(run() 会改写)。
	return 0, exitReason
}

// processStart 是进程启动时刻(退出记录用:uptime 归因「启动期卡死」与
// 「运行期死亡」)。
var processStart = time.Now()

// writeExitRecord 把退出码与原因写入 TM_EXIT_FILE 指定的文件。写入失败
// 静默(取证设施,不允许它影响退出流程本身)。
//
// 第一行保持「<code> <reason>」格式(外部包装器按行首整数解析);其后追加
// 取证附加行(pid/启动时刻/存活时长/停机阶段线索)——契约 v1.0.6 §4 退出
// 分类扩展:包装器据此区分 托管作业回收/渲染器退出/真崩溃(五类表判据见
// docs 报告)。
func writeExitRecord(code int, reason string) {
	path := os.Getenv("TM_EXIT_FILE")
	if path == "" {
		return
	}
	body := fmt.Sprintf("%d %s\npid=%d started=%s uptime=%s\n",
		code, reason, os.Getpid(),
		processStart.Format(time.RFC3339),
		time.Since(processStart).Round(time.Millisecond))
	_ = os.WriteFile(path, []byte(body), 0o644)
}

func run() error {
	applyInstanceSuffix()
	// Single-instance gate BEFORE anything binds or opens a window. A second
	// launch raises the first instance's window and exits 0 without touching
	// the port, the databases or NVML.
	si, err := acquireSingleInstance()
	if err != nil {
		// Best-effort: a failure of the gate itself (kernel object problems)
		// must not brick startup — continue as the (only) instance.
		fmt.Fprintln(os.Stderr, "TokenMonitor: 单实例检查失败,按首实例继续: "+err.Error())
	} else if !si.first {
		// Another instance owns the mutex. Ask it to activate its window and
		// wait briefly for its acknowledgment; if it is still starting up the
		// ack never comes and we exit anyway (its window appears moments
		// later on its own). Exit code 0: this is the normal "already running"
		// path, not an error.
		if !si.requestActivation(3 * time.Second) {
			fmt.Fprintln(os.Stderr, "TokenMonitor: 已有实例正在启动,本次退出")
		}
		exitReason = "second instance activated predecessor window"
		return nil
	}
	if si != nil {
		defer si.release()
	}

	store := config.NewStore(config.DataDir())
	settings, err := store.Load()
	if err != nil {
		// Corrupt/unreadable config must not brick the app: warn on stderr
		// (visible when launched from a terminal) and fall back to defaults.
		fmt.Fprintln(os.Stderr, "TokenMonitor: 配置加载失败,回退默认设置: "+err.Error())
		settings = store.Reset()
	}

	// Port probe BEFORE anything else binds or opens a window
	// (architecture.md §7). The listener is kept and handed to the app.
	addr := net.JoinHostPort(settings.Network.BindAddress, strconv.Itoa(settings.Network.Port))
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		msg := fmt.Sprintf("端口 %d 已被占用,TokenMonitor 无法启动。\n可关闭占用程序后重试,或修改配置文件中的 network.port:\n%s",
			settings.Network.Port, config.ConfigPath(store.Dir()))
		notifyPortInUse(msg)
		return fmt.Errorf("端口 %d 已被占用: %w", settings.Network.Port, err)
	}
	defer lis.Close()

	static, err := fs.Sub(embeddedFrontend, "frontend/dist")
	if err != nil {
		return fmt.Errorf("前端资源缺失: %w", err)
	}

	// 窗口创建前探测 WebView2 运行时,缺失时给可操作的提示(不阻断)。
	ensureWebView2()

	// desktop 控制器由 app.Run 在 OnStartup 里交接(OnDesktopReady 钩子);
	// 激活 watcher 收敛到 Desktop.HandleActivation(恢复窗口 + 广播激活事件)。
	var desktop *app.Desktop

	return app.Run(app.Options{
		Store:    store,
		Listener: lis,
		StaticFS: static,
		OnDesktopReady: func(d *app.Desktop) {
			desktop = d
		},
		// Start the activation watcher only once the Wails window runtime
		// is live (runtime.Window* calls need it) and the desktop controller
		// is wired (OnDesktopReady runs first).
		OnWailsStartup: func(ctx context.Context) {
			if si != nil && si.first && desktop != nil {
				watchActivations(si, ctx, desktop.HandleActivation)
			}
		},
	})
}

// ---------------------------------------------------------------------------
// Single instance
//
// Wails v2 has no built-in single-instance mechanism, so the gate is built
// from three Windows kernel objects (all in the Local\ namespace — per-user
// session scope, no SeCreateGlobalPrivilege needed):
//
//	Local\TokenMonitor.SingleInstance  named mutex, HELD for the lifetime of
//	                                 the first instance. The OS destroys it
//	                                 automatically when the last handle
//	                                 closes (process exit/crash) — there is
//	                                 no stale-mutex state to clean up.
//	Local\TokenMonitor.Activate       manual-reset event: second instance →
//	                                 first instance ("raise your window").
//	Local\TokenMonitor.Activated      manual-reset event: first → second
//	                                 ("activation processed, you may exit").
//
// The second instance never binds the port, opens the databases or touches
// NVML: it exits before app.Run. Because the gate runs FIRST, a double-click
// while the port is still held by the first instance can never produce the
// misleading "port in use" message box.
// ---------------------------------------------------------------------------

// Kernel-object names. Vars (not consts) so the unit tests can isolate
// themselves from a RUNNING production instance — the Local\ namespace is
// session-wide, and a live TokenMonitor.exe would otherwise make the first
// test acquire report "already exists".
var (
	singleInstanceMutexName = "Local\\TokenMonitor.SingleInstance"
	activateEventName       = "Local\\TokenMonitor.Activate"
	activatedEventName      = "Local\\TokenMonitor.Activated"
)

// 开发/测试并行实例:设置 TM_INSTANCE 后缀时,单实例三件套加后缀隔离
// (并发代理各自起后端互不抢锁;生产启动不设该变量,行为不变)。
func applyInstanceSuffix() {
	if s := os.Getenv("TM_INSTANCE"); s != "" {
		singleInstanceMutexName += "-" + s
		activateEventName += "-" + s
		activatedEventName += "-" + s
	}
}

const (
	errorAlreadyExists = 183 // ERROR_ALREADY_EXISTS
	waitObject0        = 0   // WAIT_OBJECT_0
	infinite           = 0xFFFFFFFF
)

var (
	modKernel32             = syscall.NewLazyDLL("kernel32.dll")
	procCreateMutexW        = modKernel32.NewProc("CreateMutexW")
	procCreateEventW        = modKernel32.NewProc("CreateEventW")
	procOpenEventW          = modKernel32.NewProc("OpenEventW")
	procSetEvent            = modKernel32.NewProc("SetEvent")
	procResetEvent          = modKernel32.NewProc("ResetEvent")
	procWaitForSingleObject = modKernel32.NewProc("WaitForSingleObject")
	procCloseHandle         = modKernel32.NewProc("CloseHandle")
)

// singleInstance carries the kernel handles of one launch. first=true means
// this process owns the mutex (the primary instance); first=false means a
// predecessor is alive and this process should activate it and exit.
type singleInstance struct {
	first     bool
	mutex     syscall.Handle
	activate  syscall.Handle
	activated syscall.Handle
}

// acquireSingleInstance tries to become the primary instance. On success
// first=true and the caller MUST keep the returned value alive until exit
// (the mutex handle is what other launches detect). On a false result the
// handles are already closed and only requestActivation is usable.
func acquireSingleInstance() (*singleInstance, error) {
	namePtr, err := syscall.UTF16PtrFromString(singleInstanceMutexName)
	if err != nil {
		return nil, err
	}
	// bInitialOwner=false: we only want EXISTENCE detection, not ownership
	// semantics — any handle to the named mutex keeps it alive.
	// LazyProc.Call's third return is the raw GetLastError as syscall.Errno:
	// ERROR_ALREADY_EXISTS (183) means a predecessor holds the named mutex.
	r, _, lastErr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(namePtr)))
	if r == 0 {
		return nil, fmt.Errorf("CreateMutexW(%s): %w", singleInstanceMutexName, lastErr)
	}
	mutex := syscall.Handle(r)

	if errno, ok := lastErr.(syscall.Errno); ok && errno == errorAlreadyExists {
		// A predecessor is alive. Open its signaling events and ask it to
		// raise its window.
		si := &singleInstance{first: false, mutex: mutex}
		si.activate, err = openEvent(activateEventName, 0x0002|0x001F0001) // EVENT_MODIFY_STATE | SYNCHRONIZE
		if err != nil {
			si.closeHandles()
			return nil, err
		}
		si.activated, err = openEvent(activatedEventName, 0x001F0001) // SYNCHRONIZE
		if err != nil {
			si.closeHandles()
			return nil, err
		}
		return si, nil
	}

	// We are the first (and currently only) instance: create the handshake
	// events. Manual-reset so an activation that arrives while the watcher is
	// between cycles is never lost (it stays signaled until the watcher
	// resets it after processing).
	si := &singleInstance{first: true, mutex: mutex}
	si.activate, err = createEvent(activateEventName)
	if err != nil {
		si.closeHandles()
		return nil, err
	}
	si.activated, err = createEvent(activatedEventName)
	if err != nil {
		si.closeHandles()
		return nil, err
	}
	return si, nil
}

func createEvent(name string) (syscall.Handle, error) {
	namePtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	// manual-reset, initially false
	r, _, lastErr := procCreateEventW.Call(0, 1, 0, uintptr(unsafe.Pointer(namePtr)))
	if r == 0 {
		return 0, fmt.Errorf("CreateEventW(%s): %w", name, lastErr)
	}
	return syscall.Handle(r), nil
}

func openEvent(name string, access uint32) (syscall.Handle, error) {
	namePtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	r, _, lastErr := procOpenEventW.Call(uintptr(access), 0, uintptr(unsafe.Pointer(namePtr)))
	if r == 0 {
		return 0, fmt.Errorf("OpenEventW(%s): %w", name, lastErr)
	}
	return syscall.Handle(r), nil
}

// requestActivation signals the primary instance and waits up to timeout for
// its acknowledgment. Returns true when the ack arrived (the primary window
// has been raised); false on timeout — normal when the primary is still
// starting up. Never blocks longer than timeout.
func (si *singleInstance) requestActivation(timeout time.Duration) bool {
	_, _, _ = procSetEvent.Call(uintptr(si.activate))
	ms := uint32(timeout.Milliseconds())
	if ms == 0 {
		ms = 1
	}
	w, _, _ := procWaitForSingleObject.Call(uintptr(si.activated), uintptr(ms))
	return int(w) == waitObject0
}

// waitActivation blocks until an activation is signaled (or the process is
// going away). Returns false when the wait failed — the watcher loop then
// exits instead of spinning.
func (si *singleInstance) waitActivation() bool {
	w, _, _ := procWaitForSingleObject.Call(uintptr(si.activate), infinite)
	return int(w) == waitObject0
}

// ackActivation marks the activation as processed (releases a waiting second
// instance) and re-arms the activate event for the next signal.
func (si *singleInstance) ackActivation() {
	_, _, _ = procResetEvent.Call(uintptr(si.activate))
	_, _, _ = procSetEvent.Call(uintptr(si.activated))
}

// release closes every handle. The mutex dies with the process anyway (last
// handle closed → OS destroys it), so no other bookkeeping is needed.
func (si *singleInstance) release() {
	si.closeHandles()
}

func (si *singleInstance) closeHandles() {
	for _, h := range []syscall.Handle{si.activate, si.activated, si.mutex} {
		if h != 0 {
			_, _, _ = procCloseHandle.Call(uintptr(h))
		}
	}
	si.activate, si.activated, si.mutex = 0, 0, 0
}

// watchActivations runs the activation loop: every time a second launch
// signals, acknowledge, then hand off to activate (Desktop.HandleActivation:
// unminimise + show + brief always-on-top flash — 闪烁逻辑只此一处 — plus
// the "app:activate" broadcast; both guarded by the window lifecycle mutex,
// so a post-destroy signal never touches the runtime).
// Started from the Wails OnStartup hook — runtime.Window* calls require a
// live window runtime.
func watchActivations(si *singleInstance, ctx context.Context, activate func(context.Context)) {
	go func() {
		for si.waitActivation() {
			// Acknowledge BEFORE the restore: the waiting second instance can
			// exit immediately instead of riding out the flash animation.
			si.ackActivation()
			activate(ctx)
		}
	}()
}

// notifyPortInUse writes the message to stderr and pops a message box
// (GUI apps have no console); the MessageBoxW plumbing lives in
// webview2_windows.go (single shared channel, no CGO required).
func notifyPortInUse(message string) {
	fmt.Fprintln(os.Stderr, "TokenMonitor: "+message)
	messageBox("TokenMonitor", message, true)
}
