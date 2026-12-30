// querycount_test.go — SQLite 语句计数钩子测试（v1.0.2 任务书 §12）。
// 验证：计数随语句执行递增、ResetQueryCount 归零、事务内语句同样计数、
// prepared 语句不重复计数。全部 t.TempDir() 临时库。
package storage

import (
	"path/filepath"
	"testing"
	"time"
)

func TestQueryCountTracksStatements(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "monitor.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	// Open 阶段执行了建表/PRAGMA 语句——归零后只计测试自身的语句。
	db.ResetQueryCount()
	if db.QueryCount() != 0 {
		t.Fatalf("ResetQueryCount 后计数 = %d, want 0", db.QueryCount())
	}

	// 单语句读：Aggregate = 1 次 SELECT。
	from, to, err := dayRangeMS("2026-12-20")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Aggregate(from, to); err != nil {
		t.Fatal(err)
	}
	if n := db.QueryCount(); n != 1 {
		t.Errorf("Aggregate 后计数 = %d, want 1", n)
	}

	// 分页读：COUNT + SELECT = 2 次。
	if _, err := db.DailyPage("2026-12-01", "2026-12-31", 1, 14, "date", "desc"); err != nil {
		t.Fatal(err)
	}
	if n := db.QueryCount(); n != 3 {
		t.Errorf("DailyPage 后计数 = %d, want 3", n)
	}

	// 单语句写：RecordGap = 1 次 INSERT。
	if _, err := db.RecordGap("monitor_restart", "inst-1", "2026-12-20", 0, 0, 0, "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := db.QueryCount(); n != 4 {
		t.Errorf("RecordGap 后计数 = %d, want 4", n)
	}

	// 归零。
	db.ResetQueryCount()
	if db.QueryCount() != 0 {
		t.Errorf("ResetQueryCount 后计数 = %d, want 0", db.QueryCount())
	}
}

// TestQueryCountTransactionStatements 验证事务内语句计数：
// RefreshDailyUsage(1 天) 发出 28 条语句——1 SELECT(明细) + 1 COUNT(缺口)
// + 1 INSERT(日行) + 1 DELETE(小时桶) + 24 INSERT(小时桶)。
// 事务语句经 driver.Tx 执行（不经连接层），必须同样计入。
func TestQueryCountTransactionStatements(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "monitor.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	rows := []RequestLogRow{{
		ID: "q-1", EngineInstanceID: "inst-1", Model: "m1",
		StartedAt: localDayMS(0, 10), Status: "completed",
		InputTokens: 10, OutputTokens: 5, TotalTokens: 15, DurationMs: 100,
	}}
	if err := db.InsertRequests(rows); err != nil {
		t.Fatal(err)
	}
	db.ResetQueryCount()
	if err := db.RefreshDailyUsage([]string{localDayStr(0)}); err != nil {
		t.Fatal(err)
	}
	const want = 1 + 1 + 1 + 1 + 24 // 明细SELECT + 缺口COUNT + 日行INSERT + 桶DELETE + 24桶INSERT
	if n := db.QueryCount(); n != want {
		t.Errorf("RefreshDailyUsage 计数 = %d, want %d（事务内语句须计数）", n, want)
	}
}

// TestQueryCountPerDatabaseIsolated 验证计数器按库隔离（mock.db 与 monitor.db
// 互不影响——E2E 基准分别度量两个库）。
func TestQueryCountPerDatabaseIsolated(t *testing.T) {
	dir := t.TempDir()
	dbA, err := Open(filepath.Join(dir, "a.db"))
	if err != nil {
		t.Fatalf("Open a: %v", err)
	}
	t.Cleanup(func() { _ = dbA.Close() })
	dbB, err := Open(filepath.Join(dir, "b.db"))
	if err != nil {
		t.Fatalf("Open b: %v", err)
	}
	t.Cleanup(func() { _ = dbB.Close() })
	dbA.ResetQueryCount()
	dbB.ResetQueryCount()

	from, to, _ := dayRangeMS("2026-12-20")
	if _, err := dbA.Aggregate(from, to); err != nil {
		t.Fatal(err)
	}
	if dbA.QueryCount() != 1 {
		t.Errorf("dbA 计数 = %d, want 1", dbA.QueryCount())
	}
	if dbB.QueryCount() != 0 {
		t.Errorf("dbB 计数 = %d, want 0（计数器须按库隔离）", dbB.QueryCount())
	}
}
