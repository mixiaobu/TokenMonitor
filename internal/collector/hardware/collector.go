// collector.go — HardwareCollector (freeze PHASE4 §3.3): the SOLE hardware
// source in REAL mode (§D2). An independent goroutine samples GPUs (NVML) and
// CPU/memory (gopsutil) on the hardware interval, keeps the bounded 1-hour
// history ring, and emits collector.Event{Type:"system"} snapshots to the hub.
//
// Engine-offline independence (§D12): NO Basalt dependency — the engine can be
// offline and hardware sampling continues. NVML unavailable (§D2/§D7): the GPU
// list is EMPTY + status.nvml_available=false; CPU/memory sampling is
// unaffected.
//
// Concurrency: one sampling goroutine (Start) plus ad-hoc Tick calls from
// Reinit and tests, serialized by tickMu. Readers (SystemStatus/SystemHistory/
// SSE) take mu only for pointer swaps — provider calls never hold the lock.
package hardware

import (
	"context"
	"errors"
	"log"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/model"
)

// HardwareCollector samples GPU/CPU/memory independently of the Basalt engine
// (freeze §3.3) and serves SystemStatus + SystemHistory to the hub.
type HardwareCollector struct {
	gpu GPUProvider
	sys SysProvider

	// intervals reads the live config each tick (§D8 hot swap: a changed
	// hardware interval applies from the NEXT tick — the goroutine is never
	// recreated and the history ring is never cleared).
	intervals func() (engineMS, hwMS int)
	// emit forwards snapshots to the hub (hub.PublishEvent).
	emit func(collector.Event)

	ring   *historyRing
	static *staticCache

	tickMu sync.Mutex // serializes Tick (run loop vs Reinit vs tests)

	mu          sync.Mutex
	status      *model.SystemStatus // latest snapshot; nil before the first sample
	nvmlInit    bool                // Init succeeded; a FAILED init is retried every tick (§D2/§D7)
	lastErr     string              // most recent subsystem error ("" = none)
	samples     int64               // successful samples since Start
	lastSample  int64               // unix ms of the most recent successful sample
	startedAt   int64               // unix ms of Start
	running     bool
	everStarted bool // Start was called at least once (Reinit guard: "never started" ≠ "stopped")
	cancel      context.CancelFunc
	done        chan struct{}
	stopping    bool

	// 异步 NVML 初始化(契约 v1.0.6 §4):Init 可能阻塞(驱动初始化/RM 客户端
	// 竞争;实测健康路径 ~50ms,病态路径曾观测 >10min 首采)。阻塞的 Init 若留
	// 在 Tick 关键路径上,CPU/内存采样与首帧发射会被一起拖住——因此 Init 跑在
	// 独立 goroutine,Tick 只读就绪标志(nvmlInit),永不等待。initRunning/
	// initDone 守护该 goroutine 的生命周期:Stop 有界 join(hwStopGrace),卡死
	// 时跳过 Shutdown(原生调用未返回不卸载 DLL,进程退出由 OS 回收)。
	// 全部字段由 mu 保护。
	initRunning  bool
	initDone     chan struct{}
	initErr      string          // 最近一次 Init 失败原因(未就绪时供 lastErr 展示)
	initAttempts int64           // Init 尝试次数(日志归因)
	initLoggedAt int64           // 上次失败日志时刻(unix ms,节流用)
	lastSlowLog  int64           // 上次慢 tick 日志时刻(unix ms,节流用)
	runCtx       context.Context // Start 的采样上下文(init goroutine 随其退出)
}

// hwStopGrace 是 Stop 等待采样/初始化 goroutine 退出的上界。健康路径两者都
// 在毫秒级退出;上界只为「原生调用卡死」兜底——超过即记录并跳过 NVML
// Shutdown(见 Stop)。与 shutdownStack 的 srv/prune 5s 上界同量级。
// var 而非 const:测试缩短上界验证有界行为(生产路径不修改)。
var hwStopGrace = 5 * time.Second

// NewHardwareCollector builds a collector from the two providers (GPUProvider
// + SysProvider). intervals is read every tick (§D8);
// emit receives one collector.Event{Type:"system"} per sample. Neither may be
// nil. Construction performs no I/O — call Start to begin sampling.
func NewHardwareCollector(gpu GPUProvider, sys SysProvider, intervals func() (engineMS, hwMS int), emit func(collector.Event)) *HardwareCollector {
	return &HardwareCollector{
		gpu:       gpu,
		sys:       sys,
		intervals: intervals,
		emit:      emit,
		ring:      newHistoryRing(),
		static:    newStaticCache(),
	}
}

