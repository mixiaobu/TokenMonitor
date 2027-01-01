// Package storage implements the SQLite persistence layer (docs/architecture.md §6).
//
// Two databases live side by side and are strictly separated:
//   - mock.db    — demo data (demo_mode=true 时的全部展示数据)
//   - monitor.db — real history (demo_mode=false 时的生产数据)
//
// The driver is modernc.org/sqlite (pure Go, no CGO).
package storage

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"tokenmonitor/internal/model"
)

// DB wraps a SQLite database file.
type DB struct {
	db   *sql.DB
	path string
	// queryCount 统计本库执行的 SQL 语句次数（QueryCount/ResetQueryCount，
	// 供 E2E 基准度量；原子计数，未读取时近零开销）。
	queryCount *atomic.Int64
}

// Open opens (creating if needed) the SQLite database at path and ensures the
// schema exists.
func Open(path string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("创建数据库目录失败: %w", err)
	}
	var counter atomic.Int64
	db := sql.OpenDB(&countingConnector{dsn: path, counter: &counter})
	// Pure-Go driver: one writer at a time keeps things simple and safe.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	if _, err := db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		db.Close()
		return nil, fmt.Errorf("PRAGMA journal_mode: %w", err)
	}
	if _, err := db.Exec(`PRAGMA busy_timeout=5000`); err != nil {
		db.Close()
		return nil, fmt.Errorf("PRAGMA busy_timeout: %w", err)
	}
	if err := createSchema(db, path); err != nil {
		db.Close()
		return nil, err
	}
	return &DB{db: db, path: path, queryCount: &counter}, nil
}

// Path returns the database file path.
func (d *DB) Path() string { return d.path }

// QueryCount returns the number of SQL statements this database has executed
// since it was opened (or since the last ResetQueryCount). Used by the E2E
// benchmarks to measure SQLite query load.
func (d *DB) QueryCount() int64 { return d.queryCount.Load() }

// ResetQueryCount zeroes the statement counter (call right before a measured
// interval so the reading reflects only that interval).
func (d *DB) ResetQueryCount() { d.queryCount.Store(0) }

// Stats 报告底层连接池统计（database/sql 原样）。slowlog 用 WaitDuration
// 前后差值归因「DB 池争用」：该计数器是**池全局累计**（所有 goroutine 的
// 等待之和），差值只能读作窗口内池争用总量，不是单请求等待（v1.0.5R3 §6）。
// 本库为单连接池（SetMaxOpenConns(1)），争用即其他操作（采集写入/其他
// 读取）占住唯一连接（v1.0.5R2 §4 卡顿归因）。
func (d *DB) Stats() sql.DBStats { return d.db.Stats() }

// Close closes the database.
func (d *DB) Close() error { return d.db.Close() }

const schema = `
CREATE TABLE IF NOT EXISTS daily_usage (
	date          TEXT PRIMARY KEY,
	input_tokens  INTEGER NOT NULL,
	output_tokens INTEGER NOT NULL,
	cached_tokens INTEGER NOT NULL,
	total_tokens  INTEGER NOT NULL,
	requests      INTEGER NOT NULL,
	avg_decode_tok_s REAL NOT NULL,
	completeness  TEXT NOT NULL DEFAULT 'complete',
	gap_count     INTEGER NOT NULL DEFAULT 0,
	prefill_tokens INTEGER
);
CREATE TABLE IF NOT EXISTS request_log (
	id                 TEXT PRIMARY KEY,
	engine_instance_id TEXT NOT NULL,
	model              TEXT NOT NULL,
	started_at         INTEGER NOT NULL,
	ended_at           INTEGER,
	status             TEXT NOT NULL,
	input_tokens       INTEGER NOT NULL,
	output_tokens      INTEGER NOT NULL,
	cached_tokens      INTEGER NOT NULL,
	prefill_tokens     INTEGER,
	total_tokens       INTEGER NOT NULL,
	duration_ms        INTEGER NOT NULL,
	decode_tok_s       REAL,
	finish_reason      TEXT,
	ttft_ms            REAL
);
CREATE INDEX IF NOT EXISTS idx_request_log_started ON request_log(started_at);
CREATE INDEX IF NOT EXISTS idx_request_log_instance ON request_log(engine_instance_id);
CREATE INDEX IF NOT EXISTS idx_request_log_status ON request_log(status);
CREATE TABLE IF NOT EXISTS usage_hourly (
	day          TEXT NOT NULL,
	hour         INTEGER NOT NULL,
	input_tokens  INTEGER NOT NULL,
	output_tokens INTEGER NOT NULL,
	cached_tokens INTEGER NOT NULL,
	total_tokens  INTEGER NOT NULL,
	requests      INTEGER NOT NULL,
	decode_ms     INTEGER NOT NULL,
	completeness  TEXT NOT NULL DEFAULT 'complete',
	prefill_tokens INTEGER,
	PRIMARY KEY (day, hour)
);
CREATE TABLE IF NOT EXISTS engine_instances (
	instance_id                TEXT PRIMARY KEY,
	engine_since               INTEGER NOT NULL,
	"commit"                   TEXT NOT NULL,
	started                    INTEGER NOT NULL,
	first_seen_at              INTEGER NOT NULL,
	last_seen_at               INTEGER NOT NULL,
	totals_requests_at_first_seen INTEGER NOT NULL,
	restart_count              INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS collector_checkpoints (
	instance_id                TEXT PRIMARY KEY,
	last_request_id_seq        INTEGER NOT NULL,
	totals_requests_at_checkpoint INTEGER NOT NULL,
	totals_prompt_at_checkpoint   INTEGER NOT NULL,
	totals_cached_at_checkpoint   INTEGER,
	totals_written_at_checkpoint  INTEGER,
	totals_prompt_ms_at_checkpoint INTEGER,
	totals_decode_ms_at_checkpoint INTEGER,
	generation                   INTEGER NOT NULL DEFAULT 0,
	updated_at                 INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS request_content (
	id              TEXT PRIMARY KEY,
	model           TEXT,
	output_text     TEXT,
	reasoning_text  TEXT,
	tool_calls_json TEXT,
	created_at      INTEGER
);
-- CleanupExpired deletes request_content by created_at in batches;
-- without this index every batch is a full table scan (EXPLAIN QUERY PLAN:
-- SCAN request_content). CREATE IF NOT EXISTS ⇒ existing user DBs heal on
-- the next Open.
CREATE INDEX IF NOT EXISTS idx_request_content_created ON request_content(created_at);
CREATE TABLE IF NOT EXISTS usage_gaps (
	id                INTEGER PRIMARY KEY AUTOINCREMENT,
	kind              TEXT NOT NULL,
	instance_id       TEXT NOT NULL,
	day               TEXT NOT NULL,
	start_ts          INTEGER NOT NULL,
	end_ts            INTEGER NOT NULL,
	affected_estimate INTEGER NOT NULL,
	note              TEXT NOT NULL,
	recorded_at       INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_usage_gaps_day ON usage_gaps(day);
`

