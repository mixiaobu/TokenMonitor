// Package app wires the whole application together: config store, SQLite
// databases, mock collector, collector hub, SSE hub, the built-in HTTP
// service and the Wails desktop window (docs/architecture.md §4, §7).
//
// Desktop window strategy (architecture.md §2): the Wails assetserver is
// configured with ONLY a handler — an httputil.ReverseProxy that forwards
// every window request to the built-in HTTP service (127.0.0.1:<port>).
// That keeps desktop and browser on exactly the same code path, and because
// ReverseProxy streams (FlushInterval: -1) SSE events pass through without
// buffering. The assetserver itself never serves assets, so WebView2's
// wails.localhost origin is only ever a redirect target for navigation and
// a plain HTTP proxy endpoint for the page's fetch/EventSource traffic.
//
// Phase 5 (task 2/3): the wiring is split into buildStack/shutdownStack so
// the hot-reload stress tests can drive the REAL production stack on an
// isolated temp config+DB directory without opening a Wails window.
package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"

	"tokenmonitor/internal/api"
	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/collector/basalt"
	"tokenmonitor/internal/collector/basalt/metrics"
	"tokenmonitor/internal/collector/hardware"
	"tokenmonitor/internal/collector/mock"
	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/server"
	"tokenmonitor/internal/storage"
	"tokenmonitor/internal/usageevent"
)

// mockSeed makes the generated demo history deterministic per install (the
// database persists, so seeding happens exactly once — mock.Start's seeder
// is idempotent per day, so collector rebuilds never duplicate history).
const mockSeed int64 = 20260101

// Options configures Run / buildStack.
type Options struct {
	// Store is the loaded settings store (Load/Reset already done in main).
	// Its directory is ALSO the database directory (phase 5: tests point a
	// temp Store at a temp dir and the whole stack stays isolated from the
	// user's %APPDATA%\TokenMonitor).
	Store *config.Store
	// Listener is the pre-bound TCP listener for the built-in HTTP service
	// (the port probe happened in main.go; architecture.md §7).
	Listener net.Listener
	// StaticFS is the embedded frontend (frontend/dist).
	StaticFS fs.FS
	// OnDesktopReady, when set, is called from the Wails OnStartup hook after
	// the desktop controller (window state machine + tray + tooltip polling)
	// is wired. main.go uses it to hand the controller to the single-instance
	// activation watcher, which converges on Desktop.RestoreWindow (v1.0.4
	// §八 四路径收敛). Ignored by buildStack (no window there).
	OnDesktopReady func(d *Desktop)
	// OnWailsStartup, when set, is called from the Wails OnStartup hook with
	// the live app context. main.go uses it to start the single-instance
	// activation watcher only once the window runtime is ready (phase 5
	// task 3). Ignored by buildStack (no window there).
	OnWailsStartup func(ctx context.Context)
	// DemoDB opts the stack into the demo (mock) database: buildStack then
	// opens mock.db next to the config and a demo_mode patch can swap the
	// collector to the mock generator. Tests and the responsive server set
	// it; the regular desktop path does not — mock.db is never created there.
	DemoDB bool
}