// Start begins sampling on its own goroutine: one immediate sample, then a
// tick every hardware-interval ms. The interval is re-read EVERY tick (§D8) —
// changing it in settings hot-swaps the cadence without recreating this
// goroutine or clearing history. NVML Init runs OFF the tick path (async,
// contract v1.0.6 §4): a blocking Init delays only the GPU list, never
// CPU/memory sampling or the first emit. Idempotent; pair with Stop (no leak).
func (h *HardwareCollector) Start(ctx context.Context) {
	h.mu.Lock()
	if h.running {
		h.mu.Unlock()
		return
	}
	h.running = true
	h.everStarted = true
	h.startedAt = time.Now().UnixMilli()
	h.done = make(chan struct{})
	runCtx, cancel := context.WithCancel(ctx)
	h.cancel = cancel
	h.runCtx = runCtx
	h.mu.Unlock()

	go func() {
		defer close(h.done)
		// NVML init is not a one-shot sticky attempt: the async init goroutine
		// retries at the hardware interval until it succeeds, so a driver that
		// is merely "not ready YET" (service restarting, TCC mode settling
		// after boot, remote-desktop session hiccups) recovers AUTOMATICALLY
		// instead of requiring a manual Reinit. A successful init latches
		// (nvmlInit=true) so healthy systems pay exactly one Init, ever.
		h.startNVMLInit()
		firstTickStart := time.Now()
		h.Tick(time.Now()) // first sample immediately so the UI has data
		// 首采归因日志(契约 §4:>10min 首采必须事后可解释)。
		h.mu.Lock()
		latched := h.nvmlInit
		h.mu.Unlock()
		log.Printf("hardware: 首采完成，耗时 %s（NVML 就绪=%v）",
			time.Since(firstTickStart).Round(time.Millisecond), latched)
		interval := h.currentIntervalMS()
		ticker := time.NewTicker(time.Duration(interval) * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				// §D8: re-read the interval every tick; a change applies
				// from the next tick (no goroutine rebuild, no history clear).
				if next := h.currentIntervalMS(); next != interval {
					interval = next
					ticker.Reset(time.Duration(interval) * time.Millisecond)
				}
				h.Tick(time.Now())
			}
		}
	}()
}

// Stop ends the sampling goroutine and releases NVML (Shutdown is idempotent
// per the provider contract). Idempotent and safe before Start. Waits for the
// goroutine to exit so teardown never leaks (freeze §3.3 app-wiring note).
//
// 有界 join(契约 v1.0.6 §4):原生调用卡死时采样/初始化 goroutine 永不退出,
// 无界等待会把进程退出一起拖死。超过 hwStopGrace 即记录并跳过 gpu.Shutdown
// ——卡死的调用可能正持有生命周期互斥锁,nvmlShutdown 只会排在它后面;DLL
// 无论如何保持映射(「NVML 未返回禁止卸载 DLL」),被遗弃的 goroutine 在 NVML
// 返回时自行收尾,进程退出由 OS 回收。
func (h *HardwareCollector) Stop() {
	h.mu.Lock()
	if !h.running || h.stopping {
		h.mu.Unlock()
		return
	}
	h.stopping = true
	cancel := h.cancel
	done := h.done
	initDone := h.initDone
	h.mu.Unlock()

	cancel()
	samplerStuck := !joinBounded(done, hwStopGrace)
	initStuck := initDone != nil && !joinBounded(initDone, hwStopGrace)
	if samplerStuck || initStuck {
		log.Printf("hardware: Stop 有界等待 %s 超时(sampler_stuck=%v init_stuck=%v),跳过 NVML Shutdown(原生调用未返回,DLL 保持映射)",
			hwStopGrace, samplerStuck, initStuck)
	}

	h.mu.Lock()
	h.running = false
	h.stopping = false
	h.mu.Unlock()

	// Drain any in-flight Reinit BEFORE releasing NVML (0xc0000005 deep
	// dive). <-done above only joins the sampling goroutine; Reinit runs on
	// the CALLER's goroutine (REST handler via hub.ReinitHardware) and holds
	// tickMu across its Shutdown→Init→sample sequence. Taking tickMu here
	// guarantees (a) an already-running Reinit finishes completely first and
	// (b) no native call is in flight when gpu.Shutdown() runs. A Reinit
	// starting afterwards sees running==false and no-ops (see Reinit), so
	// the lifecycle reference can never be re-acquired behind Stop's back.
	h.tickMu.Lock()
	defer h.tickMu.Unlock()

	if !samplerStuck && !initStuck {
		_ = h.gpu.Shutdown()
	}

	// Lifecycle: Shutdown releases NVML → the init latch must
	// drop, or a later Start would sample against a shut-down provider
	// (nvmlInit==true would skip retryNVMLInitLocked and every GPU call would
	// fail with ErrUninitialized until a manual Reinit). With the latch down,
	// the next Start's first tick re-Inits automatically.
	h.mu.Lock()
	h.nvmlInit = false
	h.initRunning = false
	h.mu.Unlock()
}

