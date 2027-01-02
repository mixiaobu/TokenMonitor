package app

// Desktop 窗口生命周期与托盘接线。
//
// 窗口状态机:Visible → Hidden(关闭收托)→ Visible → …;任意状态 → Exiting
// (托盘 Exit / 系统关机)。wails v2 的 OnBeforeClose 是唯一退出拦截点(只在
// Quit 路径触发):Hidden 判定 → 落盘几何 + WindowHide + return true 阻止关闭;
// Exiting → return false 放行完整退出。
//
// 并发模型:Desktop.mu 是唯一互斥临界区——状态转换、destroyed 置位与
// wails runtime 调用在同一临界区内完成,消除「守卫检查通过后窗口销毁、
// 再调 runtime」的竞态(销毁后的 runtime 调用会命中 go-webview2 已释放的
// COM 对象,在主循环栈上 panic 或触发 errorCallback 退出)。唯一例外:
// runtime.Quit 锁外调用(它同步重入 OnBeforeClose,持锁即死锁,见 quitApp)。
//
// 隐藏期间只有 wsSession.Shutdown(同步落盘几何)执行;采集/SQLite/NVML/HTTP/
// SSE/单实例 mutex 等后台全部继续(wails.Run 不返回 → shutdownStack 不执行)。
// wails.Run 返回后 shutdown() 释放托盘轮询,defer shutdownStack 释放其余资源。

import (
	"context"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/config"
	"tokenmonitor/internal/tray"
)

// 窗口状态常量(Desktop.state;转换一律在 mu 临界区内)。
const (
	winVisible int32 = iota
	winHidden
	winExiting
)

// closeAction 是 OnBeforeClose 的决策结果(决策抽成纯函数便于单测)。
type closeAction int

const (
	closeQuit closeAction = iota // 完整退出
	closeHide                    // 隐藏收托,后台继续
)

// decideCloseAction 是 OnBeforeClose 的纯决策函数:
//   - Exiting → 放行退出(托盘 Exit 已决定,经 runtime.Quit 走到这里);
//   - 关闭收托开启且托盘可用 → 隐藏(后台全继续);
//   - 其余(关闭收托关闭 / 托盘创建失败)→ 完整退出(回退路径)。
func decideCloseAction(state int32, closeToTray, trayAvailable bool) closeAction {
	if state == winExiting {
		return closeQuit
	}
	if closeToTray && trayAvailable {
		return closeHide
	}
	return closeQuit
}

// tooltipPollInterval 是托盘 tooltip 轮询周期(与采集周期同量级;托盘包内部
// 已做节流+变化检测,此处不再节流)。
const tooltipPollInterval = 2 * time.Second

// Desktop 是窗口生命周期 + 托盘 + tooltip 轮询的协调器。由 Run 创建,经
// OnStartup/OnBeforeClose 与托盘回调驱动;方法可从任意 goroutine 调用
// (wails runtime 调用线程安全,状态用原子变量)。
type Desktop struct {
	store      *config.Store
	hub        *collector.CollectorHub
	ws         *windowSession
	todayCache *collector.TodayCache // 已提交统计快照(契约 §6:tooltip 今日用量零 DB)

	// mu 是窗口生命周期的唯一互斥临界区:state/destroyed/wailsCtx/tray 的
	// 转换与 wails runtime 调用(WindowShow/Hide/EventsEmit…)都在同一临界
	// 区内完成,destroyed 也在锁内置位。由此消除「检查 destroyed 通过 →
	// 窗口销毁 → 再调 runtime」的竞态窗口(销毁后调用 runtime 会命中
	// go-webview2 已释放的 COM 对象)。禁止用 sleep/重试掩盖。
	// 例外:runtime.Quit 锁外调用——它同步重入 OnBeforeClose,持锁即死锁
	// (见 quitApp)。
	mu sync.Mutex

	state atomic.Int32 // winVisible / winHidden / winExiting

	// destroyed 标记窗口运行时已销毁(wails.Run 返回/shutdown):此后不再调用
	// runtime 函数(§11:窗口销毁后停止 runtime/ExecJS 调用)。与 state 分离——
	// Exiting 是状态机终态,destroyed 是资源终态;延迟回调据此短路。
	// 写者持 mu(与 runtime 调用同一临界区);读者可无锁(原子)。
	destroyed atomic.Bool

	tray *tray.Tray // nil = 创建失败(关闭收托退化为直接退出)

	// startHidden 是启动期决策(静默启动):构造时从设置读取,
	// Run 用它决定 options.App.StartHidden(窗口创建即隐藏,无首帧闪烁)。
	startHidden bool

	// pollCtx 控制 tooltip 轮询 goroutine 的退出(随 shutdown 取消)。
	pollCtx    context.Context
	pollCancel context.CancelFunc

	// wailsCtx 是 OnStartup 交接的窗口运行时上下文:调试端点(HTTP goroutine)
	// 没有 wails ctx,经此取用。mu 保护;shutdown 在锁内置 nil,销毁后
	// 调试端点/残留回调拿不到失效 ctx。
	wailsCtx context.Context

	// lastRendererReload 是上次渲染器崩溃重载触发时刻(mu 保护,防抖用,
	// 见 renderer_recovery.go)。
	lastRendererReload time.Time
}

