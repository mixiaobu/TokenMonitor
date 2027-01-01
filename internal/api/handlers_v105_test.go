// handlers_v105_test.go — v1.0.5 契约 §7.3 API 层测试（Agent A）：
//
//   - 两来源一致性七场景（明细缺失/环形溢出/仅清理请求/明细过期/长期历史/
//     跨天请求/引擎重启 + 正常基线）：统一来源（通道A日行 Token +
//     usage_hourly 持久聚合平均生成速率）在各场景下给出正确值，request_log
//     聚合只影响单请求展示与兜底。
//   - 错误语义注入（DROP TABLE）：查询失败 ≠ 真实 0——aggregates_ok=false
//     与 零用量/无记录（键省略 + completeness）可区分；部分失败降级路径。
//   - DTO 标记向前兼容：健康响应省略 aggregates_ok（老客户端无感）。
//
// 全部使用 t.TempDir() 临时库，不触碰用户 %APPDATA%\TokenMonitor。
package api

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/collector/mock"
	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

// ---------------------------------------------------------------------------
// 测试环境：空库 + 未启动的 mock 采集器（不播种历史，写入完全受控）
// ---------------------------------------------------------------------------

type v105Env struct {
	mux *http.ServeMux
	cfg *config.Store
	db  *storage.DB
}

func v105NewEnv(t *testing.T) *v105Env {
	t.Helper()
	cfg := config.NewStore(t.TempDir())
	if _, err := cfg.Load(); err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	db, err := storage.Open(filepath.Join(t.TempDir(), "monitor.db"))
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	// mock 采集器不 Start：不播种、无后台 goroutine，DB 写入完全由测试控制。
	hub := collector.NewCollectorHub(mock.New(db, 42))
	h := New(Deps{Cfg: cfg, DB: db, Hub: hub})
	mux := http.NewServeMux()
	h.Register(mux)
	return &v105Env{mux: mux, cfg: cfg, db: db}
}

// v105SummaryResponse 是 usage/summary 的解码目标（含 v1.0.5 DTO 标记字段）。
type v105SummaryResponse struct {
	DemoMode     bool               `json:"demo_mode"`
	Summary      model.UsageSummary `json:"summary"`
	AggregatesOK *bool              `json:"aggregates_ok"`
}

func (e *v105Env) getSummary(t *testing.T, from, to string) v105SummaryResponse {
	t.Helper()
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet,
		"/api/v1/usage/summary?range=custom&from="+from+"&to="+to, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("summary(%s..%s) → %d (%s)", from, to, w.Code, w.Body.String())
	}
	var resp v105SummaryResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode summary: %v", err)
	}
	return resp
}

// v105GetRaw 返回原始 JSON 顶层映射（断言 omitempty 兼容性用）。
func (e *v105Env) v105GetRaw(t *testing.T, target string) map[string]any {
	t.Helper()
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s → %d (%s)", target, w.Code, w.Body.String())
	}
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode %s: %v", target, w.Body.String())
	}
	return m
}

// v105D1/D2 是固定测试日（2026-12-20/21，本地时区）。
const (
	v105D1 = "2026-12-20"
	v105D2 = "2026-12-21"
)

// v105At 返回 2026-12-20 起第 dayOffset 天的 hour:min 本地时刻（unix ms）。
func v105At(dayOffset, hour, min int) int64 {
	base := time.Date(2026, 12, 20, 0, 0, 0, 0, time.Local)
	return base.AddDate(0, 0, dayOffset).
		Add(time.Duration(hour)*time.Hour + time.Duration(min)*time.Minute).UnixMilli()
}

// v105ApplyA 是一个通道A采样便捷写入。
func v105ApplyA(t *testing.T, db *storage.DB, inst string, at int64, totals storage.ChannelATotals) storage.ChannelADeltaResult {
	t.Helper()
	res, err := db.ApplyChannelADelta(storage.ChannelASample{InstanceID: inst, At: at, Totals: totals})
	if err != nil {
		t.Fatalf("ApplyChannelADelta(%d): %v", at, err)
	}
	return res
}

// v105AssertSummary 断言 summary 的整数统计字段与平均生成速率（容差 0.051：
// 两侧均已 Round1，正常应精确相等，容差只防浮点表示误差）。
func v105AssertSummary(t *testing.T, s model.UsageSummary, total, in, out, cached, reqs int64, avg *float64) {
	t.Helper()
	if s.TotalTokens != total || s.InputTokens != in || s.OutputTokens != out ||
		s.CachedTokens != cached || s.RequestCount != reqs {
		t.Errorf("summary = (total %d, in %d, out %d, cached %d, reqs %d), want (%d, %d, %d, %d, %d)",
			s.TotalTokens, s.InputTokens, s.OutputTokens, s.CachedTokens, s.RequestCount,
			total, in, out, cached, reqs)
	}
	if avg == nil {
		if s.AvgDecodeTokS != nil {
			t.Errorf("AvgDecodeTokS = %v, want nil", *s.AvgDecodeTokS)
		}
		return
	}
	if s.AvgDecodeTokS == nil || math.Abs(*s.AvgDecodeTokS-*avg) > 0.051 {
		t.Errorf("AvgDecodeTokS = %v, want %v", s.AvgDecodeTokS, *avg)
	}
}

