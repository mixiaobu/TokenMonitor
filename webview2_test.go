//go:build windows

package main

// webview2_windows.go 的注册表管线 sanity 测试:用系统必有的键验证
// RegOpenKeyExW/RegQueryValueExW 的参数顺序与 UTF16 处理正确
// (WebView2 键本身在没装运行时的机器上不存在,不能做硬断言)。

import "testing"

func TestRegQuerySzKnownKey(t *testing.T) {
	v, ok := regQuerySz(hkeyLocalMachine, `SOFTWARE\Microsoft\Windows NT\CurrentVersion`, "ProductName")
	if !ok || v == "" {
		t.Fatalf("ProductName lookup failed (ok=%v, v=%q) — 注册表管线有问题", ok, v)
	}
	t.Logf("ProductName = %q", v)
}

func TestRegQuerySzMissingKey(t *testing.T) {
	if _, ok := regQuerySz(hkeyLocalMachine, `SOFTWARE\TokenMonitor\NoSuchKey`, "pv"); ok {
		t.Error("missing key should return ok=false")
	}
}

func TestWebView2VersionOnThisMachine(t *testing.T) {
	// 不断言「一定装了」(CI/纯净系统可能没有),只断言一致性:
	// 有版本号 ⇒ ok;目录兜底命中 ⇒ ok。本机(开发机)应命中注册表。
	v, ok := webView2Version()
	t.Logf("webView2Version = %q (ok=%v)", v, ok)
	if v != "" && !ok {
		t.Error("version non-empty but ok=false")
	}
}