// Tick performs ONE sample cycle: enumerate + sample GPUs, sample CPU/memory,
// append history points, update the snapshot and emit it (freeze §3.3). The
// run loop, Reinit and tests all call through here; tickMu serializes them.
func (h *HardwareCollector) Tick(now time.Time) {
	h.tickMu.Lock()
	defer h.tickMu.Unlock()
	h.tickLocked(now)
}

// tickLocked is the Tick body; callers must hold tickMu. Reinit calls it while
// already holding the lock so re-enumeration stays atomic with the sample
// (sync.Mutex is NOT reentrant — never call Tick from a tickMu holder).
func (h *HardwareCollector) tickLocked(now time.Time) {
	tsMS := now.UnixMilli()

	var lastErr string

	// retry a FAILED NVML init every tick (§D2/§D7). Once
	// init succeeds the flag latches and this is a single atomic bool read —
	// the hot path stays allocation- and syscall-free.
	// The failure text also becomes this tick's LastError (first-wins,
	// noteErr) so the UI can show WHY no GPUs while NVMLAvailable=false.
	if initErr := h.retryNVMLInitLocked(); initErr != nil {
		noteErr(&lastErr, "gpu: init: "+initErr.Error())
	}

	gpus := h.sampleGPUs(&lastErr)
	cpuSt, cpuOK := h.sampleCPU(&lastErr)
	memSt, memOK := h.sampleMem(&lastErr)

	// Swap is sampled every tick (§3.3) but SystemStatus has no swap field
	// (model frozen, freeze §D3); its errors still surface via lastErr.
	if _, _, err := h.sys.SwapInfo(); err != nil {
		noteErr(&lastErr, "swap: "+err.Error())
	}

	// History ring (§D9): one point per (series, metric); nil values are gap
	// markers, never 0-filled (§D6).
	h.appendHistory(gpus, &cpuSt, &memSt, tsMS)

	// Successful sample = at least one subsystem produced data (§D7: the
	// subsystems are independent; a GPU-only failure still counts).
	sampleOK := len(gpus) > 0 || cpuOK || memOK

	h.mu.Lock()
	h.status = &model.SystemStatus{
		GPUs:        gpus,
		CPU:         cpuSt,
		Mem:         memSt,
		CollectedAt: tsMS,
		Status: &model.HardwareStatusInfo{
			NVMLAvailable: h.nvmlInit,
			CPUOK:         cpuOK,
			MemOK:         memOK,
			LastError:     errPtr(lastErr),
			IntervalMS:    h.currentIntervalMS(),
			StartedAt:     h.startedAt,
			LastSampleAt:  h.lastSample,
			Samples:       h.samples,
		},
	}
	if sampleOK {
		h.samples++
		h.lastSample = tsMS
		h.status.Status.LastSampleAt = h.lastSample
		h.status.Status.Samples = h.samples
	}
	if lastErr != "" {
		h.lastErr = lastErr
	}
	snapshot := h.status
	h.mu.Unlock()

	if h.emit != nil {
		h.emit(collector.Event{Type: "system", Data: *snapshot})
	}
}