// v105Row 构造一条通道B明细行（decode 时间与给定毫秒一致：speed = out/(ms/1000)）。
func v105Row(id, inst string, startedAt int64, in, out, cached int64, decodeMS int64) storage.RequestLogRow {
	r := storage.RequestLogRow{
		ID: id, EngineInstanceID: inst, Model: "m",
		StartedAt: startedAt, Status: "completed",
		InputTokens: in, OutputTokens: out, CachedTokens: cached,
		TotalTokens: in + out, DurationMs: 1000,
	}
	if decodeMS > 0 && out > 0 {
		sp := float64(out) / (float64(decodeMS) / 1000)
		r.DecodeTokS = &sp
	}
	return r
}

// v105SeedDayA 写入「单日正常」通道A状态：首观测 + 两轮同日增量
// （每轮 Δreq5 Δin800 Δout200 Δcached300；decode Δ2000/Δ3000）。
// 返回后 daily_usage[D1] = req10 in1600 out400 cached600 total2000，
// Σdecode_ms = 5000 → 持久口径平均速度 = 400/5 = 80.0。
func v105SeedDayA(t *testing.T, db *storage.DB) {
	t.Helper()
	v105ApplyA(t, db, "inst-1", v105At(0, 10, 0), storage.ChannelATotals{
		Requests: 10, Prompt: 1000, Cached: 400, Written: 200, PromptMS: 1000, DecodeMS: 2000})
	v105ApplyA(t, db, "inst-1", v105At(0, 11, 0), storage.ChannelATotals{
		Requests: 15, Prompt: 1800, Cached: 700, Written: 400, PromptMS: 1500, DecodeMS: 4000})
	v105ApplyA(t, db, "inst-1", v105At(0, 12, 0), storage.ChannelATotals{
		Requests: 20, Prompt: 2600, Cached: 1000, Written: 600, PromptMS: 2000, DecodeMS: 7000})
}

// v105SeedDayBRows 返回与 v105SeedDayA 增量同质量的 4 条明细（D1 内）。
func v105SeedDayBRows() []storage.RequestLogRow {
	return []storage.RequestLogRow{
		v105Row("r1", "inst-1", v105At(0, 10, 30), 400, 100, 150, 1000),
		v105Row("r2", "inst-1", v105At(0, 10, 45), 400, 100, 150, 1000),
		v105Row("r3", "inst-1", v105At(0, 11, 30), 400, 100, 150, 1500),
		v105Row("r4", "inst-1", v105At(0, 11, 45), 400, 100, 150, 1500),
	}
}

// ---------------------------------------------------------------------------
// 七场景两来源一致性（+ 正常基线）
// ---------------------------------------------------------------------------

