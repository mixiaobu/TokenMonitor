// phase3.go — usage-accounting persistence (freeze doc
// docs/PHASE3-ACCOUNTING-FREEZE.md §5): schema migration, gap ledger,
// hourly rollups, engine-instance registry, collector checkpoints.
//
// (contract docs/PHASE3.5-CONTRACT.md §2) raises the schema to
// version 3: channel-A checkpoint baseline columns, prefill_tokens on the
// aggregate tables, the request_content side table, and a pre-migration
// consistency backup.
package storage

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	sqlitedrv "modernc.org/sqlite"

	"tokenmonitor/internal/model"
)

// schemaVersionCurrent is the schema version this build expects.
// 1 = phase-2 baseline (daily_usage/request_log), 2 = phase-3 accounting
// (completeness/gap_count/ttft_ms columns, usage_hourly, engine_instances,
// collector_checkpoints, usage_gaps tables), 3 = phase-3.5 dual-channel
// statistics (contract PHASE3.5-CONTRACT.md §2: collector_checkpoints
// channel-A baseline columns + generation, daily_usage/usage_hourly
// prefill_tokens, request_content side table).
const schemaVersionCurrent = 3

// prePhase35BackupSuffix names the pre-migration consistency backup stored
// under <db dir>/backups/ (contract §2 "迁移前一致性备份").
const prePhase35BackupSuffix = "-pre-phase3.5.db"

