package app

// WebView2 渲染器崩溃恢复(契约 v1.0.6 §4:渲染器重建后页面恢复/SSE 重连/
// 无重复采集/无历史丢失/退出正常)。
//
// 实测(windows,driver 582.99,wails v2.17.4 + go-webview2 v1.0.22):杀渲染器
// 进程后 wails 只在 stderr 记一行 "WebVie2wProcess failed with kind 1",
// Chromium 显示原生错误页(RESULT_CODE_KILLED + 刷新按钮),但:
//   - WebView2 不会自动重建渲染器(进程树里渲染器消失,无新进程);
//   - wails 的 runtime.WindowReload/WindowReloadApp 都经 ExecJS 实现——错误页
//     没有 wails 注入的 runtime 对象,WindowReload 无效;WindowReloadApp 的
//     window.location.href 赋值在错误页上有效(任何已加载文档都有 location);
//   - SSE 连接随渲染器死亡而断开(clients 1→0),页面不恢复就永远为 0;
//   - 后端(采集/HTTP/SQLite/NVML)完全健康,退出路径不受影响。
//
// 因此恢复必须在后端触发:拦截 wails 的 ProcessFailed 日志行(自定义
// options.Logger 能收到 Sprintf 后的完整消息),渲染器类 kind(1/3)时调用
// runtime.WindowReloadApp 做一次 COM 级导航——错误页与活页面上都有效。
// 代价:导航到 startURL(根路由),SPA 当前路由丢失(崩溃恢复可接受;路由
// 保持需前端把路由镜像到 localStorage,属前端域)。
//
// kind 枚举(go-webview2 edge):0=BROWSER_PROCESS_EXITED(wails 直接
// os.Exit(-1),无需恢复)、1=RENDER_PROCESS_EXITED、2=RENDER_PROCESS_
// UNRESPONSIVE(可能自愈,不重载)、3=FRAME_RENDER_PROCESS_EXITED。

import (
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/wailsapp/wails/v2/pkg/logger"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// wails v2.17.4 渲染器进程失败的日志前缀(注意 wails 源码的拼写
// "WebVie2wProcess"——少了一个 w,匹配必须原样)。
const wailsProcessFailedPrefix = "WebVie2wProcess failed with kind "

// 渲染器类失败 kind(go-webview2 COREWEBVIEW2_PROCESS_FAILED_KIND)。
const (
	wvKindRenderExited     uint32 = 1
	wvKindFrameRenderExit  uint32 = 3
	rendererReloadDebounce        = 3 * time.Second // 崩溃循环时防重载风暴
)

// parseProcessFailedKind 从 wails 的 ProcessFailed 日志消息解析 kind;
// 非该消息返回 ok=false。
func parseProcessFailedKind(msg string) (uint32, bool) {
	rest, ok := strings.CutPrefix(msg, wailsProcessFailedPrefix)
	if !ok {
		return 0, false
	}
	kind, err := strconv.ParseUint(strings.TrimSpace(rest), 10, 32)
	if err != nil {
		return 0, false
	}
	return uint32(kind), true
}

// rendererCrashLogger 包装 wails logger:转发全部消息到 fallback(保持默认
// stderr 输出),并把渲染器类 ProcessFailed 转成 Desktop.HandleRendererCrash。
// Run 在 wails.Run 之前构造(desktop 已就绪),生命周期随进程。
type rendererCrashLogger struct {
	fallback logger.Logger
	desktop  *Desktop
}

var _ logger.Logger = (*rendererCrashLogger)(nil)

func (l *rendererCrashLogger) Print(m string)   { l.fallback.Print(m) }
func (l *rendererCrashLogger) Trace(m string)   { l.fallback.Trace(m) }
func (l *rendererCrashLogger) Debug(m string)   { l.fallback.Debug(m) }
func (l *rendererCrashLogger) Info(m string)    { l.fallback.Info(m) }
func (l *rendererCrashLogger) Warning(m string) { l.fallback.Warning(m) }
func (l *rendererCrashLogger) Fatal(m string)   { l.fallback.Fatal(m) }

func (l *rendererCrashLogger) Error(m string) {
	l.fallback.Error(m)
	kind, ok := parseProcessFailedKind(m)
	if !ok {
		return
	}
	switch kind {
	case wvKindRenderExited, wvKindFrameRenderExit:
		l.desktop.HandleRendererCrash(kind)
	}
	// kind 0(浏览器进程退出)由 wails 直接 os.Exit(-1);kind 2(无响应)
	// 可能自愈;其余 kind 与页面恢复无关——均不触发重载。
}

// rendererCrashDecision 是 HandleRendererCrash 的纯决策(单测可测,与
// desktop_window 的 decideCloseAction 同模式):销毁/无窗口运行时 → 不重载;
// 防抖窗口内 → 不重载(崩溃循环保护);否则重载并推进时间戳。
func rendererCrashDecision(destroyed, hasCtx bool, last, now time.Time, debounce time.Duration) (reload bool, nextLast time.Time) {
	if destroyed || !hasCtx {
		return false, last
	}
	if now.Sub(last) < debounce {
		return false, last
	}
	return true, now
}

// HandleRendererCrash 渲染器死亡后的页面恢复入口(退出分类取证的一部分:
// 日志行 + SSE clients 回落/恢复构成「渲染器退出」判据)。
func (d *Desktop) HandleRendererCrash(kind uint32) {
	d.mu.Lock()
	reload, nextLast := rendererCrashDecision(
		d.destroyed.Load(), d.wailsCtx != nil,
		d.lastRendererReload, time.Now(), rendererReloadDebounce)
	if !reload {
		d.mu.Unlock()
		if d.wailsCtx != nil {
			log.Printf("webview2: 渲染器崩溃(kind %d)处于防抖窗口内,跳过重载", kind)
		}
		return
	}
	d.lastRendererReload = nextLast
	ctx := d.wailsCtx
	d.mu.Unlock()
	log.Printf("webview2: 渲染器进程退出(kind %d),重载页面以从错误页恢复", kind)
	runtime.WindowReloadApp(ctx)
}