// TestV105TwoSourceConsistency 钉住契约 §7.3 必测场景：同范围下统一来源
// （通道A Token + usage_hourly 持久聚合平均速度）的正确性，以及 request_log
// 聚合的角色边界（单请求展示/兜底，不再是平均速度的权威来源）。
func TestV105TwoSourceConsistency(t *testing.T) {
	// ---- S0 正常基线：两来源同批写入、数值同源 → 两口径一致 ----
	t.Run("正常基线两口径一致", func(t *testing.T) {
		e := v105NewEnv(t)
		v105SeedDayA(t, e.db)
		if _, err := e.db.UpsertRequestLog(v105SeedDayBRows()); err != nil {
			t.Fatalf("UpsertRequestLog: %v", err)
		}
		resp := e.getSummary(t, v105D1, v105D1)
		avg80 := 80.0
		v105AssertSummary(t, resp.Summary, 2000, 1600, 400, 600, 10, &avg80)
		if resp.Summary.Completeness != "complete" {
			t.Errorf("completeness = %q, want complete", resp.Summary.Completeness)
		}
		if resp.AggregatesOK != nil {
			t.Errorf("健康响应 aggregates_ok = %v, want 省略（向前兼容）", *resp.AggregatesOK)
		}
		// 两来源一致性：request_log 口径（Σout/Σ隐含decode时间）与持久口径相等。
		var bOut, bDecodeMS float64
		for _, r := range v105SeedDayBRows() {
			if r.DecodeTokS != nil && *r.DecodeTokS > 0 && r.OutputTokens > 0 {
				bOut += float64(r.OutputTokens)
				bDecodeMS += float64(r.OutputTokens) / *r.DecodeTokS * 1000
			}
		}
		bAvg := storage.Round1(bOut / (bDecodeMS / 1000))
		if math.Abs(bAvg-*resp.Summary.AvgDecodeTokS) > 0.051 {
			t.Errorf("两来源不一致：request_log 口径 %v vs 持久口径 %v", bAvg, *resp.Summary.AvgDecodeTokS)
		}
	})

	// ---- S1 明细缺失：通道B整窗无行 → 统计仍由通道A完整给出 ----
	t.Run("明细缺失", func(t *testing.T) {
		e := v105NewEnv(t)
		v105SeedDayA(t, e.db)
		// 通道B：无任何行（采集器明细链路故障）。
		resp := e.getSummary(t, v105D1, v105D1)
		avg80 := 80.0
		v105AssertSummary(t, resp.Summary, 2000, 1600, 400, 600, 10, &avg80)
		// 平均速度仍为持久口径 80.0——旧行为（恒取通道B）会给 nil。
		if resp.Summary.Completeness != "complete" {
			t.Errorf("completeness = %q, want complete（通道A覆盖全部日）", resp.Summary.Completeness)
		}
	})

	// ---- S2 环形溢出：通道B只捕获部分（慢速）明细 → 统计以通道A为准 ----
	t.Run("环形溢出", func(t *testing.T) {
		e := v105NewEnv(t)
		v105SeedDayA(t, e.db)
		// 通道B只留下慢速行（环形溢出丢失快行）：Σout 200 / Σdecode 5000 → 40.0。
		rows := []storage.RequestLogRow{
			v105Row("r1", "inst-1", v105At(0, 10, 30), 400, 100, 150, 2000),
			v105Row("r3", "inst-1", v105At(0, 11, 30), 400, 100, 150, 3000),
		}
		if _, err := e.db.UpsertRequestLog(rows); err != nil {
			t.Fatalf("UpsertRequestLog: %v", err)
		}
		resp := e.getSummary(t, v105D1, v105D1)
		// 统计 = 通道A真值（req 10 / total 2000）；平均速度 = 持久口径 80.0，
		// 不是残存明细的 40.0。
		avg80 := 80.0
		v105AssertSummary(t, resp.Summary, 2000, 1600, 400, 600, 10, &avg80)
	})

	// ---- S3 仅清理请求：type=requests 清理后聚合统计完整保留 ----
	t.Run("仅清理请求", func(t *testing.T) {
		e := v105NewEnv(t)
		v105SeedDayA(t, e.db)
		if _, err := e.db.UpsertRequestLog(v105SeedDayBRows()); err != nil {
			t.Fatalf("UpsertRequestLog: %v", err)
		}
		// type=requests 清理：只删明细，聚合不变。
		if _, err := e.db.CleanupUsage(storage.CleanupTypeRequests, storage.CleanupScopeAll,
			time.Now(), storage.CleanupOptions{}); err != nil {
			t.Fatalf("CleanupUsage(requests): %v", err)
		}
		resp := e.getSummary(t, v105D1, v105D1)
		avg80 := 80.0
		v105AssertSummary(t, resp.Summary, 2000, 1600, 400, 600, 10, &avg80)
		// 明细侧降级：首记录锚点归零（request_log 已空），但统计不受影响。
		if resp.Summary.FirstRecordedAt != 0 {
			t.Errorf("FirstRecordedAt = %d, want 0（明细已清理）", resp.Summary.FirstRecordedAt)
		}
		// 请求明细表 total = 0（recorded），与 summary.request_count = 10 并存。
		m := e.v105GetRaw(t, "/api/v1/usage/requests?from="+v105D1+"&to="+v105D1+"&page=1&page_size=10")
		page := m["page"].(map[string]any)
		if int64(page["total"].(float64)) != 0 {
			t.Errorf("requests page total = %v, want 0（明细已清理）", page["total"])
		}
	})

	// ---- S4 明细过期：保留式清理只删旧日明细 → 旧日统计仍完整 ----
	t.Run("明细过期", func(t *testing.T) {
		e := v105NewEnv(t)
		v105SeedDayA(t, e.db)
		if _, err := e.db.UpsertRequestLog(v105SeedDayBRows()); err != nil {
			t.Fatalf("UpsertRequestLog: %v", err)
		}
		// 保留式清理：now = D2+6d、scope=7d → cutoff = D2 → 只删 D1 明细。
		now := time.Date(2026, 12, 21, 0, 0, 0, 0, time.Local).AddDate(0, 0, 6)
		if _, err := e.db.CleanupUsage(storage.CleanupTypeRequests, storage.CleanupScope7d,
			now, storage.CleanupOptions{}); err != nil {
			t.Fatalf("CleanupUsage: %v", err)
		}
		resp := e.getSummary(t, v105D1, v105D1)
		avg80 := 80.0
		v105AssertSummary(t, resp.Summary, 2000, 1600, 400, 600, 10, &avg80)
		// D1 明细已过期。
		m1 := e.v105GetRaw(t, "/api/v1/usage/requests?from="+v105D1+"&to="+v105D1+"&page=1&page_size=10")
		if int64(m1["page"].(map[string]any)["total"].(float64)) != 0 {
			t.Errorf("D1 requests total ≠ 0（应已过期清理）")
		}
	})

	// ---- S5 长期历史：30 天通道A质量，明细只留最近 3 天 → 全范围统计正确 ----
	t.Run("长期历史", func(t *testing.T) {
		e := v105NewEnv(t)
		// 30 天样本：totals_i = (2i, 200i, 80i, 100i, 50i, 1000i)。
		// 首观测（i=0）不聚合；i=1..29 每轮 Δ = (2, 200, 80, 100, 50, 1000)。
		// 29 轮合计：req 58 / in 5800 / out 2900 / cached 2320 / decode 29000。
		base := time.Date(2026, 12, 20, 0, 0, 0, 0, time.Local)
		var totReq, totIn, totOut, totCached, totDecode int64
		for i := 0; i < 30; i++ {
			at := base.AddDate(0, 0, i).Add(10 * time.Hour).UnixMilli()
			totals := storage.ChannelATotals{
				Requests: int64(i) * 2, Prompt: int64(i) * 200, Cached: int64(i) * 80,
				Written: int64(i) * 100, PromptMS: int64(i) * 50, DecodeMS: int64(i) * 1000,
			}
			res := v105ApplyA(t, e.db, "inst-long", at, totals)
			if i == 0 {
				continue // 首观测不聚合
			}
			totReq += res.Delta.Requests
			totIn += res.Delta.Prompt
			totOut += res.Delta.Written
			totCached += res.Delta.Cached
			totDecode += res.Delta.DecodeMS
		}
		// 明细只留最近 3 天。
		var rows []storage.RequestLogRow
		for i := 27; i < 30; i++ {
			rows = append(rows, v105Row(fmt.Sprintf("rl-%02d", i), "inst-long",
				base.AddDate(0, 0, i).Add(10*time.Hour).UnixMilli(), 200, 100, 40, 1000))
		}
		if _, err := e.db.UpsertRequestLog(rows); err != nil {
			t.Fatalf("UpsertRequestLog: %v", err)
		}
		from := base.Format("2006-01-02")
		to := base.AddDate(0, 0, 29).Format("2006-01-02")
		resp := e.getSummary(t, from, to)
		// 平均速度 = Σout/(Σdecode/1000) = 2900/29 = 100.0。
		avg := float64(totOut) / (float64(totDecode) / 1000)
		v105AssertSummary(t, resp.Summary, totIn+totOut, totIn, totOut, totCached, totReq, &avg)
		if totReq != 58 || totIn != 5800 || totOut != 2900 || totCached != 2320 || totDecode != 29000 {
			t.Fatalf("测试自身算术错误：tot=(%d,%d,%d,%d,%d), want (58,5800,2900,2320,29000)",
				totReq, totIn, totOut, totCached, totDecode)
		}
	})

	// ---- S6 跨天请求：started D1 / ended D2 → 范围合计只计一次 ----
	t.Run("跨天请求", func(t *testing.T) {
		e := v105NewEnv(t)
		// D1 23:00 首观测；D2 00:10 增量（窗口跨午夜、无 Attribution →
		// 整体记入采样日 D2 + estimated_time + unattributed gap）。
		v105ApplyA(t, e.db, "inst-1", v105At(0, 23, 0), storage.ChannelATotals{
			Requests: 10, Prompt: 1000, Cached: 400, Written: 200, PromptMS: 1000, DecodeMS: 2000})
		v105ApplyA(t, e.db, "inst-1", v105At(1, 0, 10), storage.ChannelATotals{
			Requests: 12, Prompt: 1400, Cached: 500, Written: 300, PromptMS: 1300, DecodeMS: 3000})
		// 通道B：该请求 started_at 在 D1（23:50）——明细侧归 D1。
		rows := []storage.RequestLogRow{
			v105Row("rx", "inst-1", v105At(0, 23, 50), 400, 100, 100, 1000),
		}
		if _, err := e.db.UpsertRequestLog(rows); err != nil {
			t.Fatalf("UpsertRequestLog: %v", err)
		}
		resp := e.getSummary(t, v105D1, v105D2)
		// 范围合计 = 通道A增量（req 2 / in 400 / out 100 / cached 100 / total 500），
		// 只计一次（不因 started/ended 跨天而重复）。
		avg := 100.0 // 100 out / 1000ms
		v105AssertSummary(t, resp.Summary, 500, 400, 100, 100, 2, &avg)
		// D1 无日行（首观测不聚合）→ 窗口覆盖不足 → partial（诚实：通道A
		// 无法背书 D1）；D2 日行自身带 estimated_time（跨天 dump）。
		if resp.Summary.Completeness != "partial" {
			t.Errorf("completeness = %q, want partial（D1 无日行，覆盖不足优先于 estimated）",
				resp.Summary.Completeness)
		}
	})

	// ---- S7 引擎重启：counter_reset 不回减 → 统计为正向窗口合计 ----
	t.Run("引擎重启", func(t *testing.T) {
		e := v105NewEnv(t)
		v105ApplyA(t, e.db, "inst-1", v105At(0, 10, 0), storage.ChannelATotals{
			Requests: 100, Prompt: 1000, Cached: 400, Written: 200, PromptMS: 1000, DecodeMS: 2000})
		v105ApplyA(t, e.db, "inst-1", v105At(0, 11, 0), storage.ChannelATotals{
			Requests: 110, Prompt: 1600, Cached: 700, Written: 400, PromptMS: 1500, DecodeMS: 4000})
		// 引擎重启：全计数器回退 → counter_reset（不回减）。
		v105ApplyA(t, e.db, "inst-1", v105At(0, 12, 0), storage.ChannelATotals{
			Requests: 5, Prompt: 100, Cached: 40, Written: 10, PromptMS: 100, DecodeMS: 200})
		v105ApplyA(t, e.db, "inst-1", v105At(0, 13, 0), storage.ChannelATotals{
			Requests: 8, Prompt: 300, Cached: 100, Written: 60, PromptMS: 300, DecodeMS: 600})
		resp := e.getSummary(t, v105D1, v105D1)
		// 正向窗口合计：Δ1 (10, 600, 200, 300) + Δ3 (3, 200, 50, 60)
		// = req 13 / in 800 / out 250 / cached 360 / total 1050。
		// 平均速度：Σout 250 / (Σdecode 2000+400 = 2400ms) = 104.2。
		avg := storage.Round1(250 / (2400.0 / 1000))
		v105AssertSummary(t, resp.Summary, 1050, 800, 250, 360, 13, &avg)
		if resp.Summary.Completeness != "partial" {
			t.Errorf("completeness = %q, want partial（counter_reset gap）", resp.Summary.Completeness)
		}
	})
}

