//go:build windows

package app

// 默认浏览器打开(urlutil.go 的平台实现,任务书 §三)。
//
// GUI 应用无控制台,不能依赖 exec.Command 的控制台窗口;ShellExecuteW 直接
// 走 shell 关联(http/https → 默认浏览器)。hwnd=NULL 让系统自行决定归属。
// 返回值 >32 为成功(<=32 是 SE_ERR_* 系列错误码)。

import (
	"fmt"
	"syscall"
	"unsafe"
)

const swShowNormal = 1 // SW_SHOWNORMAL: 显示并激活窗口

var (
	modShell32       = syscall.NewLazyDLL("shell32.dll")
	procShellExecute = modShell32.NewProc("ShellExecuteW")
)

// openBrowser 用默认浏览器打开 url。失败返回错误(调用方只记日志,不阻断)。
func openBrowser(url string) error {
	urlPtr, err := syscall.UTF16PtrFromString(url)
	if err != nil {
		return err
	}
	opPtr, _ := syscall.UTF16PtrFromString("open")
	r, _, lastErr := procShellExecute.Call(
		0,
		uintptr(unsafe.Pointer(opPtr)),
		uintptr(unsafe.Pointer(urlPtr)),
		0, 0,
		uintptr(swShowNormal),
	)
	if r <= 32 {
		return fmt.Errorf("ShellExecuteW(%s): %w", url, lastErr)
	}
	return nil
}