// newDesktop 创建协调器。startHidden 取自 Store.StartMinimizedToTray()。
// todayCache 为 nil 时 tooltip 今日用量回退 hub 快照(测试桩可用)。
func newDesktop(store *config.Store, hub *collector.CollectorHub, ws *windowSession, todayCache *collector.TodayCache) *Desktop {
	pollCtx, pollCancel := context.WithCancel(context.Background())
	return &Desktop{
		store:       store,
		hub:         hub,
		ws:          ws,
		todayCache:  todayCache,
		startHidden: store.StartMinimizedToTray(),
		pollCtx:     pollCtx,
		pollCancel:  pollCancel,
	}
}

// StartHidden 报告是否需要静默启动(Run 据此设置 options.App.StartHidden)。
func (d *Desktop) StartHidden() bool { return d.startHidden }

// Start 在 OnStartup 钩子里执行(窗口已创建、runtime 就绪):保存窗口运行时
// 上下文;创建托盘;静默启动 → 窗口隐藏;启动 tooltip 轮询。托盘创建失败 →
// 回退显示主窗口(静默启动失去托盘入口时不能让用户看不见应用)。
func (d *Desktop) Start(ctx context.Context) {
	d.mu.Lock()
	d.wailsCtx = ctx
	d.mu.Unlock()

	t, err := tray.New(tray.Callbacks{
		// 回调在托盘消息线程执行,必须快:重活全部 go 出去。
		Open:    func() { d.RestoreWindow(ctx) },
		Browser: func() { d.openBrowser() },
		Exit:    func() { d.quitApp(ctx) },
	})
	if err != nil {
		log.Printf("托盘创建失败,回退普通窗口模式: %v", err)
	} else {
		d.tray = t
	}

	if d.startHidden {
		if d.tray == nil {
			// 静默启动依赖托盘作为入口:回退显示窗口。
			d.mu.Lock()
			runtime.WindowShow(ctx)
			d.emitWindowState(ctx, "visible")
			d.mu.Unlock()
			return
		}
		d.state.Store(winHidden)
		d.mu.Lock()
		d.emitWindowState(ctx, "hidden")
		d.mu.Unlock()
		// WebView2 页面加载完成前发出的事件可能被丢弃:延迟补发一次当前状态
		// (仅当仍处隐藏,避免与恢复显示竞争)。destroyed/Exiting 守卫:窗口
		// 运行时销毁或已决定退出后不再调用 runtime(§11 生命周期)。
		// 守卫检查与补发调用在同一临界区,关闭「检查后销毁」竞态。
		go func() {
			time.Sleep(2 * time.Second)
			d.mu.Lock()
			defer d.mu.Unlock()
			if d.destroyed.Load() || d.state.Load() != winHidden {
				return
			}
			d.emitWindowState(ctx, "hidden")
		}()
	}

	go d.pollTooltip(d.pollCtx)
}