// ---------------------------------------------------------------------------
// 错误语义注入：查询失败 ≠ 真实 0
// ---------------------------------------------------------------------------

// v105DropTable 从第二条连接 DROP 一张表（busy_timeout + 重试防锁竞争）。
func v105DropTable(t *testing.T, db *storage.DB, table string) {
	t.Helper()
	raw, err := sql.Open("sqlite", db.Path())
	if err != nil {
		t.Fatalf("open raw: %v", err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`PRAGMA busy_timeout=5000`); err != nil {
		t.Fatalf("pragma: %v", err)
	}
	var err2 error
	for i := 0; i < 100; i++ {
		_, err2 = raw.Exec(`DROP TABLE ` + table)
		if err2 == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("DROP TABLE %s: %v", table, err2)
}

// TestV105SummaryErrorInjection 钉住 §7.3 错误语义 + R2 §6 粒度的注入路径：
// 无记录（健康空库，键省略）→ 单表失败（ok 仍省略：Token 来源未全灭，
// 降级由 nil 字段/completeness 承载）→ 双权威来源失败（零值 + false +
// completeness empty）。查询失败绝不表现为「可信的真实 0 / 无记录」。
func TestV105SummaryErrorInjection(t *testing.T) {
	e := v105NewEnv(t)

	// ① 健康空库：无记录——completeness empty，aggregates_ok 省略（可信）。
	resp := e.getSummary(t, v105D1, v105D2)
	if resp.Summary.Completeness != "empty" {
		t.Errorf("健康空库 completeness = %q, want empty", resp.Summary.Completeness)
	}
	if resp.AggregatesOK != nil {
		t.Errorf("健康空库 aggregates_ok = %v, want 省略（无记录 ≠ 查询失败）", *resp.AggregatesOK)
	}
	if resp.Summary.FirstRecordedAt != 0 {
		t.Errorf("FirstRecordedAt = %d, want 0", resp.Summary.FirstRecordedAt)
	}

	// ② usage_hourly 失败：平均速度暂不可用（nil 承载降级），Token 数字
	//    来源（A 无日行 + B 聚合成功）仍健康 → aggregates_ok 省略
	//    （v1.0.5R2 §6：单一来源失败不整体降级）。
	v105DropTable(t, e.db, "usage_hourly")
	resp = e.getSummary(t, v105D1, v105D2)
	if resp.AggregatesOK != nil {
		t.Errorf("usage_hourly 失败 aggregates_ok = %v, want 省略（Token 来源未全灭）", *resp.AggregatesOK)
	}
	if resp.Summary.AvgDecodeTokS != nil {
		t.Errorf("usage_hourly 失败 AvgDecodeTokS = %v, want nil（暂不可用）", *resp.Summary.AvgDecodeTokS)
	}

	// ③ 再 DROP daily_usage：通道A失败、通道B可用 → B 兜底零值 + unknown
	//    （通道A无法背书覆盖率，completeness 承载）；B 数字可信 → ok 省略。
	v105DropTable(t, e.db, "daily_usage")
	resp = e.getSummary(t, v105D1, v105D2)
	if resp.AggregatesOK != nil {
		t.Errorf("daily_usage 失败（B 可用）aggregates_ok = %v, want 省略（B 数字可信）", *resp.AggregatesOK)
	}
	if resp.Summary.Completeness != "unknown" {
		t.Errorf("daily_usage 失败 completeness = %q, want unknown（A 无法背书）", resp.Summary.Completeness)
	}

	// ④ 再 DROP request_log：两个 Token 权威来源全灭 → 零值 + false + empty。
	//    （UI 以 aggregates_ok 为准显示「暂不可用」，completeness 次之。）
	v105DropTable(t, e.db, "request_log")
	resp = e.getSummary(t, v105D1, v105D2)
	if resp.AggregatesOK == nil || *resp.AggregatesOK {
		t.Errorf("双权威来源失败 aggregates_ok = %v, want false", resp.AggregatesOK)
	}
	if resp.Summary.TotalTokens != 0 || resp.Summary.RequestCount != 0 {
		t.Errorf("全失败 summary = %+v, want 零值", resp.Summary)
	}
	if resp.Summary.Completeness != "empty" {
		t.Errorf("全失败 completeness = %q, want empty", resp.Summary.Completeness)
	}
}

// TestV105AggregatesOKGranularity 钉住 v1.0.5R2 §6 粒度裁定的三个方向：
// ① 未使用来源失败不降级（A 驱动 + request_log 失败 → ok 省略、数字来自 A）；
// ② 局部缺口不扩散（缺一个日行 → completeness=partial、ok 省略——逐日承载）；
// ③ 真实缺口不隐藏（双 Token 来源失败 → false，见 TestV105SummaryErrorInjection ④）。
func TestV105AggregatesOKGranularity(t *testing.T) {
	// ① A 驱动 + 通道B失败：数字来自 A（可信），B 结果未被使用 → ok 省略。
	e := v105NewEnv(t)
	first := time.Date(2026, 12, 20, 12, 30, 0, 0, time.Local)
	v105RegisterInstance(t, e.db, "inst-1", first)
	v105ApplyA(t, e.db, "inst-1", first.UnixMilli(), storage.ChannelATotals{
		Requests: 10, Prompt: 1000, Cached: 400, Written: 200})
	v105ApplyA(t, e.db, "inst-1", v105At(0, 13, 10), storage.ChannelATotals{
		Requests: 15, Prompt: 1800, Cached: 700, Written: 400})
	v105DropTable(t, e.db, "request_log")
	resp := e.getSummary(t, v105D1, v105D1)
	if resp.AggregatesOK != nil {
		t.Errorf("A 驱动 + B 失败 aggregates_ok = %v, want 省略（B 结果未被使用）", *resp.AggregatesOK)
	}
	if resp.Summary.TotalTokens == 0 || resp.Summary.RequestCount == 0 {
		t.Errorf("A 驱动 + B 失败 summary = %+v, want A 数字（非零）", resp.Summary)
	}

	// ② 局部缺口：两日范围缺一日日行（查询健康）→ completeness=partial、
	//    ok 省略（缺口由 completeness 承载，不扩散为查询失败）。
	e2 := v105NewEnv(t)
	v105RegisterInstance(t, e2.db, "inst-2", first)
	v105ApplyA(t, e2.db, "inst-2", first.UnixMilli(), storage.ChannelATotals{
		Requests: 10, Prompt: 1000, Cached: 400, Written: 200})
	v105ApplyA(t, e2.db, "inst-2", v105At(1, 9, 0), storage.ChannelATotals{
		Requests: 20, Prompt: 2000, Cached: 800, Written: 400})
	raw, err := sql.Open("sqlite", e2.db.Path())
	if err != nil {
		t.Fatalf("open raw: %v", err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`PRAGMA busy_timeout=5000`); err != nil {
		t.Fatalf("pragma: %v", err)
	}
	if _, err := raw.Exec(`DELETE FROM daily_usage WHERE date = ?`, v105D1); err != nil {
		t.Fatalf("delete daily row: %v", err)
	}
	resp = e2.getSummary(t, v105D1, v105D2)
	if resp.AggregatesOK != nil {
		t.Errorf("局部缺口 aggregates_ok = %v, want 省略（查询健康，缺口逐日承载）", *resp.AggregatesOK)
	}
	if resp.Summary.Completeness != "partial" {
		t.Errorf("局部缺口 completeness = %q, want partial（rows < wantRows）", resp.Summary.Completeness)
	}

	// ③ usage_hourly 失败 + A 有数据：Token 来自 A（可信）→ ok 省略，
	//    平均生成速率由 nil 承载（暂不可用）。
	e3 := v105NewEnv(t)
	v105RegisterInstance(t, e3.db, "inst-3", first)
	v105ApplyA(t, e3.db, "inst-3", first.UnixMilli(), storage.ChannelATotals{
		Requests: 10, Prompt: 1000, Cached: 400, Written: 200})
	v105ApplyA(t, e3.db, "inst-3", v105At(0, 13, 10), storage.ChannelATotals{
		Requests: 15, Prompt: 1800, Cached: 700, Written: 400})
	v105DropTable(t, e3.db, "usage_hourly")
	resp = e3.getSummary(t, v105D1, v105D1)
	if resp.AggregatesOK != nil {
		t.Errorf("usage_hourly 失败 + A 有数据 aggregates_ok = %v, want 省略", *resp.AggregatesOK)
	}
	if resp.Summary.AvgDecodeTokS != nil {
		t.Errorf("usage_hourly 失败 AvgDecodeTokS = %v, want nil（暂不可用承载降级）", *resp.Summary.AvgDecodeTokS)
	}
	if resp.Summary.TotalTokens == 0 {
		t.Errorf("usage_hourly 失败 summary = %+v, want A Token 数字", resp.Summary)
	}
}

// ---------------------------------------------------------------------------
// §7.3 延伸：usage/trend 与 summary 同屏一致（新装回填矛盾修复）
// ---------------------------------------------------------------------------

// v105TrendPoint 是趋势点的解码目标（仅断言所需字段）。
type v105TrendPoint struct {
	TS          int64 `json:"ts"`
	TotalTokens int64 `json:"total_tokens"`
	Requests    int64 `json:"requests"`
}

// v105GetTrend 请求 usage/trend 并解码 points。
func (e *v105Env) v105GetTrend(t *testing.T, from, to string) (string, []v105TrendPoint) {
	t.Helper()
	m := e.v105GetRaw(t, "/api/v1/usage/trend?range=custom&from="+from+"&to="+to)
	gran, _ := m["granularity"].(string)
	raw, _ := json.Marshal(m["points"])
	var pts []v105TrendPoint
	if err := json.Unmarshal(raw, &pts); err != nil {
		t.Fatalf("decode trend points: %v", err)
	}
	return gran, pts
}

// v105RegisterInstance 注册引擎实例（监控覆盖边界 = first_seen_at）。
func v105RegisterInstance(t *testing.T, db *storage.DB, inst string, firstSeen time.Time) {
	t.Helper()
	info := model.EngineInstanceInfo{
		InstanceID: inst, EngineSince: firstSeen.Unix(), Commit: "c",
		Started: firstSeen.Unix(), FirstSeenAt: firstSeen.UnixMilli(),
		LastSeenAt: firstSeen.UnixMilli(),
	}
	if err := db.UpsertEngineInstance(info, firstSeen); err != nil {
		t.Fatalf("UpsertEngineInstance: %v", err)
	}
}

// TestV105TrendSummaryConsistencyFreshInstall 钉住缺陷主场景（handler 级）：
// 新装 monitor.db + 引擎 ring/list 回填——首观测前的回填小时不得出现在趋势中，
// 且趋势总量 == summary 总量（同屏不再矛盾：摘要 1.2M vs 趋势 27M）。
func TestV105TrendSummaryConsistencyFreshInstall(t *testing.T) {
	e := v105NewEnv(t)
	first := time.Date(2026, 12, 20, 12, 30, 0, 0, time.Local)
	v105RegisterInstance(t, e.db, "inst-1", first)

	// 通道A：首观测（12:30 基线）+ 两轮增量。
	v105ApplyA(t, e.db, "inst-1", first.UnixMilli(), storage.ChannelATotals{
		Requests: 10, Prompt: 1000, Cached: 400, Written: 200})
	v105ApplyA(t, e.db, "inst-1", v105At(0, 12, 35), storage.ChannelATotals{
		Requests: 15, Prompt: 1800, Cached: 700, Written: 400})
	v105ApplyA(t, e.db, "inst-1", v105At(0, 13, 10), storage.ChannelATotals{
		Requests: 20, Prompt: 2600, Cached: 1000, Written: 600})

	// 通道B：回填环（11:05/11:40/12:05/12:25——首观测前后混合）+ 13:05 行。
	rows := []storage.RequestLogRow{
		v105Row("b1", "inst-1", v105At(0, 11, 5), 500, 200, 100, 0),
		v105Row("b2", "inst-1", v105At(0, 11, 40), 500, 200, 100, 0),
		v105Row("b3", "inst-1", v105At(0, 12, 5), 500, 200, 100, 0),
		v105Row("b4", "inst-1", v105At(0, 12, 25), 500, 200, 100, 0),
		v105Row("b5", "inst-1", v105At(0, 13, 5), 500, 200, 100, 0),
	}
	if _, err := e.db.UpsertRequestLog(rows); err != nil {
		t.Fatalf("UpsertRequestLog: %v", err)
	}

	gran, pts := e.v105GetTrend(t, v105D1, v105D1)
	if gran != "hour" {
		t.Fatalf("granularity = %q, want hour（1 天范围）", gran)
	}
	// ① 纯回填小时（11:00，首观测前）不得出现在趋势中。
	ts11 := v105At(0, 11, 0)
	for _, p := range pts {
		if p.TS == ts11 {
			t.Errorf("11:00 回填小时出现在趋势中（total %d）——首观测前不得作真实柱", p.TotalTokens)
		}
	}
	// ② 趋势总量 == summary 总量（同屏一致的核心断言）。
	sum := e.getSummary(t, v105D1, v105D1)
	var trendTotal, trendReqs int64
	for _, p := range pts {
		trendTotal += p.TotalTokens
		trendReqs += p.Requests
	}
	if trendTotal != sum.Summary.TotalTokens || trendReqs != sum.Summary.RequestCount {
		t.Errorf("趋势总量 (total %d, req %d) != summary (%d, %d)——同屏矛盾未修复",
			trendTotal, trendReqs, sum.Summary.TotalTokens, sum.Summary.RequestCount)
	}
	// ③ 重叠小时（12:00/13:00）桶 = 通道A质量（回填明细不叠加）。
	if p12, p13 := findTrend(pts, v105At(0, 12, 0)), findTrend(pts, v105At(0, 13, 0)); true {
		if p12 == nil || p12.TotalTokens != 1000 || p12.Requests != 5 {
			t.Errorf("12:00 桶 = %+v, want A 质量 (total 1000, req 5)", p12)
		}
		if p13 == nil || p13.TotalTokens != 1000 || p13.Requests != 5 {
			t.Errorf("13:00 桶 = %+v, want A 质量 (total 1000, req 5)", p13)
		}
	}
}

func findTrend(pts []v105TrendPoint, ts int64) *v105TrendPoint {
	for i := range pts {
		if pts[i].TS == ts {
			return &pts[i]
		}
	}
	return nil
}

// TestV105TrendLongRunningRegression 钉住长运行实例回归：通道A小时行齐全 +
// 明细同源 → 趋势 24 桶稠密、活跃小时 = A 质量、空闲小时 = 0、总量 == summary。
func TestV105TrendLongRunningRegression(t *testing.T) {
	e := v105NewEnv(t)
	first := time.Date(2026, 12, 20, 0, 0, 0, 0, time.Local)
	v105RegisterInstance(t, e.db, "inst-1", first)

	// 通道A：首观测 00:00 + 9:00/14:00 两轮增量（小时行齐全）。
	v105ApplyA(t, e.db, "inst-1", first.UnixMilli(), storage.ChannelATotals{
		Requests: 10, Prompt: 1000, Cached: 400, Written: 200})
	v105ApplyA(t, e.db, "inst-1", v105At(0, 9, 5), storage.ChannelATotals{
		Requests: 15, Prompt: 1800, Cached: 700, Written: 400})
	v105ApplyA(t, e.db, "inst-1", v105At(0, 14, 5), storage.ChannelATotals{
		Requests: 20, Prompt: 2600, Cached: 1000, Written: 600})
	// 通道B：与增量同质的明细（9:30/14:30）。
	rows := []storage.RequestLogRow{
		v105Row("lr1", "inst-1", v105At(0, 9, 30), 400, 100, 150, 0),
		v105Row("lr2", "inst-1", v105At(0, 14, 30), 400, 100, 150, 0),
	}
	if _, err := e.db.UpsertRequestLog(rows); err != nil {
		t.Fatalf("UpsertRequestLog: %v", err)
	}

	_, pts := e.v105GetTrend(t, v105D1, v105D1)
	if len(pts) != 24 {
		t.Errorf("趋势桶数 = %d, want 24（长运行稠密契约不变）", len(pts))
	}
	if p9 := findTrend(pts, v105At(0, 9, 0)); p9 == nil || p9.TotalTokens != 1000 || p9.Requests != 5 {
		t.Errorf("9:00 桶 = %+v, want A 质量 (total 1000, req 5)", p9)
	}
	if p14 := findTrend(pts, v105At(0, 14, 0)); p14 == nil || p14.TotalTokens != 1000 || p14.Requests != 5 {
		t.Errorf("14:00 桶 = %+v, want A 质量 (total 1000, req 5)", p14)
	}
	// 空闲小时（如 3:00）= 权威日空桶 0。
	if p3 := findTrend(pts, v105At(0, 3, 0)); p3 == nil || p3.TotalTokens != 0 || p3.Requests != 0 {
		t.Errorf("3:00 桶 = %+v, want 0（权威日空桶）", p3)
	}
	// 总量 == summary。
	sum := e.getSummary(t, v105D1, v105D1)
	var trendTotal int64
	for _, p := range pts {
		trendTotal += p.TotalTokens
	}
	if trendTotal != sum.Summary.TotalTokens {
		t.Errorf("趋势总量 %d != summary %d", trendTotal, sum.Summary.TotalTokens)
	}
}

// TestV105TrendCleanupRequestsSane 钉住「仅清理请求记录」场景：type=requests
// 清理后通道A聚合保留 → 趋势仍显示 A 质量、总量 == summary（不变）；
// 明细侧（requests 页）归零但统计侧 sane。
func TestV105TrendCleanupRequestsSane(t *testing.T) {
	e := v105NewEnv(t)
	first := time.Date(2026, 12, 20, 0, 0, 0, 0, time.Local)
	v105RegisterInstance(t, e.db, "inst-1", first)
	v105ApplyA(t, e.db, "inst-1", first.UnixMilli(), storage.ChannelATotals{
		Requests: 10, Prompt: 1000, Cached: 400, Written: 200})
	v105ApplyA(t, e.db, "inst-1", v105At(0, 9, 5), storage.ChannelATotals{
		Requests: 15, Prompt: 1800, Cached: 700, Written: 400})
	rows := []storage.RequestLogRow{
		v105Row("cr1", "inst-1", v105At(0, 9, 30), 400, 100, 150, 0),
	}
	if _, err := e.db.UpsertRequestLog(rows); err != nil {
		t.Fatalf("UpsertRequestLog: %v", err)
	}

	beforeSum := e.getSummary(t, v105D1, v105D1)
	_, beforePts := e.v105GetTrend(t, v105D1, v105D1)

	// type=requests 清理：只删明细。
	if _, err := e.db.CleanupUsage(storage.CleanupTypeRequests, storage.CleanupScopeAll,
		time.Now(), storage.CleanupOptions{}); err != nil {
		t.Fatalf("CleanupUsage(requests): %v", err)
	}

	afterSum := e.getSummary(t, v105D1, v105D1)
	_, afterPts := e.v105GetTrend(t, v105D1, v105D1)
	// 统计侧不变：summary 与趋势总量保持清理前的 A 质量。
	if afterSum.Summary.TotalTokens != beforeSum.Summary.TotalTokens ||
		afterSum.Summary.RequestCount != beforeSum.Summary.RequestCount {
		t.Errorf("清理后 summary 变化: %+v -> %+v（通道A聚合应保留）", beforeSum.Summary, afterSum.Summary)
	}
	var beforeTotal, afterTotal int64
	for _, p := range beforePts {
		beforeTotal += p.TotalTokens
	}
	for _, p := range afterPts {
		afterTotal += p.TotalTokens
	}
	if afterTotal != beforeTotal {
		t.Errorf("清理后趋势总量 %d != 清理前 %d（A 权威口径应保留）", afterTotal, beforeTotal)
	}
	if afterTotal != afterSum.Summary.TotalTokens {
		t.Errorf("清理后趋势总量 %d != summary %d", afterTotal, afterSum.Summary.TotalTokens)
	}
	// 明细侧归零（requests 页空）。
	m := e.v105GetRaw(t, "/api/v1/usage/requests?from="+v105D1+"&to="+v105D1+"&page=1&page_size=10")
	if int64(m["page"].(map[string]any)["total"].(float64)) != 0 {
		t.Errorf("清理后 requests 页 total ≠ 0（明细应已删除）")
	}
}

// TestV105OverviewAggregatesOK 钉住 overview 端点同款标记：健康省略、
// 双 Token 权威来源失败 false（与 usage/summary 同语义，R2 §6 粒度）。
func TestV105OverviewAggregatesOK(t *testing.T) {
	e := v105NewEnv(t)
	m := e.v105GetRaw(t, "/api/v1/overview")
	if _, ok := m["aggregates_ok"]; ok {
		t.Errorf("健康 overview 含 aggregates_ok = %v, want 省略", m["aggregates_ok"])
	}
	// usage_hourly 单独失败不降级（Token 来源未全灭，R2 §6）。
	v105DropTable(t, e.db, "usage_hourly")
	m = e.v105GetRaw(t, "/api/v1/overview")
	if _, ok := m["aggregates_ok"]; ok {
		t.Errorf("usage_hourly 失败 overview 含 aggregates_ok = %v, want 省略", m["aggregates_ok"])
	}
	// 双 Token 权威来源（daily_usage + request_log）失败 → false。
	v105DropTable(t, e.db, "daily_usage")
	v105DropTable(t, e.db, "request_log")
	m = e.v105GetRaw(t, "/api/v1/overview")
	v, ok := m["aggregates_ok"].(bool)
	if !ok || v {
		t.Errorf("双来源失败 overview aggregates_ok = %v (present %v), want false", m["aggregates_ok"], ok)
	}
}
