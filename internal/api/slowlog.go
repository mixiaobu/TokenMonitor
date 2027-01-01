// slowlog.go — summary/overview 全链路阶段计时（v1.0.5R2 契约 §4）。
//
// 设计（低开销环形缓冲）：
//   - 固定容量环形数组（slowLogCapacity），溢出覆盖最旧记录；写入 = 一次
//     互斥加锁 + 结构体赋值，无动态分配、无字符串格式化热路径；
//   - 只记 阶段名 + 耗时 + 范围 + 行数 + 记录时刻——不记 API Key、请求
//     正文、URL、查询串等任何隐私/负载数据；
//   - 未接线（recorder 为 nil）时所有记录点为零成本短路。
//
// 接线（与 WindowState/WindowControl 同模式，B 落地）：
//   - app 层实例化 NewSlowLogRecorder()，注入 api.Deps.SlowLog（handler
//     记录侧）与 server.Options.SlowLog（GET /api/v1/debug/slowlog 端点
//     读取侧）；
//   - 采集器侧阶段（collector_lock）经 CollectorHub.SetPhaseHook 回调进
//     同一 recorder（scope="collector"），阈值过滤在采集器内完成。
//
// 阶段清单（summary/overview 请求路径）：
//   - handler_total：handler 全程；
//   - hub_state（仅 overview）：EngineStatus+LiveState 合计耗时；
//   - db.<name>：单次 DB 调用总耗时（含池等待）+ rows；对应 db.<name>_wait
//     仅在该次池等待 ≥ slowLogWaitThreshold 时记录（DB 为单连接池，等待
//     即采集写入占住连接——§4 卡顿归因的关键信号）；
//   - serialize：响应 JSON 编码耗时。
//
// 契约阶段清单中的「HTTP 等待/配置读/网络枚举」在本请求路径无对应 I/O
// （配置读 = RWMutex 拷贝；网络枚举只在 settings 路径），故无对应 phase；
// recorder 为通用结构，其他端点需要时可直接复用。
package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"tokenmonitor/internal/storage"
)

// slowlog scope 名（summary/overview 链路）。usage/summary 的完整 scope =
// 前缀 + 范围类型（如 "usage/summary:30d"）。
const (
	slowScopeOverview      = "overview"
	slowScopeSummaryPrefix = "usage/summary:"
	slowScopeCleanup       = "cleanup"
)

// slowLogCapacity 是环形缓冲容量（256 条 ≈ 数十次 summary 请求的完整
// 阶段剖面，足以归因偶发慢请求又不会无限增长）。
const slowLogCapacity = 256

// slowLogWaitThreshold 是 DB 池等待的独立记录阈值（<1ms 的等待属正常
// 噪声，不占环形缓冲空间）。
const slowLogWaitThreshold = time.Millisecond

// Slowlog 阶段名常量（scope 与端点/范围对应；采集器侧固定 "collector"）。
const (
	SlowPhaseHandlerTotal   = "handler_total"
	SlowPhaseHubState       = "hub_state"
	SlowPhaseSerialize      = "serialize"
	SlowScopeCollector      = "collector"
	SlowPhaseCollectorLock  = "collector_lock"
	SlowPhaseDBAggregate    = "db.aggregate"
	SlowPhaseDBHourlyAgg    = "db.hourly_agg"
	SlowPhaseDBDailyWindow  = "db.daily_window"
	SlowPhaseDBFirstRecord  = "db.first_recorded"
	SlowPhaseDBGapsForDay   = "db.gaps_for_day"
	SlowPhaseDBCompleteness = "db.completeness_range"
)

// SlowLogEntry 是一条阶段计时记录（隐私安全：见文件头）。
type SlowLogEntry struct {
	// Scope 是记录归属：overview / usage/summary:<range> / cleanup / collector。
	Scope string `json:"scope"`
	// Phase 是阶段名（见常量清单）。
	Phase string `json:"phase"`
	// DurMS 是耗时（毫秒，微秒精度）。
	DurMS float64 `json:"dur_ms"`
	// Rows 是受影响行数（0 = 不适用，JSON 省略）。
	Rows int64 `json:"rows,omitempty"`
	// AtMS 是记录时刻（unix ms）。
	AtMS int64 `json:"at_ms"`
}

