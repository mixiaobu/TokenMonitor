// v106_storage_test.go — v1.0.6 存储架构测试（契约 §1）：双池路由、连接级
// PRAGMA、失败行为（db busy/连接失败/提交失败注入/ctx 取消/退出释放）、
// 清空全量六保证、诊断钩子。全部 t.TempDir() 临时库。
package storage

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// 双池路由与连接级 PRAGMA
// ---------------------------------------------------------------------------

// TestReaderPoolQueryOnly 钉住读池 query_only：读连接上的写语句直接报错，
// 把「读写路由错误」挡在数据库层（契约 §1 连接级 PRAGMA）。
func TestReaderPoolQueryOnly(t *testing.T) {
	d := openTestDB(t)
	_, err := d.rd.Exec(`INSERT INTO daily_usage (date, input_tokens, output_tokens, cached_tokens, total_tokens, requests, avg_decode_tok_s)
		VALUES ('2026-12-20', 1, 1, 0, 2, 1, 0)`)
	if err == nil {
		t.Fatal("读池写语句应失败（query_only=ON）")
	}
	if !strings.Contains(err.Error(), "readonly") {
		t.Errorf("读池写错误 = %v, 期望 readonly", err)
	}
	// 写池不受影响。
	if err := d.UpsertDailyUsage(DailyUsageRow{Date: "2026-12-20", InputTokens: 1, OutputTokens: 1,
		TotalTokens: 2, Requests: 1}); err != nil {
		t.Fatalf("写池 UpsertDailyUsage: %v", err)
	}
}

// TestStatsAggregatesBothPools 钉住 Stats 双池求和语义（MaxOpenConnections
// = 写池 1 + 读池规模；WaitDuration 全局累计语义不变）。
func TestStatsAggregatesBothPools(t *testing.T) {
	d, err := openDB(filepath.Join(t.TempDir(), "monitor.db"), 3, nil)
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	st := d.Stats()
	if st.MaxOpenConnections != 1+3 {
		t.Errorf("MaxOpenConnections = %d, want 4（写1+读3）", st.MaxOpenConnections)
	}
}

// ---------------------------------------------------------------------------
// 失败行为：连接失败 / db busy / 提交失败注入
// ---------------------------------------------------------------------------

// TestOpenBadPathFails 连接失败面：父路径是普通文件时 MkdirAll 失败，
// Open 必须报错而非带病返回。
func TestOpenBadPathFails(t *testing.T) {
	dir := t.TempDir()
	fileAsDir := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(fileAsDir, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(filepath.Join(fileAsDir, "monitor.db")); err == nil {
		t.Fatal("父路径为文件时 Open 应失败")
	}
	if _, err := Open(dir); err == nil {
		t.Fatal("路径为目录时 Open 应失败")
	}
}

// TestDbBusyWriteLockTimeout 并发写锁（db busy）：外部连接持有写事务时，
// 本库写操作等待 busy_timeout（5s）后报 locked——连接级 busy_timeout 生效。
func TestDbBusyWriteLockTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("短测模式跳过 5s busy 等待")
	}
	path := filepath.Join(t.TempDir(), "monitor.db")
	d, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	// 外部独立连接持有写事务（不释放 → 写锁被占）。
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open raw: %v", err)
	}
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	extTx, err := raw.Begin()
	if err != nil {
		t.Fatalf("ext begin: %v", err)
	}
	if _, err := extTx.Exec(`INSERT INTO daily_usage (date, input_tokens, output_tokens, cached_tokens, total_tokens, requests, avg_decode_tok_s)
		VALUES ('2026-12-19', 1, 1, 0, 2, 1, 0)`); err != nil {
		t.Fatalf("ext insert: %v", err)
	}

	start := time.Now()
	err = d.UpsertDailyUsage(DailyUsageRow{Date: "2026-12-20", InputTokens: 1, OutputTokens: 1,
		TotalTokens: 2, Requests: 1})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("写锁被外部事务持有时写操作应超时失败")
	}
	if !strings.Contains(err.Error(), "locked") {
		t.Errorf("busy 错误 = %v, 期望含 locked", err)
	}
	if elapsed < 4*time.Second {
		t.Errorf("等待时长 = %v, 期望接近 busy_timeout 5s（连接级生效）", elapsed)
	}
	_ = extTx.Rollback()
}

