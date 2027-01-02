// handlers_cleanup.go — 手动清理数据 REST 端点（契约 docs/V1.0.1-CONTRACT.md §3）：
//
//	GET  /api/v1/usage/cleanup/preview?type=<t>&scope=<s>
//	POST /api/v1/usage/cleanup        body: {"type":"<t>","scope":"<s>"}
//
// 权限：仅 loopback（后端强制；前端只是隐藏入口）。合法组合：
// requests/history × {7d,30d,90d,all}；all 仅 scope=all；非法 → 400。
// POST 成功（事务提交）后发布 usage_updated；失败（回滚）不发布。
package api

import (
	"encoding/json"
	"log"
	"net/http"
	"time"

	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

// CleanupBaselineProvider 是采集器的可选扩展：返回清理时刻的引擎现状，
// 供 all 清理做基线重基与去重水位推进。ok=false = 引擎累计不可得
// （离线/从未报告 totals）。Basalt 采集器实现、CollectorHub 转发；
// 未实现时回退 EngineCumulative()（四计数器；两计时计数器由存储保留
// 既有检查点值，偏差有界且下轮通道A提交即修正）。
type CleanupBaselineProvider interface {
	CleanupBaseline() (instanceID string, totals storage.ChannelATotals, seqWatermark int64, ok bool)
}

// usageCleanupRequest 是 POST /api/v1/usage/cleanup 的请求体。
type usageCleanupRequest struct {
	Type  string `json:"type"`
	Scope string `json:"scope"`
}

// usageCleanupPreview 处理 GET /api/v1/usage/cleanup/preview。
func (h *Handler) usageCleanupPreview(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		WriteError(w, http.StatusForbidden, CodeForbiddenRemote, "仅允许从本机(127.0.0.1)清理数据")
		return
	}
	q := r.URL.Query()
	typ, scope := q.Get("type"), q.Get("scope")
	if err := storage.ValidateCleanupCombo(typ, scope); err != nil {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return
	}
	res, err := h.activeDB().CleanupPreview(typ, scope, time.Now(), h.cleanupEngineTotals())
	if err != nil {
		// 内部错误进日志,用户只见可行动文案(SQLite 细节对普通页面无意义)。
		log.Printf("清理预览失败: %v", err)
		WriteError(w, http.StatusInternalServerError, CodeInternal, "清理预览失败,请重试")
		return
	}
	WriteJSON(w, http.StatusOK, cleanupPreviewResponse{
		Type:            res.Type,
		Scope:           res.Scope,
		From:            res.From,
		To:              res.To,
		Estimated:       res.Estimated,
		KeepsSummary:    res.KeepsSummary,
		RebasesBaseline: res.RebasesBaseline,
	})
}

// usageCleanup 处理 POST /api/v1/usage/cleanup：单事务清理（storage 层），
// 提交成功后发布 usage_updated 并返回删除统计；回滚不发布、统计不变。
func (h *Handler) usageCleanup(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r) {
		WriteError(w, http.StatusForbidden, CodeForbiddenRemote, "仅允许从本机(127.0.0.1)清理数据")
		return
	}
	var req usageCleanupRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, "请求体不是合法 JSON")
		return
	}
	if err := storage.ValidateCleanupCombo(req.Type, req.Scope); err != nil {
		WriteError(w, http.StatusBadRequest, CodeBadRequest, err.Error())
		return
	}
	opts := storage.CleanupOptions{}
	if totals, seq, ok := h.cleanupEngineTotalsAndSeq(); ok {
		opts.EngineTotals = &totals
		opts.RequestSeqWatermark = seq
	}
	res, err := h.activeDB().CleanupUsage(req.Type, req.Scope, time.Now(), opts)
	if err != nil {
		log.Printf("清理失败(type=%s scope=%s): %v", req.Type, req.Scope, err)
		WriteError(w, http.StatusInternalServerError, CodeInternal, "清理失败,请重试")
		return
	}
	// 事务已提交 → 发布 usage_updated（契约 §2 发布点 3）。
	revision := int64(0)
	if h.deps.UsageNotifier != nil {
		revision = h.deps.UsageNotifier.NotifyUsageUpdated(h.cleanupUpdateFields(req.Type, res))
	}
	// 已提交统计快照作废（v1.0.6 §2 失效触发点：清理）：删除改动
	// first_recorded/缺口汇总/聚合行——发布点采纳的 today 之外不得残留
	// 旧快照；overview 下次请求惰性重建。
	if h.deps.TodayCache != nil {
		h.deps.TodayCache.Invalidate()
	}
	WriteJSON(w, http.StatusOK, cleanupResultResponse{
		OK:              true,
		Deleted:         res.Deleted,
		Revision:        revision,
		RebasesBaseline: res.RebasedBaseline,
	})
}