// SystemStatus returns the latest snapshot (never nil). Before the first
// sample it reports an honest zero state: empty GPU list + a Status block with
// the current interval (freeze §3.3: "no samples → CPU/Mem null, GPUs may be
// empty"). Callers must treat the result as read-only.
func (h *HardwareCollector) SystemStatus() *model.SystemStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.status != nil {
		return h.status
	}
	return &model.SystemStatus{
		GPUs: []model.GPUStatus{},
		Status: &model.HardwareStatusInfo{
			NVMLAvailable: h.nvmlInit,
			IntervalMS:    h.currentIntervalMS(),
			StartedAt:     h.startedAt,
		},
	}
}

// SystemHistory returns the downsampled (≤600 points, peaks preserved, §D9)
// series for metric within window ending now.
//
// GPU metrics resolve gpuIdx through the CURRENT enumeration (§D4): the index
// maps to the GPU's UUID at query time, so a disappeared GPU's old points
// simply expire from the ring after 1h and are never re-indexed. A GPU with no
// UUID yet (StaticInfo failed) is unaddressable → nil. cpu/mem ignore gpuIdx.
func (h *HardwareCollector) SystemHistory(metric string, window time.Duration, gpuIdx int) []model.HistPoint {
	if window <= 0 || !IsValidMetric(metric) {
		return nil
	}
	key := ""
	switch metric {
	case MetricGPUUtil, MetricGPUMem, MetricGPUTemp:
		h.mu.Lock()
		inited := h.nvmlInit
		h.mu.Unlock()
		if !inited {
			return nil
		}
		n, err := h.gpu.DeviceCount()
		if err != nil || gpuIdx < 0 || gpuIdx >= n {
			return nil // §D4: not (any longer) enumerated → no addressable series
		}
		di, ok := h.static.gpu(gpuIdx)
		if !ok || di.UUID == nil {
			return nil // no stable identity yet → nothing to key history on
		}
		key = gpuKey(*di.UUID, metric)
	case MetricCPU:
		key = sysKey(MetricCPU, metric)
	case MetricMem:
		key = sysKey("mem", metric)
	default:
		return nil
	}
	return h.ring.Query(key, window, time.Now())
}

// retryNVMLInitLocked guarantees an NVML Init attempt is IN FLIGHT when the
// previous one failed, without ever blocking on the native call. Callers must
// hold tickMu. When no init goroutine is running it starts one (async,
// contract v1.0.6 §4) and returns the most recent failure text (nil = latched
// or attempt in flight with no failure yet). The goroutine retries at the
// hardware interval until success or ctx cancel — a driver that is "not ready
// YET" recovers AUTOMATICALLY; a latched success makes this a lock+bool check
// (the steady-state tick never calls into the provider).
func (h *HardwareCollector) retryNVMLInitLocked() error {
	h.mu.Lock()
	if h.nvmlInit {
		h.mu.Unlock()
		return nil
	}
	if !h.initRunning {
		h.initRunning = true
		h.initDone = make(chan struct{})
		go h.runNVMLInit()
	}
	errText := h.initErr
	h.mu.Unlock()
	if errText == "" {
		return nil
	}
	return errors.New(errText)
}

// startNVMLInit launches the async init goroutine when none is running and
// NVML is not latched. Called by Start (before the first Tick) and by Reinit
// when its synchronous Init attempt failed (keep auto-recovery alive).
func (h *HardwareCollector) startNVMLInit() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.nvmlInit || h.initRunning {
		return
	}
	h.initRunning = true
	h.initDone = make(chan struct{})
	go h.runNVMLInit()
}

