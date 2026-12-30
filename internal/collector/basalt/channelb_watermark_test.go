// channelb_watermark_test.go — 通道B 采集侧去重水位过滤
// （v1.0.1 契约 §3）测试：清理推进 last_request_id_seq 后，监控重启
// （seen 内存表丢失）不得让环形列表里的旧请求复活；引擎 id 复用
// （同 seq、started_at 晚于水位时刻）仍放行；无有效水位不过滤。
package basalt

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"tokenmonitor/internal/collector/basalt/metrics"
	"tokenmonitor/internal/storage"
)

// wmRec 构造一条带指定序号与开始时刻（引擎 epoch 秒）的 /api/monitor
// 终态记录。
func wmRec(n int, startedAtS float64) map[string]any {
	rec := chBRec(fmt.Sprintf("r_%04d", n), "completed")
	rec["started_at"] = startedAtS
	rec["finished_at"] = startedAtS + 2
	return rec
}

// wmRingEntry 构造一条 /metrics requests[] 环条目——checkpoint 序号水位
// 的唯一来源（D 的 LastRequestSeq 只追踪环里的 id）。
func wmRingEntry(n int, startS float64) map[string]any {
	return metricsRequestEntry(fmt.Sprintf("r_%04d", n), 0, startS, 1.0, "stop",
		90, 10, 40, 500.0, 80.0, 0.05)
}

// ---------------------------------------------------------------------------
// ① 清理 + 重启：旧请求（seq ≤ 水位、started_at 早于水位时刻）不复活
// ---------------------------------------------------------------------------