// migrate upgrades an existing database in place. New databases are created
// with the full phase-3 schema by createSchema (the schema constant), so for
// them migrate only stamps the version. For legacy databases it detects
// missing columns via PRAGMA table_info and ALTERs them in — SQLite supports
// ADD COLUMN with defaults, and existing rows take the default (which is
// exactly the pre-phase-3 semantics: completeness 'complete', gap_count 0,
// ttft_ms NULL).
//
// The v2→v3 step (contract §2): before any v3 change runs,
// the database file is snapshotted to backups/<name>-pre-phase3.5.db (never
// overwriting an existing snapshot), then the v3 columns/tables are added
// idempotently. v1→v2→v3 keeps every existing row: the new columns take
// additive defaults (generation 0, prefill NULL = "not tracked before 3.5").
func migrate(db *sql.DB, dbPath string) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS schema_version (
		id      INTEGER PRIMARY KEY CHECK (id = 1),
		version INTEGER NOT NULL
	)`); err != nil {
		return fmt.Errorf("schema_version 表: %w", err)
	}

	// Read the stored version FIRST: the backup decision depends on it, and
	// the backup must capture the pre-migration state.
	var cur int
	err := db.QueryRow(`SELECT version FROM schema_version WHERE id = 1`).Scan(&cur)
	if err == sql.ErrNoRows {
		cur = 0 // pre-phase-2 database (or a database this build just created)
		err = nil
	}
	if err != nil {
		return err
	}

	// 迁移前一致性备份 (contract §2): snapshot before any v3 change. Skipped
	// for databases this build just created (no version row AND no data).
	if cur < schemaVersionCurrent && (cur > 0 || legacyHasData(db)) {
		if err := backupPrePhase35(dbPath); err != nil {
			return err
		}
	}

	// 升级步骤在单事务内执行（契约 §7 迁移事务安全 + 失败回滚）：任一步失败
	// 整体回滚——库保持旧版本/旧结构，修复后重开即幂等重跑。迁移前备份已在
	// 事务之前完成，不受回滚影响。SQLite 的 ALTER/CREATE 均事务安全。
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // 提交后的回滚是 no-op
	if err := applySchemaUpgrades(tx, cur); err != nil {
		return err
	}
	return tx.Commit()
}

// applySchemaUpgrades 在事务内执行全部幂等升级步骤（v1→v3 + 不升版本的
// 加列 healing）。步骤顺序固定：先结构（列/表）后版本戳——版本戳是迁移
// 完成的唯一标志，它落库即代表此前全部步骤已提交。
func applySchemaUpgrades(tx *sql.Tx, cur int) error {
	// daily_usage: completeness + gap_count (freeze doc §5.2).
	has, err := columnNames(tx, "daily_usage")
	if err != nil {
		return err
	}
	if !has["completeness"] {
		if _, err := tx.Exec(`ALTER TABLE daily_usage ADD COLUMN completeness TEXT NOT NULL DEFAULT 'complete'`); err != nil {
			return fmt.Errorf("daily_usage.completeness 迁移: %w", err)
		}
	}
	if !has["gap_count"] {
		if _, err := tx.Exec(`ALTER TABLE daily_usage ADD COLUMN gap_count INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("daily_usage.gap_count 迁移: %w", err)
		}
	}

	// request_log: ttft_ms (nullable; NULL = engine did not report).
	has, err = columnNames(tx, "request_log")
	if err != nil {
		return err
	}
	if !has["ttft_ms"] {
		if _, err := tx.Exec(`ALTER TABLE request_log ADD COLUMN ttft_ms REAL`); err != nil {
			return fmt.Errorf("request_log.ttft_ms 迁移: %w", err)
		}
	}

	// ---- v3: collector_checkpoints channel-A baseline + generation (§2.1).
	// Nullable INTEGER (0/NULL = "not tracked before 3.5"); generation is
	// NOT NULL DEFAULT 0 per contract.
	has, err = columnNames(tx, "collector_checkpoints")
	if err != nil {
		return err
	}
	cpCols := []struct{ name, ddl string }{
		{"totals_cached_at_checkpoint", `ALTER TABLE collector_checkpoints ADD COLUMN totals_cached_at_checkpoint INTEGER`},
		{"totals_written_at_checkpoint", `ALTER TABLE collector_checkpoints ADD COLUMN totals_written_at_checkpoint INTEGER`},
		{"totals_prompt_ms_at_checkpoint", `ALTER TABLE collector_checkpoints ADD COLUMN totals_prompt_ms_at_checkpoint INTEGER`},
		{"totals_decode_ms_at_checkpoint", `ALTER TABLE collector_checkpoints ADD COLUMN totals_decode_ms_at_checkpoint INTEGER`},
		{"generation", `ALTER TABLE collector_checkpoints ADD COLUMN generation INTEGER NOT NULL DEFAULT 0`},
	}
	for _, c := range cpCols {
		if !has[c.name] {
			if _, err := tx.Exec(c.ddl); err != nil {
				return fmt.Errorf("collector_checkpoints.%s 迁移: %w", c.name, err)
			}
		}
	}

	// 待确认基线标记（手动清理「全部」且引擎离线时置位；重连后首轮通道A提交
	// 清零）。幂等加列，不升 schema 版本——v3 库原地兼容，新库经建表+本迁移
	// 同样获得该列。
	has, err = columnNames(tx, "collector_checkpoints")
	if err != nil {
		return err
	}
	if !has["baseline_pending_confirm"] {
		if _, err := tx.Exec(`ALTER TABLE collector_checkpoints ADD COLUMN baseline_pending_confirm INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("collector_checkpoints.baseline_pending_confirm 迁移: %w", err)
		}
	}

	// ---- v3: daily_usage / usage_hourly prefill_tokens (§2.2/§2.3).
	// Nullable: NULL = "not tracked before 3.5" — legacy aggregate rows keep
	// their confirmed values, the new column stays honest.
	for _, table := range []string{"daily_usage", "usage_hourly"} {
		has, err := columnNames(tx, table)
		if err != nil {
			return err
		}
		if !has["prefill_tokens"] {
			if _, err := tx.Exec(`ALTER TABLE ` + table + ` ADD COLUMN prefill_tokens INTEGER`); err != nil {
				return fmt.Errorf("%s.prefill_tokens 迁移: %w", table, err)
			}
		}
	}

	// ---- v3: request_content side table (§2.4). Created here as well as in
	// the schema constant so migrate alone is self-sufficient.
	if _, err := tx.Exec(requestContentDDL); err != nil {
		return fmt.Errorf("request_content 建表: %w", err)
	}

	// ---- v1.0.6 版本位（预留）：B 后续提案若含结构变更（新表/新列），在
	// 此处追加 v4 步骤并把 schemaVersionCurrent 升 4——事务框架已就位。
	// 纯索引新增走 indexes.go 注册表（幂等，不升版本）。

	if cur == 0 {
		_, err := tx.Exec(`INSERT INTO schema_version (id, version) VALUES (1, ?)`, schemaVersionCurrent)
		return err
	}
	if cur < schemaVersionCurrent {
		_, err := tx.Exec(`UPDATE schema_version SET version = ? WHERE id = 1`, schemaVersionCurrent)
		return err
	}
	return nil
}

// requestContentDDL is the phase-3.5 channel-B content side table
// (contract §2.4): same id as the request_log row it belongs to; text
// columns stay out of request_log to protect aggregation/retention/backup.
const requestContentDDL = `CREATE TABLE IF NOT EXISTS request_content (
	id              TEXT PRIMARY KEY,
	model           TEXT,
	output_text     TEXT,
	reasoning_text  TEXT,
	tool_calls_json TEXT,
	created_at      INTEGER
)`

// legacyHasData reports whether the database carries rows that a migration
// must preserve (used to decide whether a backup is worth taking). Query
// errors on missing tables count as "no data" — there is nothing to back up.
func legacyHasData(db *sql.DB) bool {
	for _, table := range []string{"daily_usage", "request_log"} {
		var n int64
		err := db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n)
		if err == nil && n > 0 {
			return true
		}
	}
	return false
}

// backupPrePhase35 用 SQLite 在线备份 API（sqlite3_backup_*）把数据库快照到
// <dir>/backups/<name>-pre-phase3.5.db（契约 §2 迁移前一致性备份，§7「DB 副本
// 用 SQLite 备份 API，禁止仅复制 db 文件忽略 WAL」）。
//
// 选型依据：旧实现先 wal_checkpoint(TRUNCATE) 再复制文件——checkpoint 被并发
// 读事务阻塞时返回 busy，而错误被忽略，WAL 帧未折入主文件，副本可能不完整。
// 备份 API 由 SQLite 引擎自己保证页级一致（WAL-aware），且可在源库正常读写
// 时在线执行。源连接独立于连接池（NewBackup 需要 driver 级 conn）。
// 已存在的备份永不覆盖——快照必须保持迁移前的原始状态，即使后续迁移重跑。
func backupPrePhase35(dbPath string) error {
	dir := filepath.Join(filepath.Dir(dbPath), "backups")
	base := strings.TrimSuffix(filepath.Base(dbPath), filepath.Ext(dbPath))
	dst := filepath.Join(dir, base+prePhase35BackupSuffix)
	if _, err := os.Stat(dst); err == nil {
		return nil // snapshot already exists — keep the original state
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("检查备份 %s: %w", dst, err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建备份目录: %w", err)
	}
	srcConn, err := (&sqlitedrv.Driver{}).Open(dbPath)
	if err != nil {
		return fmt.Errorf("打开待备份数据库 %s: %w", dbPath, err)
	}
	defer srcConn.Close()
	bk, ok := srcConn.(interface {
		NewBackup(dstUri string) (*sqlitedrv.Backup, error)
	})
	if !ok {
		return fmt.Errorf("驱动不支持备份 API: %T", srcConn)
	}
	backup, err := bk.NewBackup(dst)
	if err != nil {
		return fmt.Errorf("初始化备份 %s: %w", dst, err)
	}
	// Step(-1) = 一次拷完全部剩余页；完成时返回 SQLITE_DONE（more=false）。
	if _, err := backup.Step(-1); err != nil {
		_ = backup.Finish()
		return fmt.Errorf("拷贝备份 %s: %w", dst, err)
	}
	if err := backup.Finish(); err != nil {
		return fmt.Errorf("完成备份 %s: %w", dst, err)
	}
	return nil
}

// columnNames returns the set of column names of a table.
func columnNames(q execer, table string) (map[string]bool, error) {
	rows, err := q.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return nil, fmt.Errorf("PRAGMA table_info(%s): %w", table, err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}

// SchemaVersion returns the stored schema version.
func (d *DB) SchemaVersion() (int, error) {
	var v int
	err := d.rd.QueryRow(`SELECT version FROM schema_version WHERE id = 1`).Scan(&v)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return v, err
}

// firstRecordedSQL 是 first_recorded 锚点查询（MIN 走 idx_request_log_started
// 最左叶即可，无全表扫描）。抽常量供诊断路径复用。
const firstRecordedSQL = `SELECT MIN(started_at) FROM request_log`

// FirstRecordedAt returns the unix-ms of the earliest request_log row — the
// "usage recorded since" anchor (freeze doc §5.2). 0 when nothing recorded.
// 诊断（v1.0.6）：钩子启用时走读池显式取连接路径，分段上报
// first_recorded_connwait/_exec/_scan。
func (d *DB) FirstRecordedAt() (int64, error) {
	var ms sql.NullInt64
	if d.diag.Load() == nil {
		if err := d.rd.QueryRow(firstRecordedSQL).Scan(&ms); err != nil {
			return 0, err
		}
		return ms.Int64, nil
	}
	ctx := context.Background()
	conn, connWait, err := d.readConnAcquire(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	t0 := time.Now()
	rows, err := conn.QueryContext(ctx, firstRecordedSQL)
	execDur := time.Since(t0)
	if err != nil {
		d.reportDiag(StorageOpTiming{Op: "first_recorded", ConnWait: connWait, StmtExec: execDur})
		return 0, err
	}
	defer rows.Close()
	var scanDur time.Duration
	var n int64
	err = scanRows(rows, &scanDur, &n, func() error { return rows.Scan(&ms) })
	d.reportDiag(StorageOpTiming{Op: "first_recorded", ConnWait: connWait, StmtExec: execDur, RowsScan: scanDur, Rows: n})
	if err != nil {
		return 0, err
	}
	return ms.Int64, nil
}

// ---------------------------------------------------------------------------
// usage_gaps ledger (freeze doc §4/§5.1)
// ---------------------------------------------------------------------------

// RecordGap records one accounting coverage gap. kind ∈ monitor_restart |
// engine_restart | ring_overflow | counter_reset | timer_miss | unattributed |
// scope_anomaly（v1.0.5 契约 §7.2：窗口增量 cached > prompt 的口径异常标记）.
func (d *DB) RecordGap(kind, instanceID, day string, startTS, endTS, affected int64, note string, now time.Time) (int64, error) {
	res, err := d.db.Exec(`INSERT INTO usage_gaps
		(kind, instance_id, day, start_ts, end_ts, affected_estimate, note, recorded_at)
		VALUES (?,?,?,?,?,?,?,?)`,
		kind, instanceID, day, startTS, endTS, affected, note, now.UnixMilli())
	if err != nil {
		return 0, fmt.Errorf("记录缺口(%s): %w", kind, err)
	}
	return res.LastInsertId()
}

// RecentGaps returns the most recently recorded gaps, newest first.
func (d *DB) RecentGaps(limit int) ([]model.UsageGap, error) {
	rows, err := d.rd.Query(`SELECT id, kind, instance_id, day, start_ts, end_ts,
		affected_estimate, note, recorded_at FROM usage_gaps
		ORDER BY recorded_at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.UsageGap
	for rows.Next() {
		var g model.UsageGap
		if err := rows.Scan(&g.ID, &g.Kind, &g.InstanceID, &g.Day, &g.StartTS, &g.EndTS,
			&g.AffectedEstimate, &g.Note, &g.RecordedAt); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// GapsForDay returns the gaps recorded for one local date.
func (d *DB) GapsForDay(date string) ([]model.UsageGap, error) {
	rows, err := d.rd.Query(`SELECT id, kind, instance_id, day, start_ts, end_ts,
		affected_estimate, note, recorded_at FROM usage_gaps
		WHERE day = ? ORDER BY start_ts`, date)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.UsageGap
	for rows.Next() {
		var g model.UsageGap
		if err := rows.Scan(&g.ID, &g.Kind, &g.InstanceID, &g.Day, &g.StartTS, &g.EndTS,
			&g.AffectedEstimate, &g.Note, &g.RecordedAt); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// gapCountForDayOn counts usage_gaps rows recorded for one date (used inside
// the daily refresh transaction).
func gapCountForDayOn(q execer, date string) (int64, error) {
	var n int64
	err := q.QueryRow(`SELECT COUNT(*) FROM usage_gaps WHERE day = ?`, date).Scan(&n)
	return n, err
}

// CompletenessForRange derives the completeness of a date range (freeze doc
// §5.2): "empty" when no daily_usage rows exist in the range, "partial" when
// any recorded gap falls in the range or any daily row is itself partial,
// "complete" otherwise.
func (d *DB) CompletenessForRange(fromDate, toDate string) (string, error) {
	var rows int64
	err := d.rd.QueryRow(`SELECT COUNT(*) FROM daily_usage WHERE date >= ? AND date <= ?`,
		fromDate, toDate).Scan(&rows)
	if err != nil {
		return "", err
	}
	if rows == 0 {
		var gaps int64
		if err := d.rd.QueryRow(`SELECT COUNT(*) FROM usage_gaps WHERE day >= ? AND day <= ?`,
			fromDate, toDate).Scan(&gaps); err != nil {
			return "", err
		}
		if gaps > 0 {
			return "partial", nil
		}
		return "empty", nil
	}
	var partial int64
	err = d.rd.QueryRow(`SELECT COUNT(*) FROM daily_usage
		WHERE date >= ? AND date <= ? AND completeness = 'partial'`, fromDate, toDate).Scan(&partial)
	if err != nil {
		return "", err
	}
	if partial > 0 {
		return "partial", nil
	}
	var gaps int64
	if err := d.rd.QueryRow(`SELECT COUNT(*) FROM usage_gaps WHERE day >= ? AND day <= ?`,
		fromDate, toDate).Scan(&gaps); err != nil {
		return "", err
	}
	if gaps > 0 {
		return "partial", nil
	}
	return "complete", nil
}

// ---------------------------------------------------------------------------
// usage_hourly rollups (freeze doc §3.3/§5.2)
// ---------------------------------------------------------------------------

// UsageHourly returns the stored hourly buckets for one local date
// (all 24 hours once the date has been refreshed; nil when never refreshed).
func (d *DB) UsageHourly(day string) ([]model.HourlyBucket, error) {
	rows, err := d.rd.Query(`SELECT day, hour, input_tokens, output_tokens, cached_tokens,
		total_tokens, requests, decode_ms, prefill_tokens, completeness FROM usage_hourly
		WHERE day = ? ORDER BY hour`, day)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.HourlyBucket
	for rows.Next() {
		var b model.HourlyBucket
		if err := rows.Scan(&b.Day, &b.Hour, &b.InputTokens, &b.OutputTokens, &b.CachedTokens,
			&b.TotalTokens, &b.Requests, &b.DecodeMs, &b.PrefillTokens, &b.Completeness); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// UsageHourlyLive aggregates one local date's hourly buckets straight from
// request_log — the read-only fallback for GET /api/v1/usage/hourly when the
// stored usage_hourly rollup has no rows for the day (pre-migration history or
// a not-yet-refreshed date). Bucketing matches refreshHourlyTx exactly (same
// local-hour grouping, same decode_ms accumulation, same complete/empty
// completeness — hourly rows never carry partial; gap-aware completeness is a
// daily-table concern). Returns nil when the day has no request_log rows at
// all (honest empty — never fabricated zeros for an unobserved day).
func (d *DB) UsageHourlyLive(day string) ([]model.HourlyBucket, error) {
	fromMS, toMS, err := dayRangeMS(day)
	if err != nil {
		return nil, err
	}
	rows, err := d.rowsBetween(fromMS, toMS)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	buckets := make([]*model.HourlyBucket, 24)
	prefillAcc := make([]int64, 24)
	for h := 0; h < 24; h++ {
		buckets[h] = &model.HourlyBucket{Day: day, Hour: h, Completeness: "empty"}
	}
	for _, r := range rows {
		h := time.UnixMilli(r.StartedAt).In(time.Local).Hour()
		b := buckets[h]
		b.InputTokens += r.InputTokens
		b.OutputTokens += r.OutputTokens
		b.CachedTokens += r.CachedTokens
		b.TotalTokens += r.TotalTokens
		b.Requests++
		// Per-row prefill: stored column when present, else derived
		// (input − cached, clamped) — matches refreshHourlyTx exactly.
		if r.PrefillTokens != nil {
			prefillAcc[h] += *r.PrefillTokens
		} else {
			prefillAcc[h] += clampNonNegative(r.InputTokens - r.CachedTokens)
		}
		if r.DecodeTokS != nil && *r.DecodeTokS > 0 && r.OutputTokens > 0 {
			b.DecodeMs += int64(float64(r.OutputTokens) / *r.DecodeTokS * 1000)
		}
	}
	out := make([]model.HourlyBucket, 0, 24)
	for h, b := range buckets {
		if b.Requests > 0 {
			b.Completeness = "complete"
			v := prefillAcc[h]
			b.PrefillTokens = &v
		}
		out = append(out, *b)
	}
	return out, nil
}

// CountRequestsByInstance counts the request_log rows carrying one engine
// instance anchor (freeze doc §6.2 engine.recorded_requests: the monitor-side
// recorded window for the engine-cumulative comparison).
func (d *DB) CountRequestsByInstance(instanceID string) (int64, error) {
	var n int64
	err := d.rd.QueryRow(`SELECT COUNT(*) FROM request_log WHERE engine_instance_id = ?`, instanceID).Scan(&n)
	return n, err
}

// ---------------------------------------------------------------------------
// usage_hourly 范围聚合（平均生成速率的权威来源，v1.0.5 契约 §7.3）
// ---------------------------------------------------------------------------

// HourlyRangeAgg 是一段本地日期范围内 usage_hourly 持久聚合的加权和。
// 平均生成速率的唯一权威来源（v1.0.5 契约 §7.3）：持久聚合（usage_hourly/
// decode_ms 口径）对明细缺失/环形溢出/仅清理请求/明细过期/长期历史都稳健
// ——request_log 聚合只用于单请求展示与无日行时的 Token 兜底。
type HourlyRangeAgg struct {
	OutputTokens int64 // Σoutput_tokens（窗口内全部小时桶）
	DecodeMS     int64 // Σdecode_ms（引擎累计口径；demo 栈为 request_log 派生）
	// DecodeBuckets = decode_ms > 0 的小时桶数（持久口径下的「有效样本数」，
	// 对应 DTO decode_sample_count）。
	DecodeBuckets int64
	// Rows = 命中的 usage_hourly 行数（0 = 窗口内无持久聚合数据——平均生成
	// 速度按「暂不可用」处理，绝不伪造 0）。
	Rows int64
}

// WeightedAvgDecodeTokS 是持久口径的加权平均生成速率
// （Σoutput / (Σdecode_ms/1000)，freeze doc §3.3 加权规则）；
// Σdecode_ms ≤ 0 或 Σoutput ≤ 0（无有效解码样本）→ nil——调用方渲染
// 「—」，绝不 0 填充。
func (a HourlyRangeAgg) WeightedAvgDecodeTokS() *float64 {
	if a.DecodeMS <= 0 || a.OutputTokens <= 0 {
		return nil
	}
	v := Round1(float64(a.OutputTokens) / (float64(a.DecodeMS) / 1000))
	return &v
}

// UsageHourlyAgg 聚合 [fromDay, toDay]（闭区间，YYYY-MM-DD）内全部
// usage_hourly 行。查询错误原样返回（v1.0.5 契约 §7.3：查询失败 ≠ 真实 0，
// 调用方据此标记「暂不可用」而非落零值）。
func (d *DB) UsageHourlyAgg(fromDay, toDay string) (HourlyRangeAgg, error) {
	var agg HourlyRangeAgg
	err := d.rd.QueryRow(`SELECT COALESCE(SUM(output_tokens), 0),
		COALESCE(SUM(decode_ms), 0),
		COALESCE(SUM(CASE WHEN decode_ms > 0 THEN 1 ELSE 0 END), 0),
		COUNT(*)
		FROM usage_hourly WHERE day >= ? AND day <= ?`, fromDay, toDay).
		Scan(&agg.OutputTokens, &agg.DecodeMS, &agg.DecodeBuckets, &agg.Rows)
	if err != nil {
		return HourlyRangeAgg{}, err
	}
	return agg, nil
}

// ---------------------------------------------------------------------------
// engine_instances registry (freeze doc §4.1)
// ---------------------------------------------------------------------------

// UpsertEngineInstance records (or refreshes) one engine process lifetime.
// first_seen_at and totals_requests_at_first_seen are preserved on conflict —
// they anchor the instance's first observation.
func (d *DB) UpsertEngineInstance(info model.EngineInstanceInfo, now time.Time) error {
	_, err := d.db.Exec(`INSERT INTO engine_instances
			(instance_id, engine_since, "commit", started, first_seen_at, last_seen_at,
			 totals_requests_at_first_seen, restart_count)
			VALUES (?,?,?,?,?,?,?,?)
			ON CONFLICT(instance_id) DO UPDATE SET
				last_seen_at = excluded.last_seen_at,
				restart_count = excluded.restart_count`,
		info.InstanceID, info.EngineSince, info.Commit, info.Started,
		info.FirstSeenAt, now.UnixMilli(),
		info.TotalsRequestsAtFirstSeen, info.RestartCount)
	return err
}

// GetEngineInstance returns one registry entry; sql.ErrNoRows when unknown.
func (d *DB) GetEngineInstance(instanceID string) (model.EngineInstanceInfo, error) {
	var info model.EngineInstanceInfo
	err := d.rd.QueryRow(`SELECT instance_id, engine_since, "commit", started, first_seen_at,
		last_seen_at, totals_requests_at_first_seen, restart_count
		FROM engine_instances WHERE instance_id = ?`, instanceID).
		Scan(&info.InstanceID, &info.EngineSince, &info.Commit, &info.Started,
			&info.FirstSeenAt, &info.LastSeenAt, &info.TotalsRequestsAtFirstSeen, &info.RestartCount)
	return info, err
}

// ---------------------------------------------------------------------------
// collector_checkpoints (freeze doc §4.2 — restart-same-day reconciliation)
// ---------------------------------------------------------------------------

// Checkpoint is the collector's persisted reconciliation anchor for one
// engine instance: the last request_log sequence persisted plus the engine
// totals observed at that moment, so a restart can tell "already recorded"
// from "missed while down".
//
// (contract §2.1) extends the anchor with the full channel-A
// baseline: the cached/written/prompt_ms/decode_ms totals observed at the
// checkpoint plus the counter generation. Zero values on the new fields mean
// "engine never reported the field / not tracked before 3.5" — deltas against
// them start from zero, which is the correct baseline for a fresh install.
type Checkpoint struct {
	InstanceID                 string
	LastRequestIDSeq           int64
	TotalsRequestsAtCheckpoint int64
	TotalsPromptAtCheckpoint   int64
	// channel-A baseline columns (contract §2.1).
	TotalsCachedAtCheckpoint   int64
	TotalsWrittenAtCheckpoint  int64
	TotalsPromptMSAtCheckpoint int64
	TotalsDecodeMSAtCheckpoint int64
	// Generation counts counter generations (restarts without a totals file
	// reset the engine counters; a bump of engine generation lets the
	// collector distinguish "counter reset" from "engine restart"). 0 = the
	// first generation seen for this instance.
	Generation int64
	UpdatedAt  int64 // unix ms
	// BaselinePendingConfirm 标记「清空数据时的离线重基」：type=all 清理在引擎
	// 累计不可得时保留既有基线并置位。下一次通道A提交（重连后首轮采集）推进
	// 检查点时自然清零——重基已用当前引擎总量对账确认。
	BaselinePendingConfirm bool
}

// GetCheckpoint returns the checkpoint for one instance; sql.ErrNoRows when
// the collector has not checkpointed yet. The v3 baseline columns are
// nullable (legacy rows) — they scan as 0.
func (d *DB) GetCheckpoint(instanceID string) (Checkpoint, error) {
	return getCheckpointOn(d.rd, instanceID)
}

// getCheckpointOn reads one checkpoint through any execer (so the channel-A
// delta transaction reads INSIDE its own tx). The v3 baseline columns are
// nullable (legacy rows) — COALESCE scans them as 0.
func getCheckpointOn(q execer, instanceID string) (Checkpoint, error) {
	var cp Checkpoint
	err := q.QueryRow(`SELECT instance_id, last_request_id_seq, totals_requests_at_checkpoint,
		totals_prompt_at_checkpoint, COALESCE(totals_cached_at_checkpoint, 0),
		COALESCE(totals_written_at_checkpoint, 0), COALESCE(totals_prompt_ms_at_checkpoint, 0),
		COALESCE(totals_decode_ms_at_checkpoint, 0), COALESCE(generation, 0), updated_at,
		COALESCE(baseline_pending_confirm, 0)
		FROM collector_checkpoints
		WHERE instance_id = ?`, instanceID).
		Scan(&cp.InstanceID, &cp.LastRequestIDSeq, &cp.TotalsRequestsAtCheckpoint,
			&cp.TotalsPromptAtCheckpoint, &cp.TotalsCachedAtCheckpoint,
			&cp.TotalsWrittenAtCheckpoint, &cp.TotalsPromptMSAtCheckpoint,
			&cp.TotalsDecodeMSAtCheckpoint, &cp.Generation, &cp.UpdatedAt, &cp.BaselinePendingConfirm)
	return cp, err
}

// SetCheckpoint upserts the collector checkpoint for one instance: the
// channel-A reconciliation baseline (engine totals requests/prompt/cached/
// written/prompt_ms/decode_ms), the counter generation, and updated_at.
// Full-row replace — callers that only hold a partial baseline must
// GetCheckpoint first and carry the rest forward. Channel A normally advances
// the checkpoint through ApplyChannelADelta, which does delta application +
// baseline advance in ONE transaction.
func (d *DB) SetCheckpoint(cp Checkpoint) error {
	return upsertCheckpoint(d.db, cp)
}

// upsertCheckpoint 的执行体。Generation 永不降级:携带更旧 generation 的
// 写入方保留已存(更新)值——计数器代际只按实例前进。
func upsertCheckpoint(ex execer, cp Checkpoint) error {
	_, err := ex.Exec(`INSERT INTO collector_checkpoints
			(instance_id, last_request_id_seq, totals_requests_at_checkpoint,
			 totals_prompt_at_checkpoint, totals_cached_at_checkpoint,
			 totals_written_at_checkpoint, totals_prompt_ms_at_checkpoint,
			 totals_decode_ms_at_checkpoint, generation, updated_at, baseline_pending_confirm)
			VALUES (?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(instance_id) DO UPDATE SET
				last_request_id_seq = excluded.last_request_id_seq,
				totals_requests_at_checkpoint = excluded.totals_requests_at_checkpoint,
				totals_prompt_at_checkpoint = excluded.totals_prompt_at_checkpoint,
				totals_cached_at_checkpoint = excluded.totals_cached_at_checkpoint,
				totals_written_at_checkpoint = excluded.totals_written_at_checkpoint,
				totals_prompt_ms_at_checkpoint = excluded.totals_prompt_ms_at_checkpoint,
				totals_decode_ms_at_checkpoint = excluded.totals_decode_ms_at_checkpoint,
				generation = MAX(collector_checkpoints.generation, excluded.generation),
				updated_at = excluded.updated_at,
				baseline_pending_confirm = excluded.baseline_pending_confirm`,
		cp.InstanceID, cp.LastRequestIDSeq, cp.TotalsRequestsAtCheckpoint,
		cp.TotalsPromptAtCheckpoint, cp.TotalsCachedAtCheckpoint,
		cp.TotalsWrittenAtCheckpoint, cp.TotalsPromptMSAtCheckpoint,
		cp.TotalsDecodeMSAtCheckpoint, cp.Generation, cp.UpdatedAt, cp.BaselinePendingConfirm)
	return err
}