// runNVMLInit is the async Init owner (contract v1.0.6 §4): calls gpu.Init()
// at the hardware interval until it succeeds (latch nvmlInit, clear the stored
// init error) or the collector context is cancelled. Emits attribution logs:
// the first failure immediately, later failures throttled to one per minute,
// and the success with its duration — a >10min first sample must be explainable
// from the log after the fact (which phase blocked, for how long).
func (h *HardwareCollector) runNVMLInit() {
	defer func() {
		h.mu.Lock()
		h.initRunning = false
		h.mu.Unlock()
		close(h.initDone)
	}()
	ctx := h.runCtxLocked()
	start := time.Now()
	for attempt := int64(1); ; attempt++ {
		h.mu.Lock()
		h.initAttempts = attempt
		h.mu.Unlock()

		err := h.gpu.Init()
		if err == nil {
			h.mu.Lock()
			h.nvmlInit = true
			// Clear the stored error only if it still describes the (old) init
			// failure — a later subsystem error must survive the recovery.
			if h.lastErr != "" && strings.Contains(h.lastErr, "gpu: init") {
				h.lastErr = ""
			}
			h.initErr = ""
			h.mu.Unlock()
			log.Printf("hardware: NVML 初始化成功，耗时 %s（第 %d 次尝试）",
				time.Since(start).Round(time.Millisecond), attempt)
			return
		}

		msg := err.Error()
		h.mu.Lock()
		h.initErr = msg
		if h.lastErr == "" || strings.Contains(h.lastErr, "gpu: init") {
			h.lastErr = "gpu: init: " + msg
		}
		// 首次失败立即记录;后续失败每分钟最多一条(卡死复现时的归因证据,
		// 又不致每 2s 刷一条)。
		shouldLog := attempt == 1 || time.Now().UnixMilli()-h.initLoggedAt >= 60_000
		if shouldLog {
			h.initLoggedAt = time.Now().UnixMilli()
		}
		attempts := h.initAttempts
		h.mu.Unlock()
		if shouldLog {
			log.Printf("hardware: NVML 初始化失败(第 %d 次,已持续 %s): %s",
				attempts, time.Since(start).Round(time.Millisecond), msg)
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(h.currentIntervalMS()) * time.Millisecond):
		}
	}
}

// runCtxLocked returns the collector context for the init goroutine (nil-safe:
// a collector booted through Reinit without Start — test rigs — has no ctx and
// the goroutine then lives until it latches or the process exits).
func (h *HardwareCollector) runCtxLocked() context.Context {
	h.mu.Lock()
	ctx := h.runCtx
	h.mu.Unlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// joinBounded waits for ch to close up to grace. Returns true when the owner
// exited in time. NOT a "goroutine-simulated timeout": the owner keeps running
// and owns its cleanup; the wait only bounds the CALLER (contract v1.0.6 §4:
// 禁止无限 goroutine 模拟超时).
func joinBounded(ch chan struct{}, grace time.Duration) bool {
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-timer.C:
		return false
	}
}

// Reinit re-enumerates the GPUs (§D11): NVML Shutdown→Init, re-read static
// identity, KEEP the history ring (curves survive driver reloads), then take
// one immediate sample so the UI sees the fresh identity without waiting for
// the next tick. CPU identity is re-read too (kept on error). Safe to call
// while running; returns the Init error (nil = success).
func (h *HardwareCollector) Reinit() error {
	h.tickMu.Lock()
	defer h.tickMu.Unlock()

	// Lifecycle guard (0xc0000005 deep dive): a collector that was Start()ed
	// and then Stop()ed must NOT re-acquire the NVML lifecycle. Stop() has
	// already drained tickMu and released the reference; re-acquiring here
	// would pin the driver with a refcount nobody will ever release (app.go
	// discards the collector after Stop), leaving NVML initialized after
	// shutdown.
	h.mu.Lock()
	running := h.running
	everStarted := h.everStarted
	h.mu.Unlock()
	// everStarted distinguishes the two non-running cases: a collector that
	// was Start()ed and then Stop()ed must not re-acquire the lifecycle
	// (nothing will ever release that ref), while a never-started collector
	// (test rigs boot their provider through Reinit) may still Init.
	if !running && everStarted {
		return nil
	}

	_ = h.gpu.Shutdown()
	err := h.gpu.Init()

	h.mu.Lock()
	if err != nil {
		h.nvmlInit = false
		h.lastErr = "gpu: init: " + err.Error() // same prefix retryNVMLInitLocked stores
	} else {
		h.nvmlInit = true
		h.lastErr = ""
	}
	// Re-read running: Stop() may have set it false while this Reinit held
	// tickMu (Stop's <-done completed; it is now blocked on tickMu). The
	// immediate sample below is then skipped — Stop's Shutdown follows.
	running = h.running
	h.mu.Unlock()

	if err == nil {
		// Re-read static identity for the CURRENT device count (§3.3:
		// refreshed on Reinit). A failed StaticInfo leaves the entry with
		// nil fields; per-tick sampling still isolates it (§D7).
		if n, err := h.gpu.DeviceCount(); err == nil {
			infos := make([]DeviceInfo, 0, n)
			for i := 0; i < n; i++ {
				di, err := h.gpu.StaticInfo(i)
				if err != nil {
					di = DeviceInfo{Index: i}
				}
				infos = append(infos, di)
			}
			h.static.setGPU(infos)
		}
		if info, err := h.sys.CPUInfo(); err == nil {
			h.static.setCPU(info)
		}
	}

	if running {
		// Immediate sample so SystemStatus reflects the new identity now
		// (the run loop's next tick will refresh it again). tickLocked, not
		// Tick — tickMu is already held for the whole Reinit.
		h.tickLocked(time.Now())
	}
	return err
}