// OnBeforeClose 是 wails 唯一的退出拦截点(只在 Quit 路径触发)。
// 返回 true 阻止关闭(隐藏收托);false 放行(wails.Run 返回,完整退出)。
func (d *Desktop) OnBeforeClose(ctx context.Context) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	trayOK := d.tray != nil
	// 退出分类取证(契约 v1.0.6 §4):记录拦截决策——「隐藏收托」与「完整退出」
	// 的分叉点是退出归因的第一判据。
	action := decideCloseAction(d.state.Load(), d.store.CloseToTray(), trayOK)
	actionName := "quit"
	if action == closeHide {
		actionName = "hide-to-tray"
	}
	log.Printf("app: OnBeforeClose → %s (state=%d close_to_tray=%v tray_ok=%v)",
		actionName, d.state.Load(), d.store.CloseToTray(), trayOK)
	if action == closeHide {
		// 隐藏收托:除 hideWindow 内的 wsSession.Shutdown(落盘几何)外不做
		// 任何 shutdownStack 动作——采集/SQLite/NVML/HTTP/SSE/单实例全部继续。
		d.hideWindowLocked(ctx)
		return true
	}
	// 完整退出:落盘几何,放行(windows 消息循环退出 → wails.Run 返回)。
	d.ws.Shutdown()
	d.state.Store(winExiting)
	return false
}

// hideWindow 隐藏窗口收托(OnBeforeClose 收托分支与调试端点 hide 共用):
// 同步落盘几何 + WindowHide + 状态置 Hidden + 通知前端。
//
// 状态用 CAS 而非无条件 Store:托盘 Exit 并发时 quitApp 可能已把状态 CAS 到
// Exiting,无条件 Store 会把它覆盖回 Hidden → 下一次 OnBeforeClose 误判收托,
// 应用卡在「退出被拦截」状态。CAS 失败(已是 Exiting)则跳过状态转换与事件。
//
// 调用方必须持有 mu(状态转换 + WindowHide + 事件在同一临界区)。
func (d *Desktop) hideWindowLocked(ctx context.Context) {
	d.ws.Shutdown()
	runtime.WindowHide(ctx)
	if !d.state.CompareAndSwap(winVisible, winHidden) &&
		!d.state.CompareAndSwap(winHidden, winHidden) {
		return // 已是 Exiting:退出流程优先,不再发 hidden 事件
	}
	d.emitWindowState(ctx, "hidden")
}

// RestoreWindow 是统一的窗口恢复入口:托盘 Open、单实例激活、
// 调试端点 show 都收敛到这里——不重复初始化后台、不建第二个托盘/SQLite 写入者。
//
// 隐藏 → 显示(并恢复几何轮询);最小化 → 恢复;已显示 → 激活前台。所有路径
// 都做一次 250ms 置顶闪烁抓注意力(闪烁逻辑收敛在此,别处不再做)。
//
// destroyed/Exiting 守卫与窗口操作在同一临界区:销毁置位与 runtime 调用
// 互斥,不存在「检查通过 → 销毁 → 调用」窗口。
func (d *Desktop) RestoreWindow(ctx context.Context) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.restoreWindowLocked(ctx)
}

// restoreWindowLocked 是 RestoreWindow 的锁内实现。调用方必须持有 mu。
func (d *Desktop) restoreWindowLocked(ctx context.Context) {
	if d.destroyed.Load() || d.state.Load() == winExiting {
		return // 已销毁/已在退出:不再做窗口操作(§11:销毁后不调 runtime)
	}
	// CAS 保证隐藏→显示的转换与事件只发生一次(并发激活不重复发事件)。
	if d.state.CompareAndSwap(winHidden, winVisible) {
		runtime.WindowShow(ctx)
		d.ws.Resume() // 恢复几何轮询(隐藏时 Shutdown 停掉了)
		d.emitWindowState(ctx, "visible")
	}
	if runtime.WindowIsMinimised(ctx) {
		runtime.WindowUnminimise(ctx)
	}
	// 250ms 置顶闪烁:窗口被其他应用遮挡时也能grab注意力。
	runtime.WindowSetAlwaysOnTop(ctx, true)
	time.Sleep(250 * time.Millisecond)
	runtime.WindowSetAlwaysOnTop(ctx, false)
}

