package app

// §15 更新与数据兼容:隔离升级测试。
//
// 模拟「旧版(0.1.0 时代)→ 1.0.0」的真实升级路径:用户只关闭旧进程、
// 替换 EXE,数据目录 %APPDATA%\TokenMonitor 原样保留。本测试把旧产物
// (旧格式 config.json + v2 schema 的 monitor.db + 窗口状态)放进临时目录,
// 用 1.0.0 的代码路径(config.NewStore().Load + storage.Open)打开,断言:
//   - 配置:用户设置全部保留,about.version 被强制刷成 1.0.0,未知字段忽略;
//   - 数据库:v2→v3 迁移后旧行完整、v3 新列取诚实默认值、迁移幂等、
//     迁移后的 schema 可继续写入;
//   - 窗口状态:旧文件可加载(新键缺失时零值兼容)。
// 全部落在 t.TempDir(),绝不触碰正式数据目录。

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"tokenmonitor/internal/config"
	"tokenmonitor/internal/storage"
)

// oldConfigJSON 是 0.1.0 时代 config.json 的最小忠实形态:about.version
// 还是 0.1.0,且故意带一个 1.0.0 不认识的字段(前向兼容:必须被忽略)。
const oldConfigJSON = `{
  "demo_mode": true,
  "engine": {"type": "basalt", "base_url": "http://127.0.0.1:8080"},
  "collection": {
    "engine_interval_ms": 750,
    "hardware_interval_ms": 3000,
    "slots_interval_ms": 500,
    "request_retention_days": 14,
    "history_retention_days": 90
  },
  "network": {"port": 9191, "bind_address": "127.0.0.1"},
  "appearance": {"theme": "dark"},
  "about": {"name": "TokenMonitor", "version": "0.1.0", "data_dir": "IGNORED"},
  "api_key": "sk-old-key",
  "field_from_a_future_version": 42
}`

// oldMonitorDBDDL 手工搭一个 v2 schema 的 monitor.db(与 phase35_test 的
// v2DDL 同形,精简到本测试关心的表),每表都有旧数据。
const oldMonitorDBDDL = `
CREATE TABLE schema_version (id INTEGER PRIMARY KEY CHECK (id = 1), version INTEGER NOT NULL);
INSERT INTO schema_version (id, version) VALUES (1, 2);
CREATE TABLE daily_usage (
  date TEXT PRIMARY KEY, input_tokens INTEGER NOT NULL, output_tokens INTEGER NOT NULL,
  cached_tokens INTEGER NOT NULL, total_tokens INTEGER NOT NULL, requests INTEGER NOT NULL,
  avg_decode_tok_s REAL NOT NULL, completeness TEXT NOT NULL DEFAULT 'complete',
  gap_count INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE request_log (
  id TEXT PRIMARY KEY, engine_instance_id TEXT NOT NULL, model TEXT NOT NULL,
  started_at INTEGER NOT NULL, ended_at INTEGER, status TEXT NOT NULL,
  input_tokens INTEGER NOT NULL, output_tokens INTEGER NOT NULL, cached_tokens INTEGER NOT NULL,
  prefill_tokens INTEGER, total_tokens INTEGER NOT NULL, duration_ms INTEGER NOT NULL,
  decode_tok_s REAL, finish_reason TEXT, ttft_ms REAL
);
CREATE TABLE collector_checkpoints (
  instance_id TEXT PRIMARY KEY, last_request_id_seq INTEGER NOT NULL,
  totals_requests_at_checkpoint INTEGER NOT NULL, totals_prompt_at_checkpoint INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
INSERT INTO daily_usage (date, input_tokens, output_tokens, cached_tokens, total_tokens, requests, avg_decode_tok_s, completeness, gap_count)
VALUES ('2026-12-19', 1000, 500, 300, 1500, 2, 150.0, 'complete', 0);
INSERT INTO request_log (id, engine_instance_id, model, started_at, ended_at, status, input_tokens, output_tokens, cached_tokens, prefill_tokens, total_tokens, duration_ms, decode_tok_s, finish_reason, ttft_ms)
VALUES ('legacy1', 'inst-1', 'm1', 1797000000000, 1797000005000, 'completed', 1000, 500, 300, NULL, 1500, 5000, 150.0, 'stop', 42.0);
INSERT INTO collector_checkpoints (instance_id, last_request_id_seq, totals_requests_at_checkpoint, totals_prompt_at_checkpoint, updated_at)
VALUES ('inst-1', 5, 100, 1000, 1797000000000);
`