func TestChannelB_WatermarkSuppressesStaleResurrection(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	// 会话1：环承载序号（喂 checkpoint 水位），deque 承载同一批旧请求
	//（监控重启不会清空引擎的 100 条 deque）。
	const oldCount = 5
	startBase := recentEpoch(-60)
	var recs []map[string]any
	for n := 1; n <= oldCount; n++ {
		fe.AddCompletedRequest(wmRingEntry(n, startBase+float64(n)))
		recs = append(recs, wmRec(n, startBase+float64(n)))
	}
	c1, clk1 := chBStart(t, fe, db, recs, 0)
	if rows := driveUntilRows(t, c1, clk1, db, oldCount); len(rows) != oldCount {
		t.Fatalf("会话1 提交行数 = %d，want %d", len(rows), oldCount)
	}

	// 清理（type=requests）：删明细行，去重水位推进到当前 seq。
	if _, err := db.CleanupUsage(storage.CleanupTypeRequests, storage.CleanupScopeAll,
		time.Now(), storage.CleanupOptions{RequestSeqWatermark: oldCount}); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if got := len(requestLogRows(t, db)); got != 0 {
		t.Fatalf("清理后行数 = %d，want 0", got)
	}

	// 模拟「监控重启」：同库新建采集器实例（seen 内存表丢失），引擎与
	// deque 原样。旧请求 seq ≤ 水位且 started_at 早于水位时刻 → 全部过滤。
	c2 := New(db, metrics.NewEngine(), Options{BaseURL: fe.URL()})
	clk := newClock()
	startCollector(t, c2)
	driveOnline(t, c2, clk)
	for i := 0; i < 3; i++ {
		clk.Advance(121 * time.Second) // 越过最大阶梯档，确保重新轮询
		tick(t, c2, clk.Now())
	}
	if rows := requestLogRows(t, db); len(rows) != 0 {
		t.Errorf("重启后行数 = %d，want 0（旧请求应被水位过滤）: %+v", len(rows), rows)
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// ② 引擎 id 复用：同 seq 但 started_at 晚于水位时刻 → 放行写入
// ---------------------------------------------------------------------------

func TestChannelB_WatermarkAllowsIDReuse(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	const oldCount = 5
	startBase := recentEpoch(-60)
	var oldRecs []map[string]any
	for n := 1; n <= oldCount; n++ {
		fe.AddCompletedRequest(wmRingEntry(n, startBase+float64(n)))
		oldRecs = append(oldRecs, wmRec(n, startBase+float64(n)))
	}
	c1, clk1 := chBStart(t, fe, db, oldRecs, 0)
	driveUntilRows(t, c1, clk1, db, oldCount)
	if _, err := db.CleanupUsage(storage.CleanupTypeRequests, storage.CleanupScopeAll,
		time.Now(), storage.CleanupOptions{RequestSeqWatermark: oldCount}); err != nil {
		t.Fatalf("cleanup: %v", err)
	}

	c2 := New(db, metrics.NewEngine(), Options{BaseURL: fe.URL()})
	clk := newClock()
	startCollector(t, c2)
	driveOnline(t, c2, clk) // 轮1：旧请求全部被水位过滤

	// 引擎复用 r_0003：started_at 晚于水位时间基准（会话2 首轮读到水位时
	// 冻结的 checkpoint 时刻，早于 now+10s）→ 双重判断的第二层放行。
	// 旧请求混在 deque 里仍被过滤。
	reuseStart := float64(time.Now().Unix()) + 10
	mixed := append([]map[string]any{wmRec(3, reuseStart)}, oldRecs...)
	fe.SetMonitorRecords(mixed, 1)
	clk.Advance(121 * time.Second)
	tick(t, c2, clk.Now())

	rows := requestLogRows(t, db)
	if len(rows) != 1 || !strings.Contains(rows[0].ID, "r_0003") {
		t.Fatalf("复用后行数 = %+v，want 仅复用的 r_0003 一行", rows)
	}
	if want := int64(reuseStart * 1000); rows[0].StartedAt != want {
		t.Errorf("复用行 started_at = %d，want %d（新值而非旧值）", rows[0].StartedAt, want)
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// ③ 无有效水位（checkpoint 缺失或 seq ≤ 0）：不过滤（现有行为）
// ---------------------------------------------------------------------------

func TestChannelB_WatermarkAbsentNoFiltering(t *testing.T) {
	fe := newFakeEngine(t)
	db := newTestDB(t)
	// 环为空 → LastRequestSeq 恒 0 → checkpoint 水位无效 → 不过滤。
	var recs []map[string]any
	for n := 1; n <= 3; n++ {
		recs = append(recs, wmRec(n, recentEpoch(-60+float64(n))))
	}
	c, clk := chBStart(t, fe, db, recs, 0)
	if rows := driveUntilRows(t, c, clk, db, 3); len(rows) != 3 {
		t.Fatalf("提交行数 = %d，want 3（无水位不得过滤）", len(rows))
	}
	// 再轮询一轮：seen 去重仍然成立，行数不变。
	clk.Advance(121 * time.Second)
	tick(t, c, clk.Now())
	if got := len(requestLogRows(t, db)); got != 3 {
		t.Errorf("重轮询后行数 = %d，want 3", got)
	}
	assertNoPrivacyViolations(t, fe)
}

// ---------------------------------------------------------------------------
// ④ 纯函数：水位判断与序号解析的边界
// ---------------------------------------------------------------------------

func TestIsStaleByWatermark(t *testing.T) {
	const watermark = int64(10)
	const watermarkAt = int64(1_000_000)
	cases := []struct {
		id        string
		startedAt int64
		stale     bool
		why       string
	}{
		{"r_0005", watermarkAt - 1, true, "seq ≤ 水位且 started_at 更早 → 旧请求"},
		{"r_0005", watermarkAt, true, "started_at 等于水位时刻（≤）→ 无法证明是新的"},
		{"r_0005", watermarkAt + 1, false, "started_at 晚于水位时刻 → id 复用放行"},
		{"r_0011", watermarkAt - 1, false, "seq > 水位 → 放行"},
		{"r_0000", watermarkAt - 1, false, "seq ≤ 0 → 不可过滤"},
		{"r_0005", 0, true, "started_at 缺失（0）→ 无法证明 → 过滤"},
		{"hexid", watermarkAt - 1, false, "无数字后缀 → 解析失败保守放行"},
		{"abc123", watermarkAt - 1, false, "尾随数字 123 > 水位 → 放行"},
		{"r_99999999999999999999", watermarkAt - 1, false, "序号溢出 → 解析失败放行"},
	}
	for _, tc := range cases {
		if got := isStaleByWatermark(tc.id, tc.startedAt, watermark, watermarkAt); got != tc.stale {
			t.Errorf("isStaleByWatermark(%q, %d) = %v，want %v（%s）",
				tc.id, tc.startedAt, got, tc.stale, tc.why)
		}
	}
}

func TestParseRequestSeq(t *testing.T) {
	cases := []struct {
		id  string
		seq int64
		ok  bool
	}{
		{"r_0005", 5, true},
		{"r_1234", 1234, true},
		{"12", 12, true}, // 与 D 的 parseReqSeq 同语义：尾随数字即序号
		{"", 0, false},
		{"r_", 0, false},
		{"hexid", 0, false},
		{"r_99999999999999999999", 0, false},
	}
	for _, tc := range cases {
		seq, ok := parseRequestSeq(tc.id)
		if seq != tc.seq || ok != tc.ok {
			t.Errorf("parseRequestSeq(%q) = (%d, %v)，want (%d, %v)", tc.id, seq, ok, tc.seq, tc.ok)
		}
	}
}