// TestCommitFailureInjection 提交失败注入（commitHook）：第 1 次事务 Commit
// 返回错误 → 调用方拿到错误且数据未落库（defer Rollback 路径）；重试成功。
func TestCommitFailureInjection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "monitor.db")
	// failAt=2：Open 的迁移版本戳事务消耗第 1 次提交（迁移已事务化），
	// 注入点落在测试的首次 CommitRequests 上。
	d, err := openDB(path, 2, &commitHook{failAt: 2})
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	rows := []RequestLogRow{{
		ID: "r1", EngineInstanceID: "inst-1", Model: "m1",
		StartedAt: time.Now().UnixMilli(), Status: "completed",
		InputTokens: 10, OutputTokens: 5, CachedTokens: 0, TotalTokens: 15, DurationMs: 100,
	}}
	if err := d.CommitRequests(rows, nil); err == nil {
		t.Fatal("注入的提交失败应使 CommitRequests 报错")
	} else if !strings.Contains(err.Error(), "注入的提交失败") {
		t.Errorf("错误 = %v, 期望注入失败", err)
	}
	if n := countTable(t, d, "request_log"); n != 0 {
		t.Errorf("提交失败后行数 = %d, want 0（回滚）", n)
	}
	// 钩子已消耗 → 重试成功。
	if err := d.CommitRequests(rows, nil); err != nil {
		t.Fatalf("重试 CommitRequests: %v", err)
	}
	if n := countTable(t, d, "request_log"); n != 1 {
		t.Errorf("重试后行数 = %d, want 1", n)
	}
}

// ---------------------------------------------------------------------------
// 失败行为：ctx 取消 / 互斥 / 退出释放
// ---------------------------------------------------------------------------