// HandleActivation 是单实例激活 watcher 的入口(第二次启动请求置顶本实例):
// 恢复窗口 + 向前端广播 "app:activate"。守卫与两个 runtime 调用在同一临界区:
// 窗口销毁后 watcher 残留的激活信号不再触碰 runtime。
func (d *Desktop) HandleActivation(ctx context.Context) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.destroyed.Load() {
		return
	}
	d.restoreWindowLocked(ctx)
	runtime.EventsEmit(ctx, "app:activate")
}

// quitApp 托盘 Exit / 系统关机回调:置 Exiting 后经 runtime.Quit 走 OnBeforeClose
// 放行(唯一退出拦截点)。幂等:重复调用(连点 Exit / WM_QUERYENDSESSION 与
// Exit 并发)无副作用。
//
// runtime.Quit 是唯一必须放在 mu 临界区外的 runtime 调用:wails v2 的
// Frontend.Quit(windows/frontend.go)在调用者线程同步重入 OnBeforeClose,
// 而后者需要 mu——持锁调用会在非重入互斥上死锁(托盘线程卡死 → 菜单不
// 消失 → 主窗口 WM_CLOSE 也冻住)。因此状态 CAS 在锁内完成、Quit 在锁外;
// 解锁到 Quit 之间的窗口是良性的:destroyed 只会在 wails.Run 返回后由
// shutdown 置位,而 wails.Run 返回需要 OnBeforeClose 放行,放行又依赖本
// CAS 先完成。
func (d *Desktop) quitApp(ctx context.Context) {
	d.mu.Lock()
	if d.destroyed.Load() {
		d.mu.Unlock()
		return // 窗口运行时已销毁:不再调用 runtime.Quit(§11)
	}
	casOK := d.state.CompareAndSwap(winVisible, winExiting) ||
		d.state.CompareAndSwap(winHidden, winExiting)
	d.mu.Unlock()
	if !casOK {
		return // 已是 Exiting:幂等返回
	}
	runtime.Quit(ctx)
}

// controlWindow 是调试端点 POST /api/v1/debug/window 的动作入口:
// show/hide/toggle。返回 true=已应用,false=状态机拒绝(Exiting 或窗口运行时
// 未就绪)。show 收敛到 RestoreWindow(含置顶闪烁),与托盘/单实例同一路径。
func (d *Desktop) controlWindow(action string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	ctx := d.wailsCtx
	if ctx == nil || d.destroyed.Load() {
		return false // OnStartup 之前/已销毁:窗口运行时不可用
	}
	state := d.state.Load()
	if state == winExiting {
		return false
	}
	switch action {
	case "show":
		d.restoreWindowLocked(ctx)
		return true
	case "hide":
		if state == winHidden {
			return true // 已隐藏:幂等
		}
		d.hideWindowLocked(ctx)
		return true
	case "toggle":
		if state == winHidden {
			d.restoreWindowLocked(ctx)
		} else {
			d.hideWindowLocked(ctx)
		}
		return true
	}
	return false // 端点已做白名单校验,这里兜底
}

// shutdown 在 wails.Run 返回后执行:停 tooltip 轮询 + 释放托盘句柄 + 标记
// 窗口运行时销毁(此后 tray 回调残留触发/延迟 goroutine 均不再调 runtime,
// §11)。幂等(与 shutdownStack 同一约定);其余资源由 shutdownStack 释放。
func (d *Desktop) shutdown() {
	// destroyed 在锁内置位:与在途的 runtime 调用互斥——shutdown 返回后
	// 任何临界区都读到 destroyed=true,残留回调一律短路。
	d.mu.Lock()
	d.destroyed.Store(true)
	d.wailsCtx = nil // 销毁后调试端点/残留回调拿不到失效 ctx
	d.mu.Unlock()

	d.pollCancel()
	if d.tray != nil {
		// Remove 在锁外:它要等托盘消息线程退出,而消息线程可能正经回调
		// (Open/Exit)等待 mu——持锁调用会死锁。托盘包保证幂等。
		d.tray.Remove()
	}
	d.mu.Lock()
	d.tray = nil
	d.mu.Unlock()
}