// currentIntervalMS reads the live hardware interval (§D8). Bad/missing config
// falls back to the freeze default (2000ms).
func (h *HardwareCollector) currentIntervalMS() int {
	if h.intervals == nil {
		return 2000
	}
	_, hwMS := h.intervals()
	if hwMS <= 0 {
		return 2000
	}
	return hwMS
}

// sampleGPUs enumerates + samples every GPU with per-device fault isolation
// (§D7): a Sample error nulls THAT GPU's dynamic fields + sets its Error; a
// StaticInfo error keeps the entry with nil identity fields. NVML not
// initialized → empty list (§D2). Records the first error into *lastErr.
func (h *HardwareCollector) sampleGPUs(lastErr *string) []model.GPUStatus {
	h.mu.Lock()
	inited := h.nvmlInit
	h.mu.Unlock()
	if !inited {
		return []model.GPUStatus{}
	}
	n, err := h.gpu.DeviceCount()
	if err != nil {
		noteErr(lastErr, "gpu: device count: "+err.Error())
		return []model.GPUStatus{}
	}
	// Static identity is cached at enumeration (§3.3): re-read only when the
	// count changed (driver reload / device add-remove). Per-tick StaticInfo
	// calls would be pure waste.
	if n != h.static.gpuLen() {
		infos := make([]DeviceInfo, 0, n)
		for i := 0; i < n; i++ {
			di, err := h.gpu.StaticInfo(i)
			if err != nil {
				di = DeviceInfo{Index: i} // entry kept, identity nil (§D7)
			}
			infos = append(infos, di)
		}
		h.static.setGPU(infos)
	}
	out := make([]model.GPUStatus, 0, n)
	for i := 0; i < n; i++ {
		di, _ := h.static.gpu(i)
		gs := model.GPUStatus{
			Index:         i,
			Name:          di.Name,
			UUID:          di.UUID,
			PciBusID:      di.PCIBusID,
			DriverVersion: di.DriverVersion,
			DriverMode:    di.DriverMode,
		}
		if di.Name == nil && di.UUID == nil {
			// StaticInfo failed for this device earlier (§D7): keep the entry,
			// dynamic fields below still fill if Sample works.
			noteErr(lastErr, "gpu "+strconv.Itoa(i)+": static identity unavailable")
		}
		s, err := h.gpu.Sample(i)
		if err != nil {
			// Per-GPU isolation (§D7): dynamic fields stay null, Error set.
			e := err.Error()
			gs.Error = &e
			noteErr(lastErr, "gpu "+strconv.Itoa(i)+": "+e)
			out = append(out, gs)
			continue
		}
		// GPUSample → GPUStatus (freeze §D5): PowerW is already watts (the
		// provider converts mW); byte counts → display MiB, one decimal.
		gs.Util = s.UtilPct
		gs.MemUtil = s.MemUtilPct
		gs.TempC = s.TempC
		gs.CoreClockMHZ = s.CoreClockMHZ
		gs.MemClockMHZ = s.MemClockMHZ
		gs.FanPercent = s.FanPct
		gs.PowerW = s.PowerW
		gs.PerfState = s.PerfState
		gs.MemTotalMB = toDisplayMB(s.MemTotalB)
		gs.MemUsedMB = toDisplayMB(s.MemUsedB)
		gs.MemFreeMB = toDisplayMB(s.MemFreeB)
		gs.MemPercent = capacityPct(s.MemUsedB, s.MemTotalB)
		out = append(out, gs)
	}
	return out
}