// SlowLogRecorder 是有界环形缓冲的阶段计时器。零值可用；nil 接收者安全
// （未接线时全部记录点短路）。并发安全：采集 goroutine 与 HTTP handler
// 并发写入。
type SlowLogRecorder struct {
	mu      sync.Mutex
	entries [slowLogCapacity]SlowLogEntry
	head    int // 下一次写入下标
	count   int // 已写入条数（封顶 slowLogCapacity）
}

// NewSlowLogRecorder 创建空 recorder（app 层接线一次）。
func NewSlowLogRecorder() *SlowLogRecorder { return &SlowLogRecorder{} }

// Record 追加一条阶段计时。d 为耗时，rows 为受影响行数（0 = 不适用）。
func (r *SlowLogRecorder) Record(scope, phase string, d time.Duration, rows int64) {
	if r == nil {
		return
	}
	e := SlowLogEntry{
		Scope: scope,
		Phase: phase,
		DurMS: float64(d.Microseconds()) / 1000,
		Rows:  rows,
		AtMS:  time.Now().UnixMilli(),
	}
	r.mu.Lock()
	r.entries[r.head] = e
	r.head = (r.head + 1) % slowLogCapacity
	if r.count < slowLogCapacity {
		r.count++
	}
	r.mu.Unlock()
}

// Entries 返回环形缓冲内的记录（时间升序，最旧在前；有界）。
func (r *SlowLogRecorder) Entries() []SlowLogEntry {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.count
	out := make([]SlowLogEntry, 0, n)
	start := (r.head - n + slowLogCapacity) % slowLogCapacity
	for i := 0; i < n; i++ {
		out = append(out, r.entries[(start+i)%slowLogCapacity])
	}
	return out
}

// dbPhaseTimer 度量一次 DB 调用：总耗时 + 池等待拆分。
//
// 池等待 = 两次 db.Stats().WaitDuration 差值——database/sql 累计的「等待
// 空闲连接」时间；本库 SetMaxOpenConns(1)，等待即其他操作（采集写入/
// 其他读取）占住唯一连接。sql_exec ≈ 总耗时 − 池等待（含 SQLite 内部
// busy 锁等待与语句执行）。
type dbPhaseTimer struct {
	rec      *SlowLogRecorder
	scope    string
	phase    string
	start    time.Time
	waitBase time.Duration
	hasDB    bool
	db       *storage.DB
}

// beginDBPhase 在 DB 调用前取池等待基线。rec 为 nil 时返回零值计时器
// （end 短路，零成本）。
func beginDBPhase(rec *SlowLogRecorder, scope, phase string, db *storage.DB) dbPhaseTimer {
	t := dbPhaseTimer{rec: rec, scope: scope, phase: phase, start: time.Now()}
	if rec != nil && db != nil {
		t.waitBase = db.Stats().WaitDuration
		t.hasDB = true
		t.db = db
	}
	return t
}

// end 记录总耗时条目；池等待 ≥ slowLogWaitThreshold 时另记 <phase>_wait
// 条目（rows 仅适用于总耗时条目）。
func (t dbPhaseTimer) end(rows int64) {
	if t.rec == nil {
		return
	}
	t.rec.Record(t.scope, t.phase, time.Since(t.start), rows)
	if t.hasDB {
		if w := t.db.Stats().WaitDuration - t.waitBase; w >= slowLogWaitThreshold {
			t.rec.Record(t.scope, t.phase+"_wait", w, 0)
		}
	}
}

// writeJSONMeasured 与 WriteJSON 输出字节一致，另把 JSON 编码耗时记入
// rec 的 serialize 阶段（scope 见常量清单）。rec 为 nil 时直接走
// WriteJSON（零额外成本）。缓冲间接层仅为度量编码耗时。
func writeJSONMeasured(w http.ResponseWriter, status int, v any, rec *SlowLogRecorder, scope string) {
	if rec == nil {
		WriteJSON(w, status, v)
		return
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	start := time.Now()
	_ = enc.Encode(v)
	rec.Record(scope, SlowPhaseSerialize, time.Since(start), 0)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}
