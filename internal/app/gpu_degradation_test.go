package app

// gpu_degradation_test.go — 契约 v1.0.6 §4:GPU 不可用降级面。
//
// NVML 整体不可用(注入 Init 失败的提供者)时,真实栈(buildStack)的其余
// 表面必须全部正常:
//
//   - HTTP:GET /api/v1/system → 200,gpus 空、nvml_available=false、
//     last_error 携带 init 原因;CPU/内存字段在;
//   - SSE:hello/snapshot/system 事件照发,system 块 gpus 空但 CPU/内存有值;
//   - Basalt 采集:hub 循环存活(引擎状态端点照答),与硬件解耦;
//   - 已记录统计:usage/summary 走 DB 路径不受影响;todayCache 种子在;
//   - 托盘数据面:updateTooltip 无 panic、托盘文案非空(托盘不读 NVML;
//     完整托盘行为见 v105_tray_queries_test 与 tray 包测试——tray.New 是
//     进程级单例,本用例不创建真实托盘以免争抢);
//   - 失败 init 按硬件间隔自动重试(异步初始化 goroutine,契约 §4)。
//
// 窗口(Wails)不在此断言:窗口创建与硬件无关(buildStack 不建窗口),
// 窗口侧降级由「栈可构建 + HTTP/SSE 正常」间接覆盖。

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"tokenmonitor/internal/collector/hardware"
	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/tray"
)

// countingGPUProvider 包装 MockProvider 并计数 Init(断言自动重试)。
type countingGPUProvider struct {
	inner *hardware.MockProvider
	mu    sync.Mutex
	inits int
}

func (p *countingGPUProvider) Init() error {
	p.mu.Lock()
	p.inits++
	p.mu.Unlock()
	return p.inner.Init()
}
func (p *countingGPUProvider) Shutdown() error { return p.inner.Shutdown() }
func (p *countingGPUProvider) DeviceCount() (int, error) {
	return p.inner.DeviceCount()
}
func (p *countingGPUProvider) StaticInfo(idx int) (hardware.DeviceInfo, error) {
	return p.inner.StaticInfo(idx)
}
func (p *countingGPUProvider) Sample(idx int) (hardware.GPUSample, error) {
	return p.inner.Sample(idx)
}
func (p *countingGPUProvider) calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inits
}

