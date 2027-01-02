package app

// renderer_recovery_test.go — 契约 v1.0.6 §4 渲染器崩溃恢复的纯逻辑覆盖
// （与 desktop_window 的 decideCloseAction 同模式：决策函数单测，runtime
// 调用留给活体实验）。

import (
	"testing"
	"time"
)

func TestParseProcessFailedKind(t *testing.T) {
	cases := []struct {
		msg  string
		kind uint32
		ok   bool
	}{
		{"WebVie2wProcess failed with kind 1", 1, true},  // 渲染器进程退出
		{"WebVie2wProcess failed with kind 3", 3, true},  // 帧渲染器进程退出
		{"WebVie2wProcess failed with kind 0", 0, true},  // 浏览器进程退出(wails 自行 os.Exit)
		{"WebVie2wProcess failed with kind 2", 2, true},  // 无响应(决策层跳过)
		{"WebVie2wProcess failed with kind  7", 7, true}, // 多余空格容错
		{"WebVie2wProcess failed with kind abc", 0, false},
		{"WebProcess failed with kind 1", 0, false}, // 拼写修正版不匹配(wails 源码拼写如此)
		{"webview2: 渲染器进程退出(kind 1)", 0, false},     // 本包自己的日志不二次解析
		{"", 0, false},
	}
	for _, c := range cases {
		kind, ok := parseProcessFailedKind(c.msg)
		if ok != c.ok || (ok && kind != c.kind) {
			t.Errorf("parseProcessFailedKind(%q) = (%d,%v), want (%d,%v)", c.msg, kind, ok, c.kind, c.ok)
		}
	}
}

func TestRendererCrashDecision(t *testing.T) {
	now := time.Now()
	base := now.Add(-10 * time.Second)
	cases := []struct {
		name      string
		destroyed bool
		hasCtx    bool
		last      time.Time
		want      bool
	}{
		{"首次崩溃(零值时间戳)重载", false, true, time.Time{}, true},
		{"防抖窗口外重载", false, true, base, true},
		{"防抖窗口内跳过", false, true, now.Add(-1 * time.Second), false},
		{"已销毁跳过", true, true, base, false},
		{"无窗口运行时跳过", false, false, base, false},
	}
	for _, c := range cases {
		reload, next := rendererCrashDecision(c.destroyed, c.hasCtx, c.last, now, rendererReloadDebounce)
		if reload != c.want {
			t.Errorf("%s: reload = %v, want %v", c.name, reload, c.want)
		}
		if reload && !next.Equal(now) {
			t.Errorf("%s: nextLast = %v, want now", c.name, next)
		}
		if !reload && !next.Equal(c.last) {
			t.Errorf("%s: nextLast = %v, want unchanged %v", c.name, next, c.last)
		}
	}
}
