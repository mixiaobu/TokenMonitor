// indexes_test.go — v1.0.6 索引注册表测试：DDL 在 Open 时幂等应用，
// 旧用户库下次启动自动补齐（healing 语义，phase3.5 先例）。
package storage

import (
	"testing"
)

// TestIndexDDLApplied 验证注册表落地：idx_request_log_model_started 在首次
// Open 后存在于 sqlite_master，且二次 Open（CREATE INDEX IF NOT EXISTS）幂等
// 不报错、不重复建。模型过滤查询（RequestLogPage modelFilter）功能可用。
func TestIndexDDLApplied(t *testing.T) {
	db := openTestDB(t)

	// 首次 Open 已应用注册表（createSchema → applyIndexDDL）。
	var count int64
	if err := db.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master
		WHERE type = 'index' AND name = 'idx_request_log_model_started'`).Scan(&count); err != nil {
		t.Fatalf("query sqlite_master: %v", err)
	}
	if count != 1 {
		t.Fatalf("idx_request_log_model_started 存在数 = %d, want 1", count)
	}

	// 二次 Open：幂等（IF NOT EXISTS 不报错、不重复）。
	db2 := openTestDBAt(t, db.Path())
	if err := db2.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master
		WHERE type = 'index' AND name = 'idx_request_log_model_started'`).Scan(&count); err != nil {
		t.Fatalf("second Open query: %v", err)
	}
	if count != 1 {
		t.Errorf("二次 Open 后存在数 = %d, want 1（幂等）", count)
	}

	// 功能验证：模型过滤分页可用（索引由 planner 选用，B 已 EXPLAIN 审计）。
	rows := []RequestLogRow{
		{ID: "ix1", EngineInstanceID: "i1", Model: "model-a", StartedAt: 1000,
			Status: "completed", InputTokens: 10, OutputTokens: 5, CachedTokens: 2, TotalTokens: 15, DurationMs: 100},
		{ID: "ix2", EngineInstanceID: "i1", Model: "model-b", StartedAt: 2000,
			Status: "completed", InputTokens: 20, OutputTokens: 10, CachedTokens: 4, TotalTokens: 30, DurationMs: 200},
	}
	if err := db.InsertRequests(rows); err != nil {
		t.Fatalf("InsertRequests: %v", err)
	}
	paged, err := db.RequestLogPage("", "", 1, 10, "started_at", "desc", "model-a", "")
	if err != nil {
		t.Fatalf("RequestLogPage(model-a): %v", err)
	}
	if paged.Total != 1 || len(paged.Items) != 1 || paged.Items[0].ID != "ix1" {
		t.Errorf("模型过滤分页 = total %d items %+v, want 1 条 ix1", paged.Total, paged.Items)
	}
}