// TestUpgradeCompatOldDataToV100 是 §15 的验收测试(见文件头)。
func TestUpgradeCompatOldDataToV100(t *testing.T) {
	dir := t.TempDir()

	// ---- 旧产物落盘 ----
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(oldConfigJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	monPath := filepath.Join(dir, "monitor.db")
	raw, err := sql.Open("sqlite", monPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	if _, err := raw.Exec(oldMonitorDBDDL); err != nil {
		t.Fatalf("seed v2 monitor.db: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw: %v", err)
	}
	// mock.db 旧文件存在即可(空库,Open 自建 schema)。
	mockPath := filepath.Join(dir, "mock.db")
	if db, err := storage.Open(mockPath); err != nil {
		t.Fatalf("open mock.db: %v", err)
	} else if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// 窗口状态:1.0.0 新文件,旧版本没有 → 缺失降级路径也顺带覆盖。
	wsPath := filepath.Join(dir, windowStateFile)
	if err := saveWindowState(wsPath, WindowState{X: 10, Y: 20, Width: 1024, Height: 768, DPI: 96}); err != nil {
		t.Fatal(err)
	}

	// ---- 「替换 EXE」:1.0.0 代码路径打开旧目录 ----

	// 配置:加载成功、用户设置保留、版本强制 1.0.0、API key 保留。
	store := config.NewStore(dir)
	settings, err := store.Load()
	if err != nil {
		t.Fatalf("Load old config: %v", err)
	}
	if settings.About.Version != "1.0.3" {
		t.Errorf("About.Version = %q, want 1.0.3(必须随二进制,不被旧配置覆盖)", settings.About.Version)
	}
	// 旧配置 demo_mode=true 升级后回到真实采集模式:config.Load 归一化为
	// false 并写回磁盘(正式版已移除演示模式,字段仅为兼容保留)。
	if settings.DemoMode {
		t.Error("demo_mode=true 应在加载时归一化为 false(真实采集)")
	}
	if settings.Engine.BaseURL != "http://127.0.0.1:8080" {
		t.Errorf("engine.base_url = %q, 旧值丢失", settings.Engine.BaseURL)
	}
	if settings.Collection.EngineIntervalMS != 750 || settings.Appearance.Theme != "dark" || settings.Network.Port != 9191 {
		t.Errorf("collection/appearance/network 旧值丢失: %+v", settings)
	}
	if store.APIKey() != "sk-old-key" {
		t.Error("api_key 丢失")
	}
	if settings.About.DataDir != dir {
		t.Errorf("data_dir = %q, want %q(加载时必须重定向到实际目录)", settings.About.DataDir, dir)
	}

	// 数据库:v2→v3 迁移,旧数据完整。
	db, err := storage.Open(monPath)
	if err != nil {
		t.Fatalf("Open monitor.db (migrate): %v", err)
	}
	defer db.Close()
	if v, err := db.SchemaVersion(); err != nil || v != 3 {
		t.Fatalf("SchemaVersion = %d (err %v), want 3", v, err)
	}
	row, err := db.DailyRow("2026-12-19")
	if err != nil {
		t.Fatalf("DailyRow after migration: %v", err)
	}
	if row.InputTokens != 1000 || row.OutputTokens != 500 || row.CachedTokens != 300 ||
		row.TotalTokens != 1500 || row.Requests != 2 || row.AvgDecodeTokS != 150.0 {
		t.Errorf("v2 daily row 被迁移破坏: %+v", row)
	}
	if row.PrefillTokens != nil {
		t.Errorf("v3 prefill 列应为 NULL(未跟踪),got %d", *row.PrefillTokens)
	}
	cp, err := db.GetCheckpoint("inst-1")
	if err != nil {
		t.Fatalf("GetCheckpoint after migration: %v", err)
	}
	if cp.LastRequestIDSeq != 5 || cp.TotalsRequestsAtCheckpoint != 100 || cp.TotalsPromptAtCheckpoint != 1000 {
		t.Errorf("v2 checkpoint 被迁移破坏: %+v", cp)
	}
	if cp.TotalsCachedAtCheckpoint != 0 || cp.TotalsWrittenAtCheckpoint != 0 ||
		cp.TotalsPromptMSAtCheckpoint != 0 || cp.TotalsDecodeMSAtCheckpoint != 0 || cp.Generation != 0 {
		t.Errorf("v3 checkpoint 新列应取 0(未跟踪),got %+v", cp)
	}
	agg, err := db.Aggregate(1796990000000, 1797010000000)
	if err != nil {
		t.Fatalf("Aggregate: %v", err)
	}
	if agg.RequestCount != 1 || agg.InputTokens != 1000 || agg.TotalTokens != 1500 {
		t.Errorf("v2 request_log 行丢失/变形: %+v", agg)
	}

	// 迁移幂等:第二次 Open(模拟再次启动)仍是 v3,数据不变。
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db2, err := storage.Open(monPath)
	if err != nil {
		t.Fatalf("reopen monitor.db: %v", err)
	}
	defer db2.Close()
	if v, err := db2.SchemaVersion(); err != nil || v != 3 {
		t.Fatalf("reopen SchemaVersion = %d (err %v), want 3", v, err)
	}
	if row2, err := db2.DailyRow("2026-12-19"); err != nil || row2.TotalTokens != 1500 {
		t.Errorf("reopen 后数据变化: %+v (err %v)", row2, err)
	}

	// 迁移后的 schema 可继续写入(1.0.0 正常运行路径)。
	if err := db2.UpsertDailyUsage(storage.DailyUsageRow{
		Date: "2026-12-29", InputTokens: 10, OutputTokens: 20, CachedTokens: 0,
		TotalTokens: 30, Requests: 1,
	}); err != nil {
		t.Fatalf("post-migration write: %v", err)
	}
	if row3, err := db2.DailyRow("2026-12-29"); err != nil || row3.TotalTokens != 30 {
		t.Errorf("post-migration readback: %+v (err %v)", row3, err)
	}

	// 窗口状态:1.0.0 的文件正常加载;缺失/损坏由 windowstate_test 覆盖。
	if st, ok := loadWindowState(wsPath); !ok || st.Width != 1024 || st.Height != 768 {
		t.Errorf("window-state load = %+v (ok %v)", st, ok)
	}
}

// TestUpgradeCompatNoWindowStateFallsBack 覆盖「旧版本升级后没有
// window-state.json」的路径:加载降级为默认几何,不报错。
func TestUpgradeCompatNoWindowStateFallsBack(t *testing.T) {
	dir := t.TempDir()
	if _, ok := loadWindowState(filepath.Join(dir, windowStateFile)); ok {
		t.Error("missing window-state.json should degrade to defaults (ok=false)")
	}
	// 配置目录无 config.json 时 Load 自建默认文件(全新安装路径)。
	store := config.NewStore(dir)
	settings, err := store.Load()
	if err != nil {
		t.Fatalf("Load fresh dir: %v", err)
	}
	if settings.About.Version != "1.0.3" {
		t.Errorf("fresh install About.Version = %q, want 1.0.3", settings.About.Version)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json")); err != nil {
		t.Errorf("fresh install should create config.json: %v", err)
	}
}