// sampleCPU samples CPU utilization + (cached) static identity. cpuOK reports
// whether a fresh CPUPercent reading exists (first call → nil, §D6). Returns
// the status block, the ok flag and a human-readable error ("" = none).
func (h *HardwareCollector) sampleCPU(lastErr *string) (model.CPUStatus, bool) {
	var st model.CPUStatus
	// Static identity: cached at first successful read (§3.3); on a failed
	// read fall back to the cache so the UI keeps showing the CPU model.
	info, err := h.sys.CPUInfo()
	if err == nil {
		h.static.setCPU(info)
		st.Name, st.Sockets, st.Cores, st.Threads = info.Name, info.Sockets, info.Cores, info.Threads
	} else {
		noteErr(lastErr, "cpu: info: "+err.Error())
		if cached, ok := h.static.cpuInfo(); ok {
			st.Name, st.Sockets, st.Cores, st.Threads = cached.Name, cached.Sockets, cached.Cores, cached.Threads
		}
	}
	pct, err := h.sys.CPUPercent()
	if err != nil {
		noteErr(lastErr, "cpu: percent: "+err.Error())
		return st, false
	}
	st.Percent = pct
	return st, pct != nil
}

// sampleMem samples physical memory. used = total − available is computed by
// the provider (§D5). memOK reports a fresh reading. Returns the status block,
// the ok flag and a human-readable error ("" = none).
func (h *HardwareCollector) sampleMem(lastErr *string) (model.MemStatus, bool) {
	var st model.MemStatus
	total, used, avail, err := h.sys.MemInfo()
	if err != nil {
		noteErr(lastErr, "mem: "+err.Error())
		return st, false
	}
	st.TotalMB = toDisplayMB(total)
	st.UsedMB = toDisplayMB(used)
	st.AvailableMB = toDisplayMB(avail)
	st.Percent = capacityPct(used, total)
	return st, true
}

// appendHistory records one point per series for this tick (§D9). GPU series
// are keyed by UUID (§D4); a GPU without a UUID is unaddressable (its dynamic
// fields still flow through SystemStatus/SSE for this tick). nil values become
// gap markers, never 0-filled (§D6).
func (h *HardwareCollector) appendHistory(gpus []model.GPUStatus, cpu *model.CPUStatus, mem *model.MemStatus, tsMS int64) {
	for i := range gpus {
		gs := &gpus[i]
		if gs.UUID == nil {
			continue
		}
		uuid := *gs.UUID
		h.ring.Append(gpuKey(uuid, MetricGPUUtil), tsMS, gs.Util)
		h.ring.Append(gpuKey(uuid, MetricGPUMem), tsMS, gs.MemPercent)
		h.ring.Append(gpuKey(uuid, MetricGPUTemp), tsMS, gs.TempC)
	}
	h.ring.Append(sysKey("cpu", MetricCPU), tsMS, cpu.Percent)
	h.ring.Append(sysKey("mem", MetricMem), tsMS, mem.Percent)
}

// gpuKey is the per-GPU series key: "gpu:<uuid>:<metric>" (freeze §D4 — UUID
// is the primary identity; display indexes never key storage).
func gpuKey(uuid, metric string) string { return "gpu:" + uuid + ":" + metric }

// sysKey is the system series key: "<owner>:<metric>" (owner = "cpu"/"mem").
func sysKey(owner, metric string) string { return owner + ":" + metric }

// toDisplayMB converts bytes to display MB (MiB) with one decimal — the shared
// convention with basalt/mapping.go (32 GiB → 32768 "MB"). nil stays nil.
func toDisplayMB(b *int64) *float64 {
	if b == nil {
		return nil
	}
	v := float64(*b) / (1024.0 * 1024.0)
	v = math.Round(v*10) / 10 // one decimal, same convention as basalt round1
	return &v
}

// capacityPct computes used/total×100 (freeze §D9 gpu_mem / mem semantics —
// CAPACITY, not bandwidth). nil when either side is missing or total ≤ 0.
func capacityPct(usedB, totalB *int64) *float64 {
	if usedB == nil || totalB == nil || *totalB <= 0 {
		return nil
	}
	v := float64(*usedB) / float64(*totalB) * 100
	return &v
}

// noteErr records the FIRST error of a tick (LastError is "most recent
// subsystem error" — first-wins keeps it stable within one tick).
func noteErr(dst *string, msg string) {
	if dst != nil && *dst == "" {
		*dst = msg
	}
}

// errPtr boxes a non-empty error string; "" → nil (JSON null, §D6).
func errPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