func createSchema(db *sql.DB, dbPath string) error {
	if _, err := db.Exec(schema); err != nil {
		return fmt.Errorf("建表失败: %w", err)
	}
	if err := migrate(db, dbPath); err != nil {
		return err
	}
	return nil
}

// RequestLogRow is one row of request_log.
type RequestLogRow struct {
	ID               string
	EngineInstanceID string
	Model            string
	StartedAt        int64 // unix ms
	EndedAt          *int64
	Status           string // completed | interrupted | failed
	InputTokens      int64
	OutputTokens     int64
	CachedTokens     int64
	PrefillTokens    *int64 // derived (input-cached); contract §3.3: not persisted as truth
	TotalTokens      int64
	DurationMs       int64
	DecodeTokS       *float64
	FinishReason     *string
	// TTFTMs: time-to-first-token (ms); nil when the engine did not report it.
	TTFTMs *float64
}

// DailyUsageRow is one row of daily_usage.
type DailyUsageRow struct {
	Date          string // local YYYY-MM-DD
	InputTokens   int64
	OutputTokens  int64
	CachedTokens  int64
	TotalTokens   int64
	Requests      int64
	AvgDecodeTokS float64 // weighted average; 0 when no valid decode samples
	// Completeness: complete | partial | empty (freeze doc §5.2).
	Completeness string
	// GapCount = usage_gaps rows recorded for this date.
	GapCount int64
	// PrefillTokens: v3 column (contract §2.2) — Σ(prompt − cached) applied
	// by channel A. nil = "not tracked for this date" (legacy v2 rows).
	PrefillTokens *int64
}

// InsertRequests batch-inserts (or replaces) request log rows in one transaction.
func (d *DB) InsertRequests(rows []RequestLogRow) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // rollback after commit is a no-op
	stmt, err := tx.Prepare(`INSERT OR REPLACE INTO request_log
		(id, engine_instance_id, model, started_at, ended_at, status,
		 input_tokens, output_tokens, cached_tokens, prefill_tokens, total_tokens,
		 duration_ms, decode_tok_s, finish_reason, ttft_ms)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, r := range rows {
		_, err := stmt.Exec(r.ID, r.EngineInstanceID, r.Model, r.StartedAt, r.EndedAt, r.Status,
			r.InputTokens, r.OutputTokens, r.CachedTokens, r.PrefillTokens, r.TotalTokens,
			r.DurationMs, r.DecodeTokS, r.FinishReason, r.TTFTMs)
		if err != nil {
			return fmt.Errorf("insert request %s: %w", r.ID, err)
		}
	}
	return tx.Commit()
}

// UpsertDailyUsage inserts or replaces one daily_usage row.
func (d *DB) UpsertDailyUsage(row DailyUsageRow) error {
	if row.Completeness == "" {
		row.Completeness = "complete"
	}
	_, err := d.db.Exec(`INSERT OR REPLACE INTO daily_usage
		(date, input_tokens, output_tokens, cached_tokens, total_tokens, requests, avg_decode_tok_s, completeness, gap_count, prefill_tokens)
		VALUES (?,?,?,?,?,?,?,?,?,?)`,
		row.Date, row.InputTokens, row.OutputTokens, row.CachedTokens,
		row.TotalTokens, row.Requests, row.AvgDecodeTokS, row.Completeness, row.GapCount, row.PrefillTokens)
	return err
}

// dailyUsageFromAgg turns an aggregation result into the daily_usage row that
// represents it, so contract §3.1 (daily_usage == request_log aggregate) holds
// by construction.
func dailyUsageFromAgg(date string, agg AggTotals) DailyUsageRow {
	// Prefill is derivable from confirmed detail totals: Σ(prompt − cached).
	// Clamped at 0 — a cached total above the input total would mean the engine
	// double-counted, and a negative prefill would poison the v3 column.
	prefill := agg.InputTokens - agg.CachedTokens
	if prefill < 0 {
		prefill = 0
	}
	return DailyUsageRow{
		Date: date, InputTokens: agg.InputTokens, OutputTokens: agg.OutputTokens,
		CachedTokens: agg.CachedTokens, TotalTokens: agg.TotalTokens,
		Requests: agg.RequestCount, AvgDecodeTokS: derefF64Or0(agg.WeightedAvgDecodeTokS()),
		PrefillTokens: &prefill,
	}
}

func insertRequestLogTx(tx *sql.Tx, rows []RequestLogRow) error {
	if len(rows) == 0 {
		return nil
	}
	stmt, err := tx.Prepare(`INSERT OR REPLACE INTO request_log
		(id, engine_instance_id, model, started_at, ended_at, status,
		 input_tokens, output_tokens, cached_tokens, prefill_tokens, total_tokens,
		 duration_ms, decode_tok_s, finish_reason, ttft_ms)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, r := range rows {
		if _, err := stmt.Exec(r.ID, r.EngineInstanceID, r.Model, r.StartedAt, r.EndedAt, r.Status,
			r.InputTokens, r.OutputTokens, r.CachedTokens, r.PrefillTokens, r.TotalTokens,
			r.DurationMs, r.DecodeTokS, r.FinishReason, r.TTFTMs); err != nil {
			return fmt.Errorf("insert request %s: %w", r.ID, err)
		}
	}
	return nil
}