// openBrowser 用默认浏览器打开当前监听地址。地址从 Store.Get()
// 动态读取(端口热修改/网卡监听/仅局域网监听都正确),禁止硬编码端口。
// 用户点击触发,频率低,Get() 的网络字段重算开销可接受。
func (d *Desktop) openBrowser() {
	s := d.store.Get()
	url := browserURL(s.Network.BindAddress, s.Network.Port)
	if err := openBrowser(url); err != nil {
		log.Printf("打开浏览器失败 (%s): %v", url, err)
	}
}

// pollTooltip 每 tooltipPollInterval 刷新托盘 tooltip,随 pollCtx 退出。
func (d *Desktop) pollTooltip(ctx context.Context) {
	for {
		d.updateTooltip()
		select {
		case <-ctx.Done():
			return
		case <-time.After(tooltipPollInterval):
		}
	}
}

// updateTooltip 从内存缓存组装 TooltipData 并推送(契约 §6:本路径零
// DB/HTTP/NVML/历史重算)。今日用量取「已提交统计快照」缓存——提交侧
// (usageevent)直接采纳事件 today(与权威 DB 同口径),跨天/失效时由 Get
// 惰性刷新;缓存不可得时回退 hub 快照的 today(同为内存缓存)。引擎离线/
// 字段缺失由托盘包按离线文案处理。
func (d *Desktop) updateTooltip() {
	d.mu.Lock()
	t := d.tray
	d.mu.Unlock()
	if t == nil {
		return
	}
	snap := d.hub.Snapshot()
	todayTokens := snap.Today.TotalTokens
	if d.todayCache != nil {
		if stats, ok := d.todayCache.Get(time.Now()); ok {
			todayTokens = stats.TotalTokens
		}
	}
	data := tray.TooltipData{
		EngineOnline: snap.Engine.Online,
		TodayUsage:   todayTokens,
		DecodeTps:    snap.Live.DecodeTokS,
		PrefillTps:   snap.Live.PrefillTokS,
		SlotsTotal:   snap.Engine.BatchSlots,
	}
	if snap.Engine.Model != nil {
		data.ModelName = *snap.Engine.Model
	}
	if snap.Engine.Concurrency != nil {
		running := snap.Engine.Concurrency.Running
		data.Running = &running
	}
	t.SetTooltip(tray.FormatTooltip(data))
}

// emitWindowState 通知前端窗口可见状态(useDesktopWindow.ts 消费):
// payload "visible" | "hidden"。
// 调用方必须持有 mu(与守卫检查同一临界区)。
func (d *Desktop) emitWindowState(ctx context.Context, state string) {
	runtime.EventsEmit(ctx, "app:window-state", state)
}

// ---------------------------------------------------------------------------
// stack 侧接线:调试端点(GET/POST /api/v1/debug/window)

// debugWindowState 是调试端点 GET /api/v1/debug/window 的数据源。desktop
// 未就绪(HTTP 先于 Run 交接 desktop 启动)时按占位形状报告 unknown。
// Exiting 是瞬态(退出流程中),对调用方报告为 hidden。
func (st *stack) debugWindowState() (state string, minimized bool) {
	d := st.desktop.Load()
	if d == nil {
		return "unknown", false
	}
	s := "visible"
	if d.state.Load() != winVisible {
		s = "hidden"
	}
	return s, d.ws.IsMinimized()
}

// debugWindowControl 是调试端点 POST /api/v1/debug/window 的动作入口。
func (st *stack) debugWindowControl(action string) bool {
	d := st.desktop.Load()
	if d == nil {
		return false
	}
	return d.controlWindow(action)
}