// TestCleanupContextCancelResumable ctx 取消中断批量清理：已提交批次保留，
// 返回包装 ErrCleanupCancelled；重试（无取消）续删完成。
func TestCleanupContextCancelResumable(t *testing.T) {
	d := openTestDB(t)
	// 种子：retentionBatchSize(2000) × 3 的过期明细，确保至少 4 批。
	base := time.Now().AddDate(0, 0, -60)
	batch := make([]RequestLogRow, 0, 6000)
	for i := 0; i < 6000; i++ {
		batch = append(batch, RequestLogRow{
			ID:               "old-" + itoa(i),
			EngineInstanceID: "inst-1", Model: "m1",
			StartedAt: base.Add(time.Duration(i) * time.Second).UnixMilli(), Status: "completed",
			InputTokens: 1, OutputTokens: 1, TotalTokens: 2, DurationMs: 1,
		})
	}
	if err := d.InsertRequests(batch); err != nil {
		t.Fatalf("seed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	var seen int
	err := d.CleanupExpiredContext(ctx, 30, 366, time.Now(), func(processed int64) {
		seen++
		if processed >= int64(2*retentionBatchSize) {
			cancel() // 前两批完成后取消
		}
	})
	if !errors.Is(err, ErrCleanupCancelled) {
		t.Fatalf("取消后错误 = %v, 期望 ErrCleanupCancelled", err)
	}
	if seen == 0 {
		t.Error("进度回调未触发")
	}
	mid := countTable(t, d, "request_log")
	if mid == 0 || mid == 6000 {
		t.Errorf("取消后剩余 = %d, 期望部分删除（0<n<6000）", mid)
	}
	// 重试续删完成。
	if err := d.CleanupExpired(30, 366, time.Now()); err != nil {
		t.Fatalf("重试清理: %v", err)
	}
	if n := countTable(t, d, "request_log"); n != 0 {
		t.Errorf("重试后剩余 = %d, want 0", n)
	}
}

// TestCleanupMutexSerializes 重复清理任务互斥（契约 §1）：并发触发串行化，
// 两个清理都成功且最终状态一致。
func TestCleanupMutexSerializes(t *testing.T) {
	d := openTestDB(t)
	base := time.Now().AddDate(0, 0, -60)
	batch := make([]RequestLogRow, 0, 4000)
	for i := 0; i < 4000; i++ {
		batch = append(batch, RequestLogRow{
			ID: itoa(i), EngineInstanceID: "inst-1", Model: "m1",
			StartedAt: base.Add(time.Duration(i) * time.Second).UnixMilli(), Status: "completed",
			InputTokens: 1, OutputTokens: 1, TotalTokens: 2, DurationMs: 1,
		})
	}
	if err := d.InsertRequests(batch); err != nil {
		t.Fatalf("seed: %v", err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs[idx] = d.CleanupExpired(30, 366, time.Now())
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("并发清理 %d: %v", i, err)
		}
	}
	if n := countTable(t, d, "request_log"); n != 0 {
		t.Errorf("并发清理后剩余 = %d, want 0", n)
	}
}

// TestCloseReleasesBothPools 退出释放：Close 后双池均关闭，后续操作报错
// （Rows/Stmt/Conn/Tx 路径统一经池报错，无悬挂连接）。
func TestCloseReleasesBothPools(t *testing.T) {
	d := openTestDB(t)
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := d.Aggregate(0, 1<<62); err == nil {
		t.Error("Close 后读应失败")
	}
	if err := d.UpsertDailyUsage(DailyUsageRow{Date: "2026-12-20"}); err == nil {
		t.Error("Close 后写应失败")
	}
	if _, err := d.db.Begin(); err == nil {
		t.Error("Close 后 Begin 应失败")
	}
}

// ---------------------------------------------------------------------------
// 清空全量六保证（契约 §1「清空后」清单）
// ---------------------------------------------------------------------------

// TestClearAllSixGuarantees 清空全量后的六保证：
//  1. 旧数据不复活（去重水位推进）；
//  2. 引擎累计不重灌（基线重基到当前累计值，同值重放零增量）；
//  3. 新增正常计入（重基后新总量照常计增量）；
//  4. 清理期数据归属明确（Deleted 计数 + 检查点 updated_at = 清理时刻）；
//  5. 重启一致（关闭重开后检查点/聚合状态不变）；
//  6. 他连接刷新（清空前持有的读连接在清空后看到新状态）。
func TestClearAllSixGuarantees(t *testing.T) {
	d := openCleanupTestDB(t)
	now := time.Now()
	nowMS := now.UnixMilli()

	// 通道A首观测基线 = totalsA。
	totalsA := ChannelATotals{Requests: 100, Prompt: 5000, Cached: 500, Written: 1000, PromptMS: 2000, DecodeMS: 3000}
	applySample(t, d, "inst-1", nowMS-60_000, totalsA)
	// 旧明细 + 旧聚合（清理目标）。
	seedRequestRow(t, d, "old-1", 10, 1, 100, 50, 0)
	seedRequestRow(t, d, "old-2", 10, 2, 200, 80, 10)
	seedDailyRow(t, d, localDayStr(10), 300)

	// 保证 6 前置：清空前持有读池连接。
	ctx := context.Background()
	readConn, err := d.rd.Conn(ctx)
	if err != nil {
		t.Fatalf("read conn: %v", err)
	}
	defer readConn.Close()
	var beforeCount int64
	if err := readConn.QueryRowContext(ctx, `SELECT COUNT(*) FROM request_log`).Scan(&beforeCount); err != nil {
		t.Fatalf("before count: %v", err)
	}
	if beforeCount != 2 {
		t.Fatalf("前置明细数 = %d, want 2", beforeCount)
	}

	// 清空：引擎累计可得（totalsA）+ 去重水位 99。
	res, err := d.CleanupUsage(CleanupTypeAll, CleanupScopeAll, now, CleanupOptions{
		EngineTotals: &totalsA, RequestSeqWatermark: 99,
	})
	if err != nil {
		t.Fatalf("CleanupUsage(all): %v", err)
	}

	// 保证 4：清理期数据归属明确——Deleted 与实际种子一致。
	if res.Deleted.Requests != 2 || res.Deleted.DailyRows != 1 {
		t.Errorf("Deleted = %+v, want requests=2 daily=1", res.Deleted)
	}
	cp := mustCheckpoint(t, d, "inst-1")
	if cp.LastRequestIDSeq != 99 {
		t.Errorf("保证1 去重水位 = %d, want 99（旧请求不复活）", cp.LastRequestIDSeq)
	}
	if cp.UpdatedAt != nowMS {
		t.Errorf("保证4 检查点 updated_at = %d, want 清理时刻 %d", cp.UpdatedAt, nowMS)
	}
	if cp.TotalsRequestsAtCheckpoint != totalsA.Requests {
		t.Errorf("保证2 基线未重基到当前累计值: %+v", cp)
	}

	// 保证 6：清空前持有的读连接看到清空后状态（新读事务 = 新 WAL 快照）。
	var afterCount int64
	if err := readConn.QueryRowContext(ctx, `SELECT COUNT(*) FROM request_log`).Scan(&afterCount); err != nil {
		t.Fatalf("after count: %v", err)
	}
	if afterCount != 0 {
		t.Errorf("保证6 他连接未刷新: 清空后读连接仍见 %d 行", afterCount)
	}

	// 保证 2：同值重放（totalsA，采样时刻晚于清理）→ 零增量，不重灌。
	replay := applySample(t, d, "inst-1", nowMS+1000, totalsA)
	if replay.Outcome != OutcomeNoChange {
		t.Errorf("保证2 同值重放 outcome = %q, want no_change", replay.Outcome)
	}
	if row, err := d.DailyRow(time.UnixMilli(nowMS).Format("2006-01-02")); err == nil && row.Requests != 0 {
		t.Errorf("保证2 重放后当日出现非零聚合: %+v", row)
	}

	// 保证 3：新增正常计入——重基后更大的总量照常计增量。
	totalsB := ChannelATotals{Requests: 150, Prompt: 7000, Cached: 700, Written: 1400, PromptMS: 3000, DecodeMS: 4500}
	applied := applySample(t, d, "inst-1", nowMS+2000, totalsB)
	if applied.Outcome != OutcomeApplied {
		t.Fatalf("保证3 outcome = %q, want applied", applied.Outcome)
	}
	day := time.UnixMilli(nowMS + 2000).Format("2006-01-02")
	row, err := d.DailyRow(day)
	if err != nil {
		t.Fatalf("保证3 DailyRow: %v", err)
	}
	// 增量 = B − A：requests 50、prompt 2000、cached 200、written 400。
	if row.Requests != 50 || row.InputTokens != 2000 || row.CachedTokens != 200 {
		t.Errorf("保证3 增量聚合 = (req=%d in=%d cached=%d), want (50/2000/200)",
			row.Requests, row.InputTokens, row.CachedTokens)
	}

	// 保证 5：重启一致——关闭重开后检查点/聚合状态不变。
	// 快照取关闭前最新状态（含保证3 的 totalsB 推进）。
	cpBefore := mustCheckpoint(t, d, "inst-1")
	path := d.Path()
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	d2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = d2.Close() })
	cp2 := mustCheckpoint(t, d2, "inst-1")
	if cp2.LastRequestIDSeq != cpBefore.LastRequestIDSeq || cp2.Generation != cpBefore.Generation ||
		cp2.TotalsRequestsAtCheckpoint != cpBefore.TotalsRequestsAtCheckpoint ||
		cp2.TotalsPromptAtCheckpoint != cpBefore.TotalsPromptAtCheckpoint {
		t.Errorf("保证5 重启后检查点不一致: %+v vs %+v", cp2, cpBefore)
	}
	row2, err := d2.DailyRow(day)
	if err != nil {
		t.Fatalf("保证5 重启后 DailyRow: %v", err)
	}
	if row2.Requests != row.Requests || row2.InputTokens != row.InputTokens {
		t.Errorf("保证5 重启后聚合不一致: %+v vs %+v", row2, row)
	}
}