// cleanupEngineTotals 返回 all 清理重基用的引擎当前累计 totals；
// 不可得（离线/从未报告）返回 nil。
func (h *Handler) cleanupEngineTotals() *storage.ChannelATotals {
	totals, _, ok := h.cleanupEngineTotalsAndSeq()
	if !ok {
		return nil
	}
	return &totals
}

// cleanupEngineTotalsAndSeq 解析引擎现状（累计 totals + 已见最大请求序号）。
// Deps.Hub 是具体类型 *CollectorHub，恒实现 CleanupBaselineProvider（转发给
// 采集器；采集器未实现——如 mock——时 ok=false，走「保留基线 + 待确认」路径）。
func (h *Handler) cleanupEngineTotalsAndSeq() (storage.ChannelATotals, int64, bool) {
	if h.deps.Hub == nil {
		return storage.ChannelATotals{}, 0, false
	}
	if p, ok := any(h.deps.Hub).(CleanupBaselineProvider); ok {
		if _, totals, seq, ok := p.CleanupBaseline(); ok {
			return totals, seq, true
		}
	}
	return storage.ChannelATotals{}, 0, false
}

// cleanupUpdateFields 按清理类型构造 usage_updated 负载（契约 §2 发布点 3）：
// 三种类型都会删除 request_log 行（history = 明细 + 聚合），故
// request_history_changed 恒为 true（明细表一律需要刷新）；
// AggregatesChanged 标记本次提交是否改动 daily_usage/usage_hourly（契约 §2）：
// history/all 删聚合行 → true；requests 仅删明细 → false（前端据此跳过聚合刷新）；
// Cleanup 恒 true（v1.0.2 §2 追加裁定）：三种类型都是清理事务，前端据此
// 强制重取当前查询（不论页码/排序）；
//   - type=all：today 全零、affected_dates 空；
//   - requests/history：today 取提交后的实际今日统计（通道A口径），
//     affected_dates 为被删日期。
func (h *Handler) cleanupUpdateFields(typ string, res storage.CleanupResult) UsageUpdateFields {
	f := UsageUpdateFields{
		AffectedDates: res.AffectedDates,
		// 清理不产生新的小时桶（只删），changed_buckets 留空。
		ChangedBuckets:        []UsageBucketKey{},
		RequestHistoryChanged: true,
		// requests 仅删明细（聚合不变）；history/all 同时删聚合行。
		// 在初始字面量设置：两个 return 路径（all 提前返回 / 通用路径）都继承。
		AggregatesChanged: typ != storage.CleanupTypeRequests,
		// 清理发布点恒 true（三个类型都是清理事务）。
		Cleanup: true,
	}
	if f.AffectedDates == nil {
		f.AffectedDates = []string{}
	}
	if typ == storage.CleanupTypeAll {
		f.Today = &model.TodayStats{}
		f.AffectedDates = []string{}
		return f
	}
	// 提交后的今日统计（与 overview.today 同构）。失败按零值（诚实降级，
	// 清理事务已成功，不能因读取失败再报错）。
	f.Today = &model.TodayStats{}
	if today, err := h.todayStatsAfterCleanup(); err == nil {
		f.Today = &today
	}
	return f
}

// todayStatsAfterCleanup 读取提交后的今日统计（通道A日行为主源，
// 与 buildSummary 的 today 路径同源）。
func (h *Handler) todayStatsAfterCleanup() (model.TodayStats, error) {
	now := time.Now()
	todayStr := now.Format(dateLayout)
	ur := usageRange{Kind: "today", From: todayStr, To: todayStr, Days: 1}
	fms, tme, err := rangeBounds(ur)
	if err != nil {
		return model.TodayStats{}, err
	}
	// ok 忽略：清理事务已成功，读取失败按零值诚实降级（本函数注释）；
	// 查询失败的 aggregates_ok 标记由 overview/summary 端点承载。
	summary, _ := h.buildSummary(slowScopeCleanup, ur, fms, tme)
	return todayStatsFromSummary(summary), nil
}
