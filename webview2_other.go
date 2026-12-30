//go:build !windows

package main

// 非 Windows 平台桩:WebView2 探测与提示框均为 no-op(见 webview2_windows.go)。
// 注意:main.go 的 kernel32 LazyDLL 本来也只在 Windows 有意义,本桩只保证
// 跨平台 `go vet ./...` 编译通过。

// ensureWebView2 空操作。
func ensureWebView2() {}

// messageBox 空操作。
func messageBox(title, text string, asError bool) {}