// ---------------------------------------------------------------------------
// 诊断钩子
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// 迁移事务安全（契约 §7）
// ---------------------------------------------------------------------------

// TestMigrationFailureRollback 迁移失败回滚：在版本戳（schema_version INSERT）
// 注入失败 → 升级事务整体回滚（旧结构保持、版本不升、备份已先行）；移除
// 注入后重开即幂等完成迁移。
func TestMigrationFailureRollback(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "legacy.db")
	// 手工 v1 库（与 TestSchemaV1ToV3Migration 同构）+ schema_version 触发器
	// 注入（版本戳走 INSERT 路径：cur=0）。
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open legacy: %v", err)
	}
	if _, err := raw.Exec(`
		CREATE TABLE daily_usage (
			date TEXT PRIMARY KEY,
			input_tokens INTEGER NOT NULL,
			output_tokens INTEGER NOT NULL,
			cached_tokens INTEGER NOT NULL,
			total_tokens INTEGER NOT NULL,
			requests INTEGER NOT NULL,
			avg_decode_tok_s REAL NOT NULL
		);
		CREATE TABLE request_log (
			id TEXT PRIMARY KEY,
			engine_instance_id TEXT NOT NULL,
			model TEXT NOT NULL,
			started_at INTEGER NOT NULL,
			ended_at INTEGER,
			status TEXT NOT NULL,
			input_tokens INTEGER NOT NULL,
			output_tokens INTEGER NOT NULL,
			cached_tokens INTEGER NOT NULL,
			prefill_tokens INTEGER,
			total_tokens INTEGER NOT NULL,
			duration_ms INTEGER NOT NULL,
			decode_tok_s REAL,
			finish_reason TEXT
		);
		INSERT INTO daily_usage (date, input_tokens, output_tokens, cached_tokens, total_tokens, requests, avg_decode_tok_s)
		VALUES ('2026-12-19', 1000, 500, 300, 1500, 2, 150.0);
		CREATE TABLE schema_version (
			id      INTEGER PRIMARY KEY CHECK (id = 1),
			version INTEGER NOT NULL
		);
		CREATE TRIGGER fail_stamp BEFORE INSERT ON schema_version
		BEGIN SELECT RAISE(ABORT, '注入的迁移失败'); END;
	`); err != nil {
		t.Fatalf("seed legacy: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close legacy: %v", err)
	}

	if _, err := Open(path); err == nil {
		t.Fatal("注入失败的迁移应报错")
	}

	// 回滚验证：daily_usage 仍是 v1 结构（无 completeness），版本行未写入。
	raw2, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("reopen legacy: %v", err)
	}
	defer raw2.Close()
	cols, err := raw2.Query(`SELECT name FROM pragma_table_info('daily_usage')`)
	if err != nil {
		t.Fatalf("pragma: %v", err)
	}
	hasCompleteness := false
	for cols.Next() {
		var name string
		if err := cols.Scan(&name); err != nil {
			t.Fatal(err)
		}
		if name == "completeness" {
			hasCompleteness = true
		}
	}
	cols.Close()
	if hasCompleteness {
		t.Error("迁移回滚后 daily_usage 不应有 completeness 列")
	}
	var version int
	err = raw2.QueryRow(`SELECT version FROM schema_version WHERE id = 1`).Scan(&version)
	if err != sql.ErrNoRows {
		t.Errorf("回滚后版本行 = %v (err %v), want 无行", version, err)
	}

	// 移除注入 → 重开幂等完成迁移（备份已先行且不被覆盖）。
	if _, err := raw2.Exec(`DROP TRIGGER fail_stamp`); err != nil {
		t.Fatal(err)
	}
	if err := raw2.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Open(path)
	if err != nil {
		t.Fatalf("reopen after fix: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if v, err := db.SchemaVersion(); err != nil || v != 3 {
		t.Errorf("修复后版本 = %d (err %v), want 3", v, err)
	}
	row, err := db.DailyRow("2026-12-19")
	if err != nil {
		t.Fatalf("迁移后 DailyRow: %v", err)
	}
	if row.InputTokens != 1000 || row.Completeness != "complete" {
		t.Errorf("迁移后 legacy 行 = %+v", row)
	}
	if _, err := os.Stat(filepath.Join(dir, "backups", "legacy-pre-phase3.5.db")); err != nil {
		t.Errorf("迁移备份缺失: %v", err)
	}
}