// stack is the fully wired application WITHOUT the desktop window: every
// long-lived resource Run owns, plus the teardown that releases it.
type stack struct {
	store *config.Store
	// mockDB 仅 Options.DemoDB 置位时打开(测试/响应式服务器);正式路径为
	// nil——shutdownStack/prune/newCollector 均已按 nil 安全处理。
	mockDB    *storage.DB
	monitorDB *storage.DB
	hub       *collector.CollectorHub
	// todayCache 是「已提交统计快照」共享缓存(契约 §6:托盘零 DB)。
	// 更新触发:usageevent 提交路径(采纳事件 today)/跨天惰性刷新/
	// Collector 热重建与保留期清理(Invalidate)/启动种子。Run 交给 Desktop。
	todayCache *collector.TodayCache
	sse        *server.SSEHub
	srv        *server.Server
	// proxyTarget is the current desktop-proxy upstream. It is an atomic
	// pointer because a hot re-listen (server.Relisten) swaps the listening
	// port under a running ReverseProxy: the OnRelisten hook stores a fresh
	// *url.URL and every in-flight/subsequent request picks it up on its
	// next Rewrite. The pointed-to values are never mutated in place.
	proxyTarget atomic.Pointer[url.URL]
	cancel      context.CancelFunc
	// pruneDone is closed when the retention-pruning goroutine exits. It is
	// nil until buildStack spawns that goroutine; shutdownStack JOINS it
	// before closing the databases so an in-flight Prune can never race
	// sql.DB.Close ("sql: database is closed").
	pruneDone chan struct{}
	// desktop 是 v1.0.4 窗口状态机+托盘协调器。buildStack 先于 Run 启动
	// HTTP(调试端点立即可达),而 desktop 在 Run 里才创建——用原子指针交接,
	// 未就绪时调试端点按占位形状响应(unknown/false),无竞态。
	desktop atomic.Pointer[Desktop]

	hwMu sync.Mutex // guards hw (reloadCollector vs shutdown vs reinit races)
	hw   *hardware.HardwareCollector
	// stopHardware tears the hardware collector down (goroutine + NVML
	// release). Assigned by buildStack; shutdownStack calls it so the
	// failure path and the normal path share ONE teardown.
	stopHardware func()
}

// hardwareRunning reports whether the Phase 4 hardware collector is
// registered (real mode only; false in demo — tests assert on it).
func (st *stack) hardwareRunning() bool {
	st.hwMu.Lock()
	defer st.hwMu.Unlock()
	return st.hw != nil
}

// Run starts everything and blocks until the desktop window closes (or the
// Wails runtime fails). On return all resources are released: collection
// loop stopped, SSE hub and HTTP server shut down, databases closed, port
// freed (architecture.md §7 graceful shutdown).
func Run(opts Options) error {
	st, err := buildStack(opts)
	if err != nil {
		return err
	}
	defer shutdownStack(st)

	// §11 窗口尺寸/位置记忆:状态文件与数据库同目录(Store.Dir),隔离测试
	// 指向临时目录时窗口状态同样隔离。Restore/Start 在 OnStartup(窗口已
	// 创建)执行,Shutdown 在 OnBeforeClose 同步落盘;隐藏收托后恢复显示
	// 时 Resume 重启轮询(v1.0.4 窗口状态机)。
	wsSession := newWindowSession(opts.Store.Dir())

	// v1.0.4 窗口状态机 + 托盘 + tooltip 轮询(实现见 desktop_window.go)。
	// 交接给 stack.desktop:调试端点(GET/POST /api/v1/debug/window)经此读取。
	// todayCache(契约 §6)交给托盘:tooltip 今日用量零 DB 读取。
	desktop := newDesktop(opts.Store, st.hub, wsSession, st.todayCache)
	st.desktop.Store(desktop)

	err = wails.Run(&options.App{
		Title:     "TokenMonitor",
		Width:     1280,
		Height:    860,
		MinWidth:  960,
		MinHeight: 640,
		// 静默启动(任务书 §五):窗口创建即隐藏,无首帧闪烁;托盘创建失败
		// 时 desktop.Start 回退 WindowShow(§七)。
		StartHidden: desktop.StartHidden(),
		OnStartup: func(ctx context.Context) {
			// 先恢复上次的尺寸/位置(含显示器修正,不恢复最小化),再启动
			// 防抖落盘的轮询;然后接线托盘/静默启动/tooltip 轮询;原有启动
			// 钩子最后执行(单实例激活 watcher 需要 desktop 控制器就绪)。
			wsSession.Restore()
			wsSession.Start()
			desktop.Start(ctx)
			if opts.OnDesktopReady != nil {
				opts.OnDesktopReady(desktop)
			}
			if opts.OnWailsStartup != nil {
				opts.OnWailsStartup(ctx)
			}
		},
		// 唯一退出拦截点(任务书 §八):关闭收托判定命中 → 落盘几何 + 隐藏
		// + return true 阻止关闭(后台全继续);否则落盘 + return false 放行
		// 完整退出(托盘 Exit / 关闭收托关闭 / 托盘不可用)。
		OnBeforeClose: desktop.OnBeforeClose,
		AssetServer: &assetserver.Options{
			// Assets intentionally nil: every request goes to Handler (the
			// reverse proxy). Validate() passes because Handler is set.
			Handler: st.proxyHandler(),
		},
	})

	// 完整退出(wails.Run 已返回):先释放托盘/tooltip 轮询,defer 的
	// shutdownStack 再释放采集/HTTP/数据库(幂等,无重复 Shutdown)。
	desktop.shutdown()
	return err
}

