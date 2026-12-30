// TokenMonitor — phase 1: a single-binary desktop monitor for Basalt
// (llama.cpp fork) token usage. Wails v2 shell + built-in HTTP service
// (default 127.0.0.1:9191) serving the embedded Web UI and REST/SSE API.
//
// Startup order (docs/architecture.md §7):
//  0. single-instance gate (phase 5 task 3): a second launch signals the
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
	"net"
	"os"
	"strconv"
	"syscall"
	"time"
	"unsafe"

	"github.com/wailsapp/wails/v2/pkg/runtime"

	"tokenmonitor/internal/app"
	"tokenmonitor/internal/config"
)

// Embed the built frontend. The directory must exist at build time; a minimal
// placeholder index.html is committed so `go build` works before the first
// frontend build (the real build overwrites it).
//
//go:embed all:frontend/dist
var embeddedFrontend embed.FS

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "TokenMonitor: "+err.Error())
		os.Exit(1)
	}
}

func run() error {
	// Phase 5 task 3: single-instance gate BEFORE anything binds or opens a
	// window. A second launch raises the first instance's window and exits 0
	// without touching the port, the databases or NVML.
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

	// §14:窗口创建前探测 WebView2 运行时,缺失时给可操作的提示(不阻断)。
	ensureWebView2()

	return app.Run(app.Options{
		Store:    store,
		Listener: lis,
		StaticFS: static,
		// Phase 5 task 3: start the activation watcher only once the Wails
		// window runtime is live (runtime.Window* calls need it).
		OnWailsStartup: func(ctx context.Context) {
			if si != nil && si.first {
				watchActivations(si, ctx)
			}
		},
	})
}

// ---------------------------------------------------------------------------
// Single instance (phase 5 task 3)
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
// signals, raise the window (unminimise + show + brief always-on-top flash)
// and emit "app:activate" so the frontend can react (focus a tab, toast…).
// Started from the Wails OnStartup hook — runtime.Window* calls require a
// live window runtime.
func watchActivations(si *singleInstance, ctx context.Context) {
	go func() {
		for si.waitActivation() {
			// Wails v2.17.4 window calls carry no error return.
			if runtime.WindowIsMinimised(ctx) {
				runtime.WindowUnminimise(ctx)
			}
			runtime.WindowShow(ctx)
			// Acknowledge BEFORE the flash: the waiting second instance can
			// exit immediately instead of riding out the animation.
			si.ackActivation()
			runtime.EventsEmit(ctx, "app:activate")
			// Brief always-on-top flash to grab attention even when the
			// window sits behind other apps.
			runtime.WindowSetAlwaysOnTop(ctx, true)
			time.Sleep(250 * time.Millisecond)
			runtime.WindowSetAlwaysOnTop(ctx, false)
		}
	}()
}

// notifyPortInUse writes the message to stderr and, on Windows, pops a
// message box (GUI apps have no console). Uses user32.dll MessageBoxW via
// syscall — no CGO required.
func notifyPortInUse(message string) {
	fmt.Fprintln(os.Stderr, "TokenMonitor: "+message)
	modUser32 := syscall.NewLazyDLL("user32.dll")
	procMessageBoxW := modUser32.NewProc("MessageBoxW")
	titlePtr, err1 := syscall.UTF16PtrFromString("TokenMonitor")
	textPtr, err2 := syscall.UTF16PtrFromString(message)
	if err1 != nil || err2 != nil {
		return
	}
	const (
		mbOK        = 0x00000000
		mbIconError = 0x00000010
		mbTopmost   = 0x00040000
	)
	r1, _, _ := procMessageBoxW.Call(
		0, // HWND(NULL): no owner
		uintptr(unsafe.Pointer(textPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		uintptr(mbOK|mbIconError|mbTopmost),
	)
	_ = r1
}