// TestDiagnosticsHook 诊断分段计时（契约 §1）：启用时收集 aggregate/
// first_recorded 分段；注销后不再上报（默认关闭零输出）。
func TestDiagnosticsHook(t *testing.T) {
	d := openTestDB(t)
	var mu sync.Mutex
	var events []StorageOpTiming
	d.SetDiagnostics(func(tim StorageOpTiming) {
		mu.Lock()
		events = append(events, tim)
		mu.Unlock()
	})
	if _, err := d.Aggregate(0, 1<<62); err != nil {
		t.Fatalf("Aggregate: %v", err)
	}
	if _, err := d.FirstRecordedAt(); err != nil {
		t.Fatalf("FirstRecordedAt: %v", err)
	}
	d.SetDiagnostics(nil)
	if _, err := d.Aggregate(0, 1<<62); err != nil {
		t.Fatalf("Aggregate after off: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	ops := map[string]int{}
	for _, e := range events {
		ops[e.Op]++
		if e.StmtExec < 0 || e.RowsScan < 0 || e.ConnWait < 0 {
			t.Errorf("分段耗时为负: %+v", e)
		}
	}
	if ops["aggregate"] != 1 {
		t.Errorf("aggregate 事件 = %d, want 1（注销后不再上报）", ops["aggregate"])
	}
	if ops["first_recorded"] != 1 {
		t.Errorf("first_recorded 事件 = %d, want 1", ops["first_recorded"])
	}
}

// itoa 测试辅助：非负整数转字符串（避免引入 strconv 到测试文件的额外关注点）。
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
