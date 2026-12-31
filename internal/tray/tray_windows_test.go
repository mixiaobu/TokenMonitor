//go:build windows

package tray

// Windows 专属测试:真实创建托盘窗口/图标/消息循环。
// 测试二进制没有 wails 编入的图标资源,TestMain 注入「从仓库 icon.ico 文件
// 加载」的替代实现(与生产同一 LoadImageW 调用,仅资源→文件)。

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"
)

const lrLoadFromFile = 0x00000010 // LR_LOADFROMFILE

func TestMain(m *testing.M) {
	icoPath, err := filepath.Abs(filepath.Join("..", "..", "build", "windows", "icon.ico"))
	if err == nil {
		if _, statErr := os.Stat(icoPath); statErr == nil {
			loadTrayIcon = func() (uintptr, error) {
				p, encErr := syscall.UTF16PtrFromString(icoPath)
				if encErr != nil {
					return 0, encErr
				}
				h, _, lastErr := procLoadImageW.Call(0, uintptr(unsafe.Pointer(p)), imageIcon, 0, 0, lrLoadFromFile)
				if h == 0 {
					return 0, fmt.Errorf("LoadImageW(%s): %w", icoPath, lastErr)
				}
				return h, nil
			}
		}
	}
	os.Exit(m.Run())
}

// newRealTray 创建真实托盘;通知区域不可用(无头 CI 等)时 Skip 而非失败。
func newRealTray(t *testing.T) *Tray {
	t.Helper()
	tr, err := New(Callbacks{})
	if err != nil {
		if strings.Contains(err.Error(), "通知区域不可用") {
			t.Skipf("当前环境 Shell_NotifyIcon 不可用(无头会话无通知区域): %v", err)
		}
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(tr.Remove)
	return tr
}

// waitApplied 轮询等待消息线程把 tip 应用到 appliedTip(验证消息泵存活)。
func waitApplied(t *testing.T, tr *Tray, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tr.mu.Lock()
		applied := tr.appliedTip
		tr.mu.Unlock()
		if applied == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待提示应用超时: appliedTip = %q, want %q", mustApplied(tr), want)
}

func mustApplied(tr *Tray) string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.appliedTip
}

func TestTrayRealLifecycleAndTooltip(t *testing.T) {
	tr := newRealTray(t)

	// 首次 SetTooltip 立即投递(lastWin32 为零值)→ 消息线程应用。
	tr.SetTooltip("TokenMonitor 测试")
	waitApplied(t, tr, "TokenMonitor 测试")

	// 相同文案重复调用:变更检测直接返回,不产生新的 Win32 更新。
	before := mustApplied(tr)
	tr.SetTooltip("TokenMonitor 测试")
	time.Sleep(50 * time.Millisecond)
	if got := mustApplied(tr); got != before {
		t.Errorf("重复 SetTooltip 不应触发更新: %q → %q", before, got)
	}

	// 空串清除提示。
	tr.SetTooltip("")
	waitApplied(t, tr, "")
}

func TestTrayTaskbarCreatedReadds(t *testing.T) {
	tr := newRealTray(t)
	if tr.taskbarCreated == 0 {
		t.Fatal("TaskbarCreated 消息 ID 未注册")
	}

	// 注入 TaskbarCreated(模拟 Explorer 重启)→ 重新 NIM_ADD;
	// 随后用一条 wmTrayTip 哨兵证明消息循环仍按序处理且未崩溃。
	tr.post(tr.taskbarCreated)
	tr.mu.Lock()
	tr.tip = "after-taskbar"
	tr.appliedTip = "stale" // 强制 flush 走 Win32 路径
	tr.mu.Unlock()
	tr.post(wmTrayTip)
	waitApplied(t, tr, "after-taskbar")
}

func TestTrayRemoveFromMessageThread(t *testing.T) {
	// Exit 回调运行在消息线程上;回调里同步 Remove(常见接线:菜单「退出」→
	// B 的退出流程 → tray.Remove)不得死锁——同线程时 Remove 不等 done。
	var tr *Tray
	exited := make(chan struct{})
	var err error
	tr, err = New(Callbacks{Exit: func() {
		tr.Remove()
		close(exited)
	}})
	if err != nil {
		if strings.Contains(err.Error(), "通知区域不可用") {
			t.Skipf("当前环境 Shell_NotifyIcon 不可用: %v", err)
		}
		t.Fatalf("New: %v", err)
	}
	// 在消息线程上触发 WM_QUERYENDSESSION → Exit 回调 → 同线程 Remove。
	procPostMessageW.Call(tr.hwnd, wmQueryEnd, 0, 0)
	select {
	case <-exited:
	case <-time.After(3 * time.Second):
		t.Fatal("Exit 回调内同步 Remove 死锁")
	}
	// Remove 已把 WM_QUIT 排队:消息线程处理完当前消息后退出。
	select {
	case <-tr.done:
	case <-time.After(3 * time.Second):
		t.Fatal("消息线程未退出")
	}
}

func TestTrayRemoveStopsMessageThread(t *testing.T) {
	base := runtime.NumGoroutine()
	tr, err := New(Callbacks{})
	if err != nil {
		if strings.Contains(err.Error(), "通知区域不可用") {
			t.Skipf("当前环境 Shell_NotifyIcon 不可用: %v", err)
		}
		t.Fatalf("New: %v", err)
	}
	tr.Remove()

	// Remove 返回时消息线程已 close(done);goroutine 完全退出可能晚几毫秒。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= base {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("消息线程 goroutine 未退出: NumGoroutine = %d, 基线 = %d", runtime.NumGoroutine(), base)
}

func TestTipUTF16Truncation(t *testing.T) {
	// 超长文本截断到 szTip 安全上限。
	long := strings.Repeat("测", 200)
	units := tipUTF16(long)
	if len(units) > trayTipMaxChars {
		t.Fatalf("截断后长度 %d > %d", len(units), trayTipMaxChars)
	}
	// 截断切开代理对时不得 panic,且结果可正常解码。
	emoji := "a" + strings.Repeat("\U0001F600", 100) // 1 + 200 UTF-16 码元
	units = tipUTF16(emoji)
	if len(units) > trayTipMaxChars {
		t.Fatalf("emoji 截断后长度 %d > %d", len(units), trayTipMaxChars)
	}
	if units[0] != 'a' {
		t.Fatalf("截断破坏了首字符: %U", units[0])
	}
	decoded := string(utf16.Decode(units))
	if !strings.HasPrefix(decoded, "a") {
		t.Fatalf("解码结果异常: %q", decoded[:min(8, len(decoded))])
	}
}
