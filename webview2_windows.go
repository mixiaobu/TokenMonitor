//go:build windows

package main

// WebView2 依赖核实与友好提示。
//
// Wails v2 的 Windows 桌面渲染依赖 Microsoft Edge WebView2 Runtime:
//   - Win11 自带(系统组件,随 Windows 更新);
//   - Win10 大部分渠道版本随 Edge 浏览器安装;
//   - 纯净/精简系统可能完全缺失 → wails 创建窗口失败,默认报错对普通用户
//     不可读。这里在启动前探测注册表,缺失时弹一个可操作的提示框,然后
//     照常继续启动(Win10 若存在旧版 Edge/WebView2 常青组件仍可能成功;
//     彻底缺失时 wails 自身的错误是最后防线)。
//
// 探测方式:EdgeUpdate 为 Evergreen Runtime 登记的注册表值
// HKLM|HKCU\SOFTWARE\[WOW6432Node\]Microsoft\EdgeUpdate\Clients\{GUID},
// 其中 "pv"(REG_SZ)= 运行时版本号。任一键存在即视为已安装。

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

var (
	modAdvapi32       = syscall.NewLazyDLL("advapi32.dll")
	procRegOpenKeyExW = modAdvapi32.NewProc("RegOpenKeyExW")
	procRegQueryExW   = modAdvapi32.NewProc("RegQueryValueExW")
	procRegCloseKey   = modAdvapi32.NewProc("RegCloseKey")
)

const (
	hkeyLocalMachine uintptr = 0x80000002
	hkeyCurrentUser  uintptr = 0x80000001
	keyRead                  = 0x20019 // KEY_READ
	keyWow64_64              = 0x00000100
	keyWow64_32              = 0x00000200
	regSz                    = 1
	errFileNotFound          = 2   // ERROR_FILE_NOT_FOUND
	errBadPath               = 0x2 // ERROR_PATH_NOT_FOUND(同值域,容错即可)
)

// webView2ClientGUID 是 EdgeUpdate 给 Evergreen Runtime 分配的客户端 GUID。
const webView2ClientGUID = `{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}`

// regQuerySzView 读取字符串注册表值(指定 WOW64 视图);键/值不存在或
// 类型不符返回 ok=false。
func regQuerySzView(root uintptr, subKey, valueName string, wowFlags uintptr) (string, bool) {
	keyPtr, err := syscall.UTF16PtrFromString(subKey)
	if err != nil {
		return "", false
	}
	var h syscall.Handle
	r, _, _ := procRegOpenKeyExW.Call(root, uintptr(unsafe.Pointer(keyPtr)), 0, keyRead|wowFlags, uintptr(unsafe.Pointer(&h)))
	if r != 0 {
		return "", false
	}
	defer procRegCloseKey.Call(uintptr(h))

	namePtr, err := syscall.UTF16PtrFromString(valueName)
	if err != nil {
		return "", false
	}
	var buf [512]uint16
	var bufLen uint32 = uint32(len(buf)) * 2
	var valueType uint32
	// RegQueryValueExW(hKey, lpValueName, lpReserved, lpType, lpData, lpcbData)
	r, _, _ = procRegQueryExW.Call(uintptr(h), uintptr(unsafe.Pointer(namePtr)), 0,
		uintptr(unsafe.Pointer(&valueType)), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&bufLen)))
	if r != 0 || valueType != regSz || bufLen == 0 || bufLen > uint32(len(buf))*2 {
		return "", false
	}
	n := (bufLen / 2) - 1 // 去掉结尾 NUL
	if n > uint32(len(buf))-1 {
		return "", false
	}
	return syscall.UTF16ToString(buf[:n]), true
}

// regQuerySz 在 64/32 两个注册表视图里依次尝试:常青运行时可能由 32 位
// 安装器登记在 WOW6432Node 视图下(本机实测正是如此,64 位视图查不到)。
func regQuerySz(root uintptr, subKey, valueName string) (string, bool) {
	for _, flags := range []uintptr{keyWow64_64, keyWow64_32} {
		if v, ok := regQuerySzView(root, subKey, valueName, flags); ok {
			return v, true
		}
	}
	return "", false
}

// webView2FolderPresent 是注册表之外的兜底:Evergreen 运行时的默认安装
// 目录存在且非空同样视为已安装(注册表损坏但文件仍在的极端情况)。
func webView2FolderPresent() bool {
	for _, dir := range []string{
		filepath.Join(os.Getenv("ProgramFiles(x86)"), `Microsoft\EdgeWebView\Application`),
		filepath.Join(os.Getenv("ProgramFiles"), `Microsoft\EdgeWebView\Application`),
		filepath.Join(os.Getenv("LOCALAPPDATA"), `Microsoft\EdgeWebView\Application`),
	} {
		if dir == "" {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err == nil && len(entries) > 0 {
			return true
		}
	}
	return false
}

// webView2Version 返回已安装的 WebView2 运行时版本;未找到返回 ok=false。
// 探测点:HKLM/HKCU × 64/32 注册表视图,再加默认安装目录兜底。
func webView2Version() (string, bool) {
	subKey := `SOFTWARE\Microsoft\EdgeUpdate\Clients\` + webView2ClientGUID
	for _, root := range []uintptr{hkeyLocalMachine, hkeyCurrentUser} {
		if v, ok := regQuerySz(root, subKey, "pv"); ok && v != "" {
			return v, true
		}
	}
	if webView2FolderPresent() {
		return "", true // 文件在、版本未知:同样视为已安装
	}
	return "", false
}

// ensureWebView2 在启动窗口前探测 WebView2 运行时;缺失时给出可操作的
// 提示(下载链接 + 说明),然后照常继续——不替用户做「装不装」的决定。
func ensureWebView2() {
	if _, ok := webView2Version(); ok {
		return
	}
	msg := "未检测到 Microsoft Edge WebView2 Runtime。\n\n" +
		"TokenMonitor 的窗口界面依赖 WebView2(Win11 自带;Win10 一般随 Edge 浏览器安装)。\n" +
		"程序将尝试继续启动,若窗口未能出现,请安装运行时后重试:\n" +
		"https://developer.microsoft.com/microsoft-edge/webview2/\n\n" +
		"(安装约 2MB 引导程序,会自动下载并安装运行时,无需管理员权限也可按用户安装。)"
	fmt.Fprintln(os.Stderr, "TokenMonitor: "+msg)
	messageBox("TokenMonitor", msg, false)
}

// messageBox 弹一个无所有者的提示框(GUI 程序无控制台);全项目唯一的
// user32 MessageBoxW 通道(notifyPortInUse 与 ensureWebView2 共用)。
// asError 选择错误/信息图标;编码/转换失败时静默返回。
func messageBox(title, text string, asError bool) {
	modUser32 := syscall.NewLazyDLL("user32.dll")
	procMessageBoxW := modUser32.NewProc("MessageBoxW")
	titlePtr, err1 := syscall.UTF16PtrFromString(title)
	textPtr, err2 := syscall.UTF16PtrFromString(text)
	if err1 != nil || err2 != nil {
		return
	}
	icon := uintptr(0x00000040) // MB_ICONINFORMATION
	if asError {
		icon = 0x00000010 // MB_ICONERROR
	}
	procMessageBoxW.Call(
		0, // HWND(NULL): no owner
		uintptr(unsafe.Pointer(textPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		uintptr(0x00040000|icon), // MB_TOPMOST | icon
	)
}