// buildStack wires the complete application graph EXCEPT the Wails window:
// databases → collectors → hub → SSE → HTTP server → prune loop → desktop
// proxy. It is the production wiring used by Run, and (phase 5 task 2) the
// isolated entry point for the hot-reload stress tests: point Options.Store
// at a temp dir and nothing outside that dir is touched.
//
// On any failure the partially built stack is torn down before returning
// (shutdownStack is nil-safe and idempotent).
//
// PRECONDITION: opts.Store must already be Loaded (main.go loads it before
// Run; an unloaded store would hand the stack zero-valued settings).
func buildStack(opts Options) (st *stack, err error) {
	st = &stack{store: opts.Store}
	// Any failure path below unwinds through the SAME ordered teardown as a
	// normal shutdown (cancel → hub.Stop → hardware → HTTP → DBs); every
	// step is a no-op on resources not built yet.
	defer func() {
		if err != nil {
			shutdownStack(st)
		}
	}()

	settings := opts.Store.Get()
	dataDir := opts.Store.Dir()

	// Databases: monitor.db (real Basalt history) always; mock.db (demo data)
	// ONLY when DemoDB is set (tests / responsive server) — the regular desktop
	// path never creates it, and an existing mock.db from an older version is
	// left on disk untouched (no migration into monitor.db). The two files are
	// strictly separate (architecture.md §5) and live NEXT TO the config
	// (Store.Dir), so an isolated Store means isolated databases.
	var mockDB *storage.DB
	if opts.DemoDB {
		mockDB, err = storage.Open(filepath.Join(dataDir, "mock.db"))
		if err != nil {
			return nil, fmt.Errorf("打开演示数据库失败 (%s): %w", filepath.Join(dataDir, "mock.db"), err)
		}
		st.mockDB = mockDB
	}
	monitorDB, err := storage.Open(filepath.Join(dataDir, "monitor.db"))
	if err != nil {
		return nil, fmt.Errorf("打开正式数据库失败 (%s): %w", filepath.Join(dataDir, "monitor.db"), err)
	}
	st.monitorDB = monitorDB

	// 用量事件发布器：统计事务成功提交后发布 usage_updated（契约 §2）。
	// 同一实例服务 Basalt 采集器（通道A/B 提交点）与清理 API（提交后），
	// SSE hub 是唯一监听者。
	usageNotifier := usageevent.NewNotifier()

	// 采集器选择 + 热重建：数据源跟随 demo_mode——demo 用 mock 生成器
	// （不发布 usage_updated），真实模式用 Basalt 适配器（monitor.db 存
	// 请求历史）。数据源或引擎连接变化时重建；每次重建得到全新的
	// metrics.Engine（引擎身份随连接重置）。
	newCollector := func(s model.Settings) collector.Collector {
		// Demo 分支要求演示库存在(Options.DemoDB);正式路径 DemoMode 恒
		// false 且 mockDB 为 nil → 恒走 Basalt。测试/演示栈翻转 demo_mode
		// 时依旧在 mock 与 Basalt 之间切换。
		if s.DemoMode && mockDB != nil {
			return mock.New(mockDB, mockSeed)
		}
		col := basalt.New(monitorDB, metrics.NewEngine(), basalt.Options{
			BaseURL:         s.Engine.BaseURL,
			APIKey:          opts.Store.APIKey(),
			SlotsIntervalMS: s.Collection.SlotsIntervalMS,
		})
		// 每次重建都重新接线：新采集器实例继续发布 usage_updated。
		col.SetUsageNotifier(usageNotifier)
		return col
	}
	col := newCollector(settings)
	hub := collector.NewCollectorHub(col)
	st.hub = hub

	// 今日统计快照缓存(契约 §6):权威口径 = hub.Today()(采集器 aggregateToday,
	// 与 REST/SSE 同一计算源);读取路径(托盘)零 DB。提交侧经 usageevent sink
	// 直接采纳事件 today(同源同口径,零额外 DB 读)。
	todayCache := collector.NewTodayCache(func(time.Time) model.TodayStats {
		return hub.Today()
	})
	st.todayCache = todayCache
	usageNotifier.SetTodaySink(func(stats model.TodayStats) {
		todayCache.Set(stats, time.Now())
	})

	// App context — hoisted above the hardware wiring so the hardware
	// collector can start at wiring time. Shutdown order is unchanged:
	// cancel() → hub.Stop() → stopHardware() → srv.Shutdown → DB closes.
	ctx, cancel := context.WithCancel(context.Background())
	st.cancel = cancel

	// Interval provider polled every loop iteration → settings changes
	// (collection.*) apply without restarting collection (hot update). Uses
	// the cheap CollectionIntervals() read, NOT Get(): Get() recomputes the
	// network fields (OS adapter enumeration — a slow Windows syscall) on
	// every call, and this callback runs under the collector mutex on every
	// poll tick. The hardware collector reads the SAME provider every tick
	// (§D8 hot swap).
	intervals := func() (int, int) {
		return opts.Store.CollectionIntervals()
	}

	// Phase 4 hardware collector (freeze §3.3): REAL mode ONLY (§D2/§D3).
	// Demo mode leaves hw nil — the mock collector supplies hardware. 正式路径
	// DemoMode 恒 false,自然恒走真实分支。The collector is independent of
	// the Basalt engine (§D12): its own goroutine
	// samples GPU/CPU/memory on the hardware interval and emits "system"
	// snapshots through hub.PublishEvent; while hw is registered the hub
	// filters the Basalt collector's "system" events (§D10 single emitter).
	ensureHardware := func(s model.Settings) {
		st.hwMu.Lock()
		defer st.hwMu.Unlock()
		if s.DemoMode {
			if st.hw != nil {
				st.hw.Stop() // stops the goroutine + NVML Shutdown (idempotent)
				st.hw = nil
				hub.SetHardwareProvider(nil)
			}
			return
		}
		if st.hw == nil {
			st.hw = hardware.NewHardwareCollector(
				hardware.NewNVMLProvider(), // Agent A: real NVML GPU provider
				hardware.NewSysProvider(),  // Agent B: gopsutil CPU/memory
				intervals,                  // §D8: re-read every tick
				hub.PublishEvent,           // §D10: system events → hub → SSE
			)
			// Register BEFORE Start: the hub's tick loop must filter Basalt
			// "system" events from the very first tick (no double-emit window).
			hub.SetHardwareProvider(st.hw)
			st.hw.Start(ctx)
		}
	}
	stopHardware := func() {
		st.hwMu.Lock()
		defer st.hwMu.Unlock()
		if st.hw != nil {
			st.hw.Stop()
			st.hw = nil
			hub.SetHardwareProvider(nil)
		}
	}
	st.stopHardware = stopHardware
	// Initial wiring for the startup mode (demo → no-op, real → create+start).
	ensureHardware(settings)
	reloadCollector := func() {
		s := opts.Store.Get()
		// Hardware lifecycle FIRST: demo→real registers the provider before the
		// new Basalt collector ticks (no unfiltered system window); real→demo
		// stops+deregisters before the mock takes over. Stop() on teardown
		// guarantees no goroutine/NVML leak across toggles.
		ensureHardware(s)
		hub.SetCollector(newCollector(s))
		// 采集器热重建(契约 §6 触发点):今日统计的权威口径随数据源变化,
		// 失效快照缓存,下一次读取惰性按新采集器刷新。
		todayCache.Invalidate()
	}

	// SSE hub: hello/snapshot on connect, 15s ping, throttled collector
	// events (contract §2)。demoMode 参数保持廉价读语义:正式路径恒 false,
	// 仅测试/演示栈(DemoDB)翻转 demo_mode 时才为 true。
	//
	// `today` is DB-backed (monitor.db / mock.db — the single source of truth
	// for daily usage) and is always read live here: the hub's snapshot cache
	// is only refreshed on collector tick events, so after a collector reload
	// (SetCollector) with an offline engine the cache can hold a zeroed
	// Snapshot{} indefinitely, which would serve `today: 0` to every SSE
	// client even though the DB still holds the real daily totals. Overlaying
	// the live DB value makes the snapshot correct in every mode and state.
	sseHub := server.NewSSEHub(intervals, opts.Store.DemoMode, func() any {
		snap := hub.Snapshot()
		snap.Today = hub.Today()
		// §D10: overlay the LIVE hardware snapshot — the hub cache refreshes
		// only on collector ticks, and in real mode Basalt's system events are
		// filtered, so without this a snapshot frame could serve a stale or
		// zeroed System block. Same live-overlay pattern as `today` above.
		snap.System = hub.SystemStatus()
		return snap
	})
	hub.AddListener(sseHub)
	// 用量事件发布器接线：SSE hub 为唯一监听者；hello 帧携带当前 revision
	// 作为客户端基线（服务重启 revision 归 1 时，客户端基线随 hello 重置）。
	usageNotifier.SetListener(sseHub)
	sseHub.SetUsageRevisionProvider(usageNotifier.CurrentRevision)
	// hello 帧携带请求采集间隔(契约 v1.0.5 §5):前端 requests 新鲜度按它判定。
	// Get() 为廉价读(网络字段是快照,不重算枚举);hello 每连接一次,可接受。
	sseHub.SetSlotsIntervalProvider(func() int {
		return opts.Store.Get().Collection.SlotsIntervalMS
	})
	st.sse = sseHub

	// Desktop-proxy target: the Wails window reverse-proxies to the built-in
	// service on LOOPBACK whatever the configured bind address is. Phase 5
	// task 4: the target is an atomic pointer the server's OnRelisten hook
	// repoints after a hot port/bind change — without it the desktop window
	// would keep proxying to a dead port until restart.
	target, err := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", settings.Network.Port))
	if err != nil {
		return nil, fmt.Errorf("解析内置服务地址失败: %w", err)
	}
	st.proxyTarget.Store(target)

	srv, err := server.New(server.Options{
		Addr:     net.JoinHostPort(settings.Network.BindAddress, strconv.Itoa(settings.Network.Port)),
		Listener: opts.Listener,
		StaticFS: opts.StaticFS,
		API: api.Deps{
			Cfg: opts.Store,
			// DB(mock.db)仅 DemoDB 栈非 nil;正式路径为 nil,DemoMode 恒
			// false → handlers 的 activeDB 恒走 RealDB(monitor.db)。
			DB:              mockDB,
			RealDB:          monitorDB,
			Hub:             hub,
			SSE:             sseHub,
			ReloadCollector: reloadCollector,
			// 清理发布点：POST /api/v1/usage/cleanup 提交成功后经此发布 usage_updated。
			UsageNotifier: usageNotifier,
		},
		SSE: sseHub,
		// v1.0.4 运行时调试端点(Agent E):窗口状态/控制注入桌面状态机;
		// desktop 未就绪时按占位形状响应(见 stack.desktop 注释)。
		WindowState:   st.debugWindowState,
		WindowControl: st.debugWindowControl,
		// Phase 5 task 4 (Agent C's Server.Relisten): after the new listener
		// is live, repoint the desktop proxy at the new port. newAddr is
		// "host:port" of the ACTUAL listener; the window always proxies to
		// loopback, so only the port matters here.
		OnRelisten: func(newAddr string) {
			_, port, err := net.SplitHostPort(newAddr)
			if err != nil {
				log.Printf("重监听地址解析失败,桌面代理保持原目标: %v", err)
				return
			}
			u, err := url.Parse("http://127.0.0.1:" + port)
			if err != nil {
				log.Printf("桌面代理目标解析失败,保持原目标: %v", err)
				return
			}
			st.proxyTarget.Store(u)
			log.Printf("桌面代理目标已切换 → %s", u)
		},
	})
	if err != nil {
		return nil, fmt.Errorf("创建 HTTP 服务失败: %w", err)
	}
	st.srv = srv

	// Collection loop first (engine-interval ticks; hardware cadence inside
	// mock): seeding + RefreshDailyUsage complete before HTTP accepts readers,
	// so no request can ever observe a stale daily_usage row. The Phase 4
	// hardware collector (real mode) was already started by ensureHardware at
	// wiring time — it runs independently of this loop (§D12).
	hub.Start(ctx, intervals)

	// Seed the snapshot cache so REST/SSE readers have data before the first
	// collector tick lands. 同一份快照的 today 同步作为统计快照缓存的种子
	// (契约 §6 触发点:软件启动)——零额外 DB 读。
	seedSnap := col.Snapshot()
	hub.SetSnapshot(seedSnap)
	todayCache.Set(seedSnap.Today, time.Now())

	// HTTP service starts BEFORE the Wails window (architecture.md §7).
	go func() {
		if err := srv.ListenAndServe(); err != nil {
			// ErrServerClosed is the expected return of a graceful shutdown.
			if !errors.Is(err, http.ErrServerClosed) {
				log.Printf("HTTP 服务错误: %v", err)
			}
		}
	}()

	// Retention pruning: at startup + hourly, honoring current settings.
	// monitor.db is always pruned (real request_log/daily_usage rows);
	// mock.db only when DemoDB opened it (demo history).
	st.pruneDone = make(chan struct{})
	go func() {
		defer close(st.pruneDone)
		prune := func() {
			s := opts.Store.Get()
			if mockDB != nil {
				if err := mockDB.Prune(s.Collection.RequestRetentionDays, s.Collection.HistoryRetentionDays, time.Now()); err != nil {
					log.Printf("保留期清理失败 (mock.db): %v", err)
				}
			}
			if err := monitorDB.Prune(s.Collection.RequestRetentionDays, s.Collection.HistoryRetentionDays, time.Now()); err != nil {
				log.Printf("保留期清理失败 (monitor.db): %v", err)
			}
			// 保留期清理可能删除今日行(契约 §6 触发点:清理):失效统计快照
			// 缓存,下一次读取按权威口径刷新。
			todayCache.Invalidate()
		}
		prune()
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				prune()
			}
		}
	}()

	return st, nil
}