// TestGPUUnavailableDegradationSurface 是契约 §4 降级面的栈级核验。
func TestGPUUnavailableDegradationSurface(t *testing.T) {
	dir := t.TempDir()
	store := config.NewStore(dir)
	if _, err := store.Load(); err != nil {
		t.Fatalf("load config: %v", err)
	}
	lis := netListenerForTest(t)
	addr := lis.Addr().String()
	prov := &countingGPUProvider{inner: hardware.NewMockProvider(hardware.MockBehavior{
		InitErr: errors.New("nvml: dll not found (injected)"),
	})}
	st, err := buildStack(Options{Store: store, Listener: lis, GPUProvider: prov})
	if err != nil {
		t.Fatalf("buildStack: %v", err)
	}
	t.Cleanup(func() { shutdownStack(st) })

	// 等「首帧 + init 失败落地 + CPU 第二个采样」三者齐备:
	//   - 首帧:tick 1 即发射(init 在飞,GPU 空);
	//   - init 失败文本:异步 goroutine 的首次失败写入 lastErr(tick 2 起可见);
	//   - CPU.Percent:§D6 首采样无前值 → nil,tick 2 起才有值。
	deadline := time.Now().Add(8 * time.Second)
	var sys *model.SystemStatus
	for {
		sys = st.hw.SystemStatus()
		if sys != nil && sys.Status != nil && sys.CollectedAt > 0 &&
			sys.Status.LastError != nil && sys.CPU.Percent != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("hardware snapshot never settled (lastErr=%v cpuPercent=%v)",
				sys.Status.LastError, sys.CPU.Percent)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// 1. HTTP /api/v1/system。
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/system", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	st.srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /system = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	var sysResp struct {
		System struct {
			GPUs []json.RawMessage `json:"gpus"`
			CPU  struct {
				Percent *float64 `json:"percent"`
			} `json:"cpu"`
			Mem struct {
				TotalMB *float64 `json:"total_mb"`
			} `json:"mem"`
			Status struct {
				NVMLAvailable bool    `json:"nvml_available"`
				CPUOK         bool    `json:"cpu_ok"`
				MemOK         bool    `json:"mem_ok"`
				LastError     *string `json:"last_error"`
			} `json:"status"`
		} `json:"system"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sysResp); err != nil {
		t.Fatalf("decode /system: %v", err)
	}
	if len(sysResp.System.GPUs) != 0 {
		t.Errorf("gpus = %d with NVML down, want 0", len(sysResp.System.GPUs))
	}
	if sysResp.System.Status.NVMLAvailable {
		t.Error("nvml_available = true with NVML down")
	}
	if !sysResp.System.Status.CPUOK || !sysResp.System.Status.MemOK {
		t.Errorf("cpu_ok/mem_ok = %v/%v, want true/true", sysResp.System.Status.CPUOK, sysResp.System.Status.MemOK)
	}
	if sysResp.System.CPU.Percent == nil || sysResp.System.Mem.TotalMB == nil {
		t.Errorf("cpu/mem starved: percent=%v total_mb=%v", sysResp.System.CPU.Percent, sysResp.System.Mem.TotalMB)
	}
	if sysResp.System.Status.LastError == nil ||
		!strings.Contains(*sysResp.System.Status.LastError, "gpu: init") {
		t.Errorf("last_error = %v, want the init failure text", sysResp.System.Status.LastError)
	}

	// 2. SSE:hello/snapshot/system 照发,system 帧 gpus 空 + CPU 有值。
	sseCtx, sseCancel := context.WithCancel(context.Background())
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet,
		"http://"+addr+"/api/v1/events", nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("SSE connect: %v", err)
	}
	defer sseResp.Body.Close()
	time.AfterFunc(6*time.Second, sseCancel) // 读够或超时即散
	kinds := map[string]bool{}
	curEvent := ""
	systemOK := false
	sc := bufio.NewScanner(sseResp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if name, ok := strings.CutPrefix(line, "event: "); ok {
			curEvent = strings.TrimSpace(name)
			kinds[curEvent] = true
			continue
		}
		if !strings.HasPrefix(line, "data: ") || curEvent != "system" {
			continue
		}
		var frame model.SystemStatus
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &frame); err != nil {
			continue
		}
		if len(frame.GPUs) == 0 && frame.CPU.Percent != nil && frame.Status != nil {
			systemOK = true
		}
		if kinds["hello"] && kinds["snapshot"] && kinds["system"] && systemOK {
			break
		}
	}
	for _, want := range []string{"hello", "snapshot", "system"} {
		if !kinds[want] {
			t.Errorf("SSE frame %q never arrived (kinds=%v)", want, kinds)
		}
	}
	if !systemOK {
		t.Error("SSE system frame with empty gpus + cpu value never arrived")
	}

	// 3. Basalt 采集/hub 存活。
	if !st.hub.Running() {
		t.Error("hub loop not running with NVML down (collection must be independent)")
	}
	engRec := httptest.NewRecorder()
	engReq := httptest.NewRequest(http.MethodGet, "/api/v1/engine/status", nil)
	engReq.RemoteAddr = "127.0.0.1:54321"
	st.srv.Handler().ServeHTTP(engRec, engReq)
	if engRec.Code != http.StatusOK {
		t.Errorf("GET /engine/status = %d with NVML down, want 200", engRec.Code)
	}

	// 4. 已记录统计 + todayCache 种子。
	sumRec := httptest.NewRecorder()
	sumReq := httptest.NewRequest(http.MethodGet, "/api/v1/usage/summary?range=today", nil)
	sumReq.RemoteAddr = "127.0.0.1:54321"
	st.srv.Handler().ServeHTTP(sumRec, sumReq)
	if sumRec.Code != http.StatusOK {
		t.Errorf("GET /usage/summary = %d with NVML down, want 200", sumRec.Code)
	}
	if _, ok := st.todayCache.Get(time.Now()); !ok {
		t.Error("todayCache not seeded with NVML down (recorded stats surface broken)")
	}

	// 5. 托盘数据面(不创建真实托盘:进程级单例留给 v105 用例)。
	d := newDesktop(store, st.hub, newWindowSession(dir), st.todayCache)
	d.updateTooltip() // tray==nil:必须无 panic(早退路径)
	snap := st.hub.Snapshot()
	todayTokens := snap.Today.TotalTokens
	if stats, ok := st.todayCache.Get(time.Now()); ok {
		todayTokens = stats.TotalTokens
	}
	data := tray.TooltipData{
		EngineOnline: snap.Engine.Online,
		TodayUsage:   todayTokens,
		DecodeTps:    snap.Live.DecodeTokS,
		PrefillTps:   snap.Live.PrefillTokS,
		SlotsTotal:   snap.Engine.BatchSlots,
	}
	if tip := tray.FormatTooltip(data); strings.TrimSpace(tip) == "" {
		t.Error("tray tooltip empty with NVML down (tray surface broken)")
	}

	// 6. 失败 init 自动重试(异步 goroutine,硬件间隔默认 2s)。
	before := prov.calls()
	time.Sleep(2500 * time.Millisecond)
	if after := prov.calls(); after <= before {
		t.Errorf("init calls %d → %d: failed init is not retried automatically", before, after)
	}
}