func upsertDailyUsageTx(tx *sql.Tx, row DailyUsageRow) error {
	if row.Completeness == "" {
		row.Completeness = "complete"
	}
	_, err := tx.Exec(`INSERT OR REPLACE INTO daily_usage
		(date, input_tokens, output_tokens, cached_tokens, total_tokens, requests, avg_decode_tok_s, completeness, gap_count, prefill_tokens)
		VALUES (?,?,?,?,?,?,?,?,?,?)`,
		row.Date, row.InputTokens, row.OutputTokens, row.CachedTokens,
		row.TotalTokens, row.Requests, row.AvgDecodeTokS, row.Completeness, row.GapCount, row.PrefillTokens)
	return err
}

// RefreshDailyUsage recomputes the daily_usage rows for the given local dates
// from request_log and upserts them in one transaction. The collector calls it
// for dates that can drift: the current day (live requests keep completing)
// and, right after midnight, the previous day (requests that started before
// midnight but completed after it). Keeps contract §3.1 true at any instant:
// summary?range=today == daily table today row == trend today bucket ==
// request_log aggregate.
func (d *DB) RefreshDailyUsage(dates []string) error {
	if len(dates) == 0 {
		return nil
	}
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // rollback after commit is a no-op
	for _, date := range dates {
		if err := refreshDailyUsageTx(tx, date); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func refreshDailyUsageTx(tx *sql.Tx, date string) error {
	from, to, err := dayRangeMS(date)
	if err != nil {
		return err
	}
	rows, err := rowsBetweenOn(tx, from, to)
	if err != nil {
		return err
	}
	agg := sumRows(rows)
	gapCount, err := gapCountForDayOn(tx, date)
	if err != nil {
		return err
	}
	row := dailyUsageFromAgg(date, agg)
	row.GapCount = gapCount
	row.Completeness = completenessFor(agg.RequestCount, gapCount)
	if err := upsertDailyUsageTx(tx, row); err != nil {
		return err
	}
	// Hourly rollups are recomputed in the SAME transaction as the daily row
	// (freeze doc §3.3) so daily_usage and usage_hourly never disagree.
	return refreshHourlyTx(tx, date, rows)
}

// completenessFor derives a date's completeness (freeze doc §5.2):
// empty = no requests and no gaps; partial = gaps recorded; complete otherwise.
func completenessFor(requests, gapCount int64) string {
	switch {
	case gapCount > 0:
		return "partial"
	case requests == 0:
		return "empty"
	default:
		return "complete"
	}
}

// refreshHourlyTx recomputes usage_hourly for one local date from request_log
// rows: all 24 buckets are written (zeros included) so the table is complete
// for the day. decode_ms accumulates Σoutput/decode_tok_s in ms over rows with
// a valid decode sample (weighted-average denominator, freeze doc §3.3).
func refreshHourlyTx(tx *sql.Tx, date string, rows []RequestLogRow) error {
	if _, err := tx.Exec(`DELETE FROM usage_hourly WHERE day = ?`, date); err != nil {
		return err
	}
	type hb struct {
		in, out, cached, total, prefill, reqs int64
		decodeMS                              float64
	}
	buckets := make(map[int]*hb, 24)
	for _, r := range rows {
		h := time.UnixMilli(r.StartedAt).In(time.Local).Hour()
		b := buckets[h]
		if b == nil {
			b = &hb{}
			buckets[h] = b
		}
		b.in += r.InputTokens
		b.out += r.OutputTokens
		b.cached += r.CachedTokens
		b.total += r.TotalTokens
		// Per-row prefill: the stored column when present, else derived
		// (input − cached, clamped at 0) — same derivation as dailyUsageFromAgg.
		if r.PrefillTokens != nil {
			b.prefill += *r.PrefillTokens
		} else {
			b.prefill += clampNonNegative(r.InputTokens - r.CachedTokens)
		}
		b.reqs++
		if r.DecodeTokS != nil && *r.DecodeTokS > 0 && r.OutputTokens > 0 {
			b.decodeMS += float64(r.OutputTokens) / *r.DecodeTokS * 1000
		}
	}
	for h := 0; h < 24; h++ {
		b := buckets[h]
		var in, out, cached, total, prefill, reqs int64
		var decodeMS float64
		if b != nil {
			in, out, cached, total, prefill, reqs, decodeMS = b.in, b.out, b.cached, b.total, b.prefill, b.reqs, b.decodeMS
		}
		comp := "empty"
		if reqs > 0 {
			comp = "complete"
		}
		// Empty buckets carry NULL prefill (nothing observed — never fabricated).
		var prefillArg any
		if reqs > 0 {
			prefillArg = prefill
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO usage_hourly
			(day, hour, input_tokens, output_tokens, cached_tokens, total_tokens, requests, decode_ms, prefill_tokens, completeness)
			VALUES (?,?,?,?,?,?,?,?,?,?)`,
			date, h, in, out, cached, total, reqs, int64(decodeMS), prefillArg, comp); err != nil {
			return fmt.Errorf("写入小时桶 %s %02d: %w", date, h, err)
		}
	}
	return nil
}

// CommitRequests inserts request_log rows AND refreshes the daily_usage rows
// for every date in refreshDates — all in one transaction — so concurrent
// readers never observe request_log and daily_usage out of sync (contract
// §3.1). refreshDates must contain every date whose rows changed plus any date
// that could still receive late completions (in practice: today, and yesterday
// around midnight).
func (d *DB) CommitRequests(rows []RequestLogRow, refreshDates []string) error {
	if len(rows) == 0 && len(refreshDates) == 0 {
		return nil
	}
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // rollback after commit is a no-op
	if err := insertRequestLogTx(tx, rows); err != nil {
		return err
	}
	for _, date := range refreshDates {
		if err := refreshDailyUsageTx(tx, date); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// AggTotals is the result of aggregating request_log rows.
type AggTotals struct {
	InputTokens  int64
	OutputTokens int64
	CachedTokens int64
	TotalTokens  int64
	RequestCount int64
	// Weighted-average accumulation (freeze doc §3.3): Σoutput and Σdecode_time
	// over rows with a valid decode sample; avg = Σoutput / (ΣdecodeMS/1000).
	decodeOutputSum float64
	decodeSumMS     float64
	decodeSamples   int64
}

// WeightedAvgDecodeTokS is the weighted average decode speed
// (Σoutput / Σdecode_time, freeze doc §3.3); nil when no row has a valid
// decode sample — callers must render "—" instead of 0.
func (a AggTotals) WeightedAvgDecodeTokS() *float64 {
	if a.decodeSamples == 0 || a.decodeSumMS <= 0 {
		return nil
	}
	v := Round1(a.decodeOutputSum / (a.decodeSumMS / 1000))
	return &v
}

// AvgDecodeTokS is the dereferenced weighted average (0 when no samples);
// kept for storage columns that are NOT NULL REAL.
func (a AggTotals) AvgDecodeTokS() float64 { return derefF64Or0(a.WeightedAvgDecodeTokS()) }

// DecodeSampleCount is the number of rows contributing to the weighted average.
func (a AggTotals) DecodeSampleCount() int64 { return a.decodeSamples }

// CacheHitRate is Σcached / Σinput; nil when Σinput == 0 (freeze doc §3.3).
// Σcached > Σinput (a counter whose statistical scope differs from
// input — the historical cache_hit_rate>1 pollution) is reported as nil
// (unavailable), NOT truncated to 1 and NOT rendered as a >1 ratio: the raw
// cached/input columns keep the truth and callers render "—".
func (a AggTotals) CacheHitRate() *float64 {
	if a.InputTokens == 0 || a.CachedTokens > a.InputTokens {
		return nil
	}
	v := float64(a.CachedTokens) / float64(a.InputTokens)
	return &v
}

func derefF64Or0(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}

// Round1 rounds to one decimal place (half away from zero). 统计口径中所有
// 「保留一位小数」的平均值（日均 Token、加权解码速度）共用此实现。
func Round1(v float64) float64 {
	if v == 0 {
		return 0
	}
	return float64(int64(v*10+sign(v)*0.5)) / 10
}

func sign(v float64) float64 {
	if v < 0 {
		return -1
	}
	return 1
}

// execer is implemented by *sql.DB and *sql.Tx so query helpers below can
// run inside or outside a transaction.
type execer interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
	Exec(query string, args ...any) (sql.Result, error)
}

// rowsBetween fetches request_log rows with started_at in [fromMS, toMS).
func (d *DB) rowsBetween(fromMS, toMS int64) ([]RequestLogRow, error) {
	return rowsBetweenOn(d.db, fromMS, toMS)
}

func rowsBetweenOn(q execer, fromMS, toMS int64) ([]RequestLogRow, error) {
	rows, err := q.Query(`SELECT id, engine_instance_id, model, started_at, ended_at, status,
		input_tokens, output_tokens, cached_tokens, prefill_tokens, total_tokens, duration_ms,
		decode_tok_s, finish_reason, ttft_ms
		FROM request_log WHERE started_at >= ? AND started_at < ? ORDER BY started_at`, fromMS, toMS)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RequestLogRow
	for rows.Next() {
		var r RequestLogRow
		if err := rows.Scan(&r.ID, &r.EngineInstanceID, &r.Model, &r.StartedAt, &r.EndedAt, &r.Status,
			&r.InputTokens, &r.OutputTokens, &r.CachedTokens, &r.PrefillTokens, &r.TotalTokens,
			&r.DurationMs, &r.DecodeTokS, &r.FinishReason, &r.TTFTMs); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Aggregate sums request_log rows in [fromMS, toMS). This is the single
// aggregation function used by usage/summary, usage/trend and overview.today
// (contract §3.2, §3.4 — same source, same values).
//
// v1.0.5 契约 §6 性能裁定:聚合在 SQL 端完成(旧实现把窗口内全部行读进内存
// 再 Go 侧求和——10 万条记录时托盘/概览路径每采集周期全量扫两遍)。扫描范围
// 由 idx_request_log_started(started_at) 收敛。结果与 sumRows 逐字段等价:
// 整数列为精确和;加权平均三件套(decode_samples/decode_output_sum/
// decode_sum_ms)用与 sumRows 相同的过滤条件与公式。浮点求和顺序不同只影响
// 最低位,WeightedAvgDecodeTokS 的 Round1 下不可观测。
func (d *DB) Aggregate(fromMS, toMS int64) (AggTotals, error) {
	var agg AggTotals
	err := d.db.QueryRow(`SELECT
		COUNT(*),
		COALESCE(SUM(input_tokens), 0),
		COALESCE(SUM(output_tokens), 0),
		COALESCE(SUM(cached_tokens), 0),
		COALESCE(SUM(total_tokens), 0),
		COALESCE(SUM(CASE WHEN decode_tok_s IS NOT NULL AND decode_tok_s > 0 AND output_tokens > 0
			THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN decode_tok_s IS NOT NULL AND decode_tok_s > 0 AND output_tokens > 0
			THEN output_tokens ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN decode_tok_s IS NOT NULL AND decode_tok_s > 0 AND output_tokens > 0
			THEN CAST(output_tokens AS REAL) / decode_tok_s * 1000 ELSE 0 END), 0)
		FROM request_log WHERE started_at >= ? AND started_at < ?`, fromMS, toMS).
		Scan(&agg.RequestCount, &agg.InputTokens, &agg.OutputTokens, &agg.CachedTokens,
			&agg.TotalTokens, &agg.decodeSamples, &agg.decodeOutputSum, &agg.decodeSumMS)
	if err != nil {
		return AggTotals{}, err
	}
	return agg, nil
}

// sumRows applies the §3 aggregation rules to a set of request_log rows.
func sumRows(rows []RequestLogRow) AggTotals {
	var agg AggTotals
	for _, r := range rows {
		agg.InputTokens += r.InputTokens
		agg.OutputTokens += r.OutputTokens
		agg.CachedTokens += r.CachedTokens
		agg.TotalTokens += r.TotalTokens
		agg.RequestCount++
		// Weighted average: per-row decode time = output / decode_tok_s
		// (seconds); only rows with a positive sample contribute.
		if r.DecodeTokS != nil && *r.DecodeTokS > 0 && r.OutputTokens > 0 {
			agg.decodeSamples++
			agg.decodeOutputSum += float64(r.OutputTokens)
			agg.decodeSumMS += float64(r.OutputTokens) / *r.DecodeTokS * 1000
		}
	}
	return agg
}

// DailyAggregate sums request_log rows for one local date. Used to build
// daily_usage rows so that contract §3.1 (daily_usage = request_log aggregate)
// holds by construction.
func (d *DB) DailyAggregate(date string) (AggTotals, error) {
	from, to, err := dayRangeMS(date)
	if err != nil {
		return AggTotals{}, err
	}
	return d.Aggregate(from, to)
}

// DailyRow reads one stored daily_usage row (including cached_tokens, which
// the DailyStat DTO omits but contract §3.3 still requires on stored rows).
// Returns sql.ErrNoRows when the date has no row.
func (d *DB) DailyRow(date string) (DailyUsageRow, error) {
	var r DailyUsageRow
	err := d.db.QueryRow(`SELECT date, input_tokens, output_tokens, cached_tokens,
		total_tokens, requests, avg_decode_tok_s, completeness, gap_count, prefill_tokens
		FROM daily_usage WHERE date = ?`, date).
		Scan(&r.Date, &r.InputTokens, &r.OutputTokens, &r.CachedTokens,
			&r.TotalTokens, &r.Requests, &r.AvgDecodeTokS, &r.Completeness, &r.GapCount, &r.PrefillTokens)
	return r, err
}

// trendBucket 是一个趋势桶的 request_log 聚合中间值。
type trendBucket struct{ in, out, cached, requests int64 }

// trendBucketStep 是粒度对应的桶步长。
func trendBucketStep(granularity string) time.Duration {
	if granularity == "hour" {
		return time.Hour
	}
	return 24 * time.Hour
}

// requestLogBucketsOn 把 [fromMS, toMS) 的 request_log 行按小时/本地日分桶
// （TrendBuckets 与 TrendBucketsUnified 共享的原语——桶键为桶起点 unix ms）。
func (d *DB) requestLogBucketsOn(fromMS, toMS int64, granularity string) (map[int64]*trendBucket, error) {
	rows, err := d.rowsBetween(fromMS, toMS)
	if err != nil {
		return nil, err
	}
	buckets := map[int64]*trendBucket{}
	loc := time.Local
	for _, r := range rows {
		t := time.UnixMilli(r.StartedAt).In(loc)
		var key time.Time
		if granularity == "hour" {
			key = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, loc)
		} else {
			key = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
		}
		ts := key.UnixMilli()
		b, ok := buckets[ts]
		if !ok {
			b = &trendBucket{}
			buckets[ts] = b
		}
		b.in += r.InputTokens
		b.out += r.OutputTokens
		b.cached += r.CachedTokens
		b.requests++
	}
	return buckets, nil
}

// trendPointFromBucket 由桶中间值构造 TrendPoint（TotalTokens = in+out）。
func trendPointFromBucket(ts int64, b *trendBucket) model.TrendPoint {
	var in, out, cached, requests int64
	if b != nil {
		in, out, cached, requests = b.in, b.out, b.cached, b.requests
	}
	return model.TrendPoint{
		TS:           ts,
		InputTokens:  in,
		OutputTokens: out,
		CachedTokens: cached,
		TotalTokens:  in + out,
		Requests:     requests,
	}
}

// TrendBuckets buckets request_log rows in [fromMS, toMS) by hour or day
// (local timezone). Bucket timestamps are bucket starts. Every bucket in the
// range is present (zeros included) so charts stay continuous; the sum of
// buckets equals Aggregate (contract §3.2). 纯 request_log 口径原语——
// usage/trend 端点已改用 TrendBucketsUnified（通道A 持久聚合权威，§7.3 延伸）；
// 本函数保留给契约 §3.2 一致性测试与明细侧消费方。
func (d *DB) TrendBuckets(fromMS, toMS int64, granularity string) ([]model.TrendPoint, error) {
	buckets, err := d.requestLogBucketsOn(fromMS, toMS, hourOrDay(granularity))
	if err != nil {
		return nil, err
	}
	step := trendBucketStep(granularity)
	cur := alignBucketStart(fromMS, granularity)
	end := time.UnixMilli(toMS).In(time.Local)
	var pts []model.TrendPoint
	for cur.Before(end) {
		pts = append(pts, trendPointFromBucket(cur.UnixMilli(), buckets[cur.UnixMilli()]))
		cur = cur.Add(step)
	}
	return pts, nil
}

// hourOrDay 归一化粒度参数（仅 "hour" 为小时，其余按日）。
func hourOrDay(granularity string) string {
	if granularity == "hour" {
		return "hour"
	}
	return "day"
}

// alignBucketStart 把 fromMS 对齐到粒度桶起点（本地时区）。
func alignBucketStart(fromMS int64, granularity string) time.Time {
	loc := time.Local
	cur := time.UnixMilli(fromMS).In(loc)
	if granularity == "hour" {
		return time.Date(cur.Year(), cur.Month(), cur.Day(), cur.Hour(), 0, 0, 0, loc)
	}
	return time.Date(cur.Year(), cur.Month(), cur.Day(), 0, 0, 0, 0, loc)
}

// ---------------------------------------------------------------------------
// TrendBucketsUnified — usage/trend 权威口径（v1.0.5 契约 §7.3 延伸）
// ---------------------------------------------------------------------------

// TrendBucketsUnified 按粒度对 [fromMS, toMS) 分桶，以通道A持久聚合为权威，
// 使趋势图与 summary/daily 同屏一致（新装回填矛盾修复）：
//
//   - 桶源优先级（逐桶）：
//     1. 存储聚合行存在（hour → usage_hourly；day → daily_usage）→ 用该行
//     （通道A权威，与 summary/daily 表同源同值）；
//     2. 否则该桶所在「权威日」（day → 该日有 daily_usage 行；hour → 该日有
//     daily_usage 行）→ 通道A已权威覆盖该日：无存储行的桶 = 通道A确认的
//     空桶（每 tick 采样、无增量即无行）→ 0（§10「已发生且 0 → 0」）。
//     不应用 request_log 兜底——否则小时边界偏斜（请求 12:59 完成、增量
//     13:01 采样归 13 点桶）会对同一请求双计，趋势总量 > summary。
//     3. 否则（该日无 daily_usage 行 = 通道A未覆盖该日）→ request_log 聚合
//     兜底（与 summary 的 B 兜底同构：通道A未背书的日子明细仍是证据）。
//   - 未观测桶（桶起点早于监控覆盖边界且无存储行）整体省略——不得显示为
//     真实柱：新装首观测前的 ring/list 回填小时若入趋势，会出现「摘要
//     1.2M vs 趋势 27M」同屏矛盾。边界 = MIN(engine_instances.first_seen_at)
//     （accounting.go 实例注册时刻 ≈ 通道A首观测时刻）；无实例注册（demo/
//     无引擎）→ 边界 0 = 全范围覆盖，行为与旧 TrendBuckets 一致。
//
// 稠密契约（覆盖范围内桶全在、空桶含 0、未来桶照常输出由前端判「未发生」）
// 与 §3.2 的「桶和 == Aggregate」不变式仅对纯 request_log 原语 TrendBuckets
// 保持；本函数的桶和 == summary 同范围总量（通道A行存在时精确相等）。
func (d *DB) TrendBucketsUnified(fromMS, toMS int64, granularity string) ([]model.TrendPoint, error) {
	gran := hourOrDay(granularity)
	rkBuckets, err := d.requestLogBucketsOn(fromMS, toMS, gran)
	if err != nil {
		return nil, err
	}

	// 覆盖边界：监控首次观测引擎实例的时刻（无注册 → 0 = 全范围覆盖）。
	coverageStart, err := d.monitorCoverageStartMS()
	if err != nil {
		return nil, err
	}

	fromDay := localDateMS(fromMS)
	toDay := localDateMS(toMS - 1) // toMS 为排他右界
	stored, coveredDays, err := d.storedTrendRowsOn(fromDay, toDay, gran)
	if err != nil {
		return nil, err
	}

	step := trendBucketStep(gran)
	cur := alignBucketStart(fromMS, gran)
	end := time.UnixMilli(toMS).In(time.Local)
	var pts []model.TrendPoint
	for cur.Before(end) {
		ts := cur.UnixMilli()
		dayKey := cur.Format("2006-01-02")
		switch {
		case stored[ts] != nil:
			// ① 存储聚合行（通道A权威）。
			pts = append(pts, trendPointFromBucket(ts, stored[ts]))
		case ts >= coverageStart:
			if coveredDays[dayKey] {
				// ② 权威日内的空桶：通道A确认无增量 → 真实 0。
				pts = append(pts, trendPointFromBucket(ts, nil))
			} else {
				// ③ 通道A未覆盖日：request_log 兜底（明细侧证据）。
				pts = append(pts, trendPointFromBucket(ts, rkBuckets[ts]))
			}
		default:
			// 未观测桶（覆盖边界前且无存储行）：整体省略，不作真实柱。
		}
		cur = cur.Add(step)
	}
	return pts, nil
}

// monitorCoverageStartMS 返回监控覆盖边界 = MIN(engine_instances.first_seen_at)
// （监控首次观测任一引擎实例的时刻；实例注册先于通道A首观测同 tick 发生）。
// 无实例注册（demo 模式/引擎从未观测）→ 0 = 全范围视为已覆盖。
func (d *DB) monitorCoverageStartMS() (int64, error) {
	var ms sql.NullInt64
	if err := d.db.QueryRow(`SELECT MIN(first_seen_at) FROM engine_instances`).Scan(&ms); err != nil {
		return 0, err
	}
	return ms.Int64, nil // NULL → 0（无注册 = 全范围覆盖）
}

// trendStoredKey 是存储聚合桶的键：hour 粒度 = 桶起点 unix ms；day 粒度 =
// 该日本地零点的 unix ms。用 time.Date 构造器（与 requestLogBucketsOn 的桶键
// 同一基准，DST 安全），两类键可直接合并比较。
func trendStoredKey(day string, hour int) (int64, error) {
	t, err := time.ParseInLocation("2006-01-02", day, time.Local)
	if err != nil {
		return 0, fmt.Errorf("趋势存储桶日期无效 %q: %w", day, err)
	}
	return time.Date(t.Year(), t.Month(), t.Day(), hour, 0, 0, 0, time.Local).UnixMilli(), nil
}

// storedTrendRowsOn 读取范围 [fromDay, toDay] 的存储聚合行并转桶键映射：
// hour 粒度读 usage_hourly（含 'empty' 桶——refresh 路径写入的确认空桶也是
// 权威「0」证据）；day 粒度读 daily_usage。coveredDays = 有 daily_usage 行的
// 本地日集合（通道A权威覆盖判定，两种粒度共用——日级权威性独立于小时粒度）。
func (d *DB) storedTrendRowsOn(fromDay, toDay, gran string) (map[int64]*trendBucket, map[string]bool, error) {
	stored := map[int64]*trendBucket{}
	coveredDays := map[string]bool{}

	// 权威日集合（日行存在 = 通道A覆盖该日）。
	rows, err := d.db.Query(`SELECT date FROM daily_usage WHERE date >= ? AND date <= ?`, fromDay, toDay)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var day string
		if err := rows.Scan(&day); err != nil {
			rows.Close()
			return nil, nil, err
		}
		coveredDays[day] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	if gran == "day" {
		drows, err := d.db.Query(`SELECT date, input_tokens, output_tokens, cached_tokens, requests
			FROM daily_usage WHERE date >= ? AND date <= ?`, fromDay, toDay)
		if err != nil {
			return nil, nil, err
		}
		defer drows.Close()
		for drows.Next() {
			var day string
			var b trendBucket
			if err := drows.Scan(&day, &b.in, &b.out, &b.cached, &b.requests); err != nil {
				return nil, nil, err
			}
			ts, err := trendStoredKey(day, 0)
			if err != nil {
				return nil, nil, err
			}
			stored[ts] = &b
		}
		return stored, coveredDays, drows.Err()
	}

	hrows, err := d.db.Query(`SELECT day, hour, input_tokens, output_tokens, cached_tokens, requests
		FROM usage_hourly WHERE day >= ? AND day <= ?`, fromDay, toDay)
	if err != nil {
		return nil, nil, err
	}
	defer hrows.Close()
	for hrows.Next() {
		var day string
		var hour int
		var b trendBucket
		if err := hrows.Scan(&day, &hour, &b.in, &b.out, &b.cached, &b.requests); err != nil {
			return nil, nil, err
		}
		ts, err := trendStoredKey(day, hour)
		if err != nil {
			return nil, nil, err
		}
		stored[ts] = &b
	}
	return stored, coveredDays, hrows.Err()
}

// DailyPage returns a page of daily_usage rows. sort ∈ date|requests|
// total_tokens|avg_decode_tok_s; order asc|desc.
func (d *DB) DailyPage(from, to string, page, pageSize int, sort, order string) (model.Paged[model.DailyStat], error) {
	var paged model.Paged[model.DailyStat]
	if !validSort(sort, dailySorts) {
		sort = "date"
	}
	if order != "asc" {
		order = "desc"
	}
	where := ""
	args := []any{}
	if from != "" && to != "" {
		where = "WHERE date >= ? AND date <= ?"
		args = append(args, from, to)
	} else if from != "" {
		where = "WHERE date >= ?"
		args = append(args, from)
	} else if to != "" {
		where = "WHERE date <= ?"
		args = append(args, to)
	}

	var total int64
	if err := d.db.QueryRow("SELECT COUNT(*) FROM daily_usage "+where, args...).Scan(&total); err != nil {
		return paged, err
	}
	paged.Total = total
	paged.Page = page
	paged.PageSize = pageSize
	paged.Items = []model.DailyStat{}

	q := fmt.Sprintf(`SELECT date, input_tokens, output_tokens, cached_tokens, total_tokens, requests, avg_decode_tok_s, completeness, gap_count, prefill_tokens
		FROM daily_usage %s ORDER BY %s %s LIMIT ? OFFSET ?`, where, sort, order)
	args = append(args, pageSize, (page-1)*pageSize)
	rows, err := d.db.Query(q, args...)
	if err != nil {
		return paged, err
	}
	defer rows.Close()
	for rows.Next() {
		var s model.DailyStat
		var avg float64
		if err := rows.Scan(&s.Date, &s.InputTokens, &s.OutputTokens, &s.CachedTokens,
			&s.TotalTokens, &s.Requests, &avg, &s.Completeness, &s.GapCount, &s.PrefillTokens); err != nil {
			return paged, err
		}
		// Stored 0 means "no valid decode samples" — render as null, never 0
		// (freeze doc §3.3).
		if avg > 0 {
			s.AvgDecodeTokS = &avg
		}
		// cached > input ⇒ unavailable (nil), never a truncated or
		// >1 ratio; the raw columns above keep the truth.
		if s.InputTokens > 0 && s.CachedTokens <= s.InputTokens {
			rate := float64(s.CachedTokens) / float64(s.InputTokens)
			s.CacheHitRate = &rate
		}
		paged.Items = append(paged.Items, s)
	}
	return paged, rows.Err()
}

var dailySorts = map[string]bool{"date": true, "requests": true, "total_tokens": true, "avg_decode_tok_s": true, "cached_tokens": true}

// RequestLogPage returns a page of request_log rows as DTO items. modelFilter
// and statusFilter are exact-match filters ("" = no filter); status ∈
// completed|interrupted|failed.
func (d *DB) RequestLogPage(from, to string, page, pageSize int, sort, order, modelFilter, statusFilter string) (model.Paged[model.RequestLogItem], error) {
	var paged model.Paged[model.RequestLogItem]
	if !validSort(sort, requestSorts) {
		sort = "started_at"
	}
	if order != "asc" {
		order = "desc"
	}
	where := ""
	args := []any{}
	if from != "" && to != "" {
		where = "WHERE started_at >= ? AND started_at < ?"
		fms, _, err := dayRangeMS(from)
		if err != nil {
			return paged, err
		}
		_, tems, err := dayRangeMS(to)
		if err != nil {
			return paged, err
		}
		args = append(args, fms, tems)
	} else if from != "" {
		where = "WHERE started_at >= ?"
		fms, _, err := dayRangeMS(from)
		if err != nil {
			return paged, err
		}
		args = append(args, fms)
	} else if to != "" {
		where = "WHERE started_at < ?"
		_, tems, err := dayRangeMS(to)
		if err != nil {
			return paged, err
		}
		args = append(args, tems)
	}
	if modelFilter != "" {
		if where == "" {
			where = "WHERE model = ?"
		} else {
			where += " AND model = ?"
		}
		args = append(args, modelFilter)
	}
	if statusFilter != "" {
		if where == "" {
			where = "WHERE status = ?"
		} else {
			where += " AND status = ?"
		}
		args = append(args, statusFilter)
	}

	var total int64
	if err := d.db.QueryRow("SELECT COUNT(*) FROM request_log "+where, args...).Scan(&total); err != nil {
		return paged, err
	}
	paged.Total = total
	paged.Page = page
	paged.PageSize = pageSize
	paged.Items = []model.RequestLogItem{}

	q := fmt.Sprintf(`SELECT id, started_at, model, status, input_tokens, output_tokens,
		cached_tokens, prefill_tokens, total_tokens, duration_ms, decode_tok_s, ttft_ms
		FROM request_log %s ORDER BY %s %s LIMIT ? OFFSET ?`, where, sort, order)
	args = append(args, pageSize, (page-1)*pageSize)
	rows, err := d.db.Query(q, args...)
	if err != nil {
		return paged, err
	}
	defer rows.Close()
	for rows.Next() {
		var it model.RequestLogItem
		if err := rows.Scan(&it.ID, &it.StartedAt, &it.Model, &it.Status, &it.InputTokens,
			&it.OutputTokens, &it.CachedTokens, &it.PrefillTokens, &it.TotalTokens, &it.DurationMs, &it.DecodeTokS,
			&it.TTFTMs); err != nil {
			return paged, err
		}
		paged.Items = append(paged.Items, it)
	}
	return paged, rows.Err()
}

var requestSorts = map[string]bool{
	"started_at": true, "input_tokens": true, "output_tokens": true,
	"total_tokens": true, "duration_ms": true, "cached_tokens": true,
}

func validSort(sort string, allowed map[string]bool) bool {
	return allowed[sort]
}

// IsValidDailySort reports whether sort is a valid daily_usage sort field.
// The valid set is the single source of truth shared with the API layer
// (GET /api/v1/usage/daily validates its sort param against it).
func IsValidDailySort(sort string) bool { return dailySorts[sort] }

// IsValidRequestSort reports whether sort is a valid request_log sort field
// (shared with GET /api/v1/usage/requests param validation).
func IsValidRequestSort(sort string) bool { return requestSorts[sort] }

// Prune deletes expired rows from both retention families (request details:
// request_log + request_content; history aggregates: daily_usage +
// usage_hourly). Kept as the historical name used by app settings — the body
// delegates to CleanupExpired (contract §五), which adds request_content and
// the retention defaults. Both families are independent: detail deletions
// never touch aggregates.
func (d *DB) Prune(requestRetentionDays, historyRetentionDays int, now time.Time) error {
	return d.CleanupExpired(requestRetentionDays, historyRetentionDays, now)
}

// dayRangeMS converts a local YYYY-MM-DD date to [startMS, endMS) bounds.
func dayRangeMS(date string) (int64, int64, error) {
	t, err := time.ParseInLocation("2006-01-02", date, time.Local)
	if err != nil {
		return 0, 0, fmt.Errorf("日期格式无效 %q(应为 YYYY-MM-DD)", date)
	}
	start := t.UnixMilli()
	// AddDate (not +24h) so DST-affected timezones stay correct (freeze doc §3.1).
	return start, t.AddDate(0, 0, 1).UnixMilli(), nil
}

// DayRangeMS is the exported variant used by handlers.
func DayRangeMS(date string) (int64, int64, error) { return dayRangeMS(date) }

// TodayBounds returns [todayStartMS, tomorrowStartMS) in the local timezone.
func TodayBounds(now time.Time) (int64, int64) {
	t := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	return t.UnixMilli(), t.AddDate(0, 0, 1).UnixMilli()
}

// MaxDailyDate returns the latest date present in daily_usage ("" when empty).
func (d *DB) MaxDailyDate() (string, error) {
	var date string
	err := d.db.QueryRow(`SELECT MAX(date) FROM daily_usage`).Scan(&date)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return date, err
}

// DailyUsageCount counts daily_usage rows for one date (seed idempotency).
func (d *DB) DailyUsageCount(date string) (int64, error) {
	var n int64
	err := d.db.QueryRow(`SELECT COUNT(*) FROM daily_usage WHERE date = ?`, date).Scan(&n)
	return n, err
}