// proxyHandler builds the assetserver reverse proxy: every window request is
// forwarded to the CURRENT proxyTarget (atomic — follows hot re-listens).
// FlushInterval -1 keeps SSE streaming end-to-end.
func (st *stack) proxyHandler() *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			// Load() per request: a hot re-listen may have swapped the target
			// between two requests on the same keep-alive connection. The
			// pointed-to *url.URL is never mutated (SetURL clones internally).
			pr.SetURL(st.proxyTarget.Load())
			pr.SetXForwarded()
		},
		FlushInterval: -1,
	}
}

// shutdownStack releases every resource buildStack acquired, in the order
// architecture.md §7 requires: stop collection → stop the hardware collector
// (goroutine + NVML release) → stop SSE + HTTP (frees the port) → close the
// databases. Nil-safe and idempotent: buildStack's failure path calls it on
// a partially built stack, and Run's defer calls it after a normal exit.
func shutdownStack(st *stack) {
	if st.cancel != nil {
		st.cancel()
	}
	if st.hub != nil {
		st.hub.Stop()
	}
	if st.stopHardware != nil {
		st.stopHardware()
	}
	if st.srv != nil {
		shCtx, shCancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := st.srv.Shutdown(shCtx); err != nil {
			log.Printf("HTTP 停机异常: %v", err)
		}
		shCancel()
	}
	// Join the pruning goroutine BEFORE closing the databases (phase 5 task 3
	// / lead review): cancel() only stops FUTURE prunes — one already running
	// must finish first, or its SQL would hit a closed *sql.DB. Bounded wait:
	// a wedged Prune must not block shutdown forever.
	if st.pruneDone != nil {
		select {
		case <-st.pruneDone:
		case <-time.After(5 * time.Second):
			log.Printf("保留期清理 goroutine 5s 未退出,继续关闭数据库")
		}
	}
	if st.monitorDB != nil {
		if err := st.monitorDB.Close(); err != nil {
			log.Printf("关闭 monitor.db 异常: %v", err)
		}
		st.monitorDB = nil
	}
	if st.mockDB != nil {
		if err := st.mockDB.Close(); err != nil {
			log.Printf("关闭 mock.db 异常: %v", err)
		}
		st.mockDB = nil
	}
}
