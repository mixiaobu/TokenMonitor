// phase35_test.go — Phase 3.5 storage-layer tests (contract
// docs/PHASE3.5-CONTRACT.md): v2→v3 migration + backup, channel-A delta
// idempotency/replay/reset/attribution, channel-B guarded upserts, retention
// independence, prefill round-trips, reconciliation coverage. All tests use
// throwaway DBs under t.TempDir() — the user database is never touched.
package storage

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// openTestDBAt opens a DB at an explicit path (migration tests need to
// control the file location for backup assertions).
func openTestDBAt(t *testing.T, path string) *DB {
	t.Helper()
	db, err := Open(path)
	if err != nil {
		t.Fatalf("Open(%s): %v", path, err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func scalarI64(t *testing.T, db *DB, query string, args ...any) int64 {
	t.Helper()
	var v int64
	if err := db.db.QueryRow(query, args...).Scan(&v); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return v
}

func gapCount(t *testing.T, db *DB, kind, day string) int64 {
	t.Helper()
	return scalarI64(t, db, `SELECT COUNT(*) FROM usage_gaps WHERE kind = ? AND day = ?`, kind, day)
}

// ---------------------------------------------------------------------------
// §二 migration: v2→v3, data preservation, consistency backup
// ---------------------------------------------------------------------------

// v2DDL is a faithful pre-3.5 (v2) schema — the exact tables a phase-3
// database carried before contract §2 raised the version.
const v2DDL = `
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
CREATE TABLE usage_hourly (
	day TEXT NOT NULL, hour INTEGER NOT NULL, input_tokens INTEGER NOT NULL,
	output_tokens INTEGER NOT NULL, cached_tokens INTEGER NOT NULL, total_tokens INTEGER NOT NULL,
	requests INTEGER NOT NULL, decode_ms INTEGER NOT NULL, completeness TEXT NOT NULL DEFAULT 'complete',
	PRIMARY KEY (day, hour)
);
CREATE TABLE engine_instances (
	instance_id TEXT PRIMARY KEY, engine_since INTEGER NOT NULL, "commit" TEXT NOT NULL,
	started INTEGER NOT NULL, first_seen_at INTEGER NOT NULL, last_seen_at INTEGER NOT NULL,
	totals_requests_at_first_seen INTEGER NOT NULL, restart_count INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE collector_checkpoints (
	instance_id TEXT PRIMARY KEY, last_request_id_seq INTEGER NOT NULL,
	totals_requests_at_checkpoint INTEGER NOT NULL, totals_prompt_at_checkpoint INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE usage_gaps (
	id INTEGER PRIMARY KEY AUTOINCREMENT, kind TEXT NOT NULL, instance_id TEXT NOT NULL,
	day TEXT NOT NULL, start_ts INTEGER NOT NULL, end_ts INTEGER NOT NULL,
	affected_estimate INTEGER NOT NULL, note TEXT NOT NULL, recorded_at INTEGER NOT NULL
);
CREATE INDEX idx_usage_gaps_day ON usage_gaps(day);
INSERT INTO daily_usage (date, input_tokens, output_tokens, cached_tokens, total_tokens, requests, avg_decode_tok_s, completeness, gap_count)
VALUES ('2026-12-19', 1000, 500, 300, 1500, 2, 150.0, 'complete', 0);
INSERT INTO request_log (id, engine_instance_id, model, started_at, ended_at, status, input_tokens, output_tokens, cached_tokens, prefill_tokens, total_tokens, duration_ms, decode_tok_s, finish_reason, ttft_ms)
VALUES ('legacy1', 'inst-1', 'm1', 1797000000000, 1797000005000, 'completed', 1000, 500, 300, NULL, 1500, 5000, 150.0, 'stop', 42.0);
INSERT INTO usage_hourly (day, hour, input_tokens, output_tokens, cached_tokens, total_tokens, requests, decode_ms, completeness)
VALUES ('2026-12-19', 9, 1000, 500, 300, 1500, 2, 3000, 'complete');
INSERT INTO collector_checkpoints (instance_id, last_request_id_seq, totals_requests_at_checkpoint, totals_prompt_at_checkpoint, updated_at)
VALUES ('inst-1', 5, 100, 1000, 1797000000000);
`

// TestPhase35MigrationV2ToV3 hand-builds a v2 database with rows in every
// table, migrates it, and pins: version 3, every existing row preserved, v3
// columns added with honest defaults (prefill NULL, generation 0), the
// pre-migration consistency backup created under backups/, and the backup
// NEVER overwritten by a second migration.
func TestPhase35MigrationV2ToV3(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "v2db.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open raw: %v", err)
	}
	if _, err := raw.Exec(v2DDL); err != nil {
		t.Fatalf("seed v2: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw: %v", err)
	}

	db := openTestDBAt(t, path)

	// Version stamped to 3.
	v, err := db.SchemaVersion()
	if err != nil {
		t.Fatalf("SchemaVersion: %v", err)
	}
	if v != 3 {
		t.Errorf("schema version = %d, want 3", v)
	}

	// v2 daily row preserved; v3 prefill column added as NULL (not tracked).
	row, err := db.DailyRow("2026-12-19")
	if err != nil {
		t.Fatalf("DailyRow after migration: %v", err)
	}
	if row.InputTokens != 1000 || row.OutputTokens != 500 || row.CachedTokens != 300 ||
		row.TotalTokens != 1500 || row.Requests != 2 || row.AvgDecodeTokS != 150.0 ||
		row.Completeness != "complete" || row.GapCount != 0 {
		t.Errorf("v2 daily row changed: %+v", row)
	}
	if row.PrefillTokens != nil {
		t.Errorf("v2 row prefill = %d, want NULL", *row.PrefillTokens)
	}

	// v2 request row preserved (ttft kept).
	rows, err := db.rowsBetween(0, 1<<62)
	if err != nil {
		t.Fatalf("rowsBetween: %v", err)
	}
	if len(rows) != 1 || rows[0].ID != "legacy1" || rows[0].TTFTMs == nil || *rows[0].TTFTMs != 42.0 {
		t.Errorf("v2 request rows = %+v, want [legacy1 ttft=42]", rows)
	}

	// v2 checkpoint preserved: channel-B anchor kept, v3 baseline columns
	// default to 0/NULL (they scan as 0).
	cp, err := db.LoadCheckpoint("inst-1")
	if err != nil {
		t.Fatalf("LoadCheckpoint after migration: %v", err)
	}
	if cp.LastRequestIDSeq != 5 || cp.TotalsRequestsAtCheckpoint != 100 ||
		cp.TotalsPromptAtCheckpoint != 1000 || cp.UpdatedAt != 1797000000000 {
		t.Errorf("v2 checkpoint changed: %+v", cp)
	}
	if cp.TotalsCachedAtCheckpoint != 0 || cp.TotalsWrittenAtCheckpoint != 0 ||
		cp.TotalsPromptMSAtCheckpoint != 0 || cp.TotalsDecodeMSAtCheckpoint != 0 || cp.Generation != 0 {
		t.Errorf("v3 checkpoint defaults = %+v, want zeros", cp)
	}

	// v2 usage_hourly row preserved.
	hb, err := db.UsageHourly("2026-12-19")
	if err != nil {
		t.Fatalf("UsageHourly after migration: %v", err)
	}
	if len(hb) == 0 || hb[0].Hour != 9 || hb[0].InputTokens != 1000 || hb[0].PrefillTokens != nil {
		t.Errorf("v2 hourly rows = %+v, want hour 9 with NULL prefill", hb)
	}

	// ---- consistency backup (contract §2 迁移前一致性备份) ----
	backup := filepath.Join(dir, "backups", "v2db-pre-phase3.5.db")
	fi, err := os.Stat(backup)
	if err != nil {
		t.Fatalf("backup missing: %v", err)
	}
	sizeBefore := fi.Size()

	// The backup must contain the PRE-migration state: the v2 daily row, and
	// no prefill_tokens column (proving it predates the v3 ALTER).
	bkp, err := sql.Open("sqlite", backup)
	if err != nil {
		t.Fatalf("open backup: %v", err)
	}
	defer bkp.Close()
	var date string
	var in int64
	if err := bkp.QueryRow(`SELECT date, input_tokens FROM daily_usage`).Scan(&date, &in); err != nil {
		t.Fatalf("backup daily_usage: %v", err)
	}
	if date != "2026-12-19" || in != 1000 {
		t.Errorf("backup daily row = (%q,%d), want (2026-12-19,1000)", date, in)
	}
	cols, err := bkp.Query(`SELECT name FROM pragma_table_info('daily_usage')`)
	if err != nil {
		t.Fatalf("backup pragma: %v", err)
	}
	hasPrefill := false
	for cols.Next() {
		var name string
		_ = cols.Scan(&name)
		if name == "prefill_tokens" {
			hasPrefill = true
		}
	}
	cols.Close()
	if hasPrefill {
		t.Errorf("backup contains prefill_tokens — it was taken AFTER the v3 ALTER")
	}

	// Second migration must NOT overwrite the backup (the snapshot stays the
	// original pre-migration state). Mark it, reopen, verify the mark survives.
	marker := []byte("\n-- migration-idempotence-marker --")
	f, err := os.OpenFile(backup, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatalf("mark backup: %v", err)
	}
	if _, err := f.Write(marker); err != nil {
		t.Fatalf("mark backup: %v", err)
	}
	_ = f.Close()

	db2 := openTestDBAt(t, path) // second Open → migrate runs again (no-op)
	if v, err := db2.SchemaVersion(); err != nil || v != 3 {
		t.Fatalf("second Open version = %d (err %v), want 3", v, err)
	}
	data, err := os.ReadFile(backup)
	if err != nil {
		t.Fatalf("read backup: %v", err)
	}
	if int64(len(data)) != sizeBefore+int64(len(marker)) {
		t.Errorf("backup size changed across second migration: %d, want %d", len(data), sizeBefore+int64(len(marker)))
	}
	// Data still intact after the double migration.
	if n := scalarI64(t, db2, `SELECT COUNT(*) FROM daily_usage`); n != 1 {
		t.Errorf("daily rows after double migration = %d, want 1", n)
	}
}

// TestFreshDBNoBackup pins that a database this build creates is NOT given a
// pointless pre-migration backup (there is no user data to protect).
func TestFreshDBNoBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fresh.db")
	db := openTestDBAt(t, path)
	if v, err := db.SchemaVersion(); err != nil || v != 3 {
		t.Fatalf("fresh version = %d (err %v), want 3", v, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "backups")); !os.IsNotExist(err) {
		t.Errorf("fresh DB created a backups/ dir (stat err = %v)", err)
	}
}

// TestMigrationKeepsUserDBIntact runs channel A against a migrated v2
// database to prove the migrated schema is fully functional: a NEW instance
// gets a clean first observation (ALTER-added columns behave like columns
// created whole), and the SEEDED v2 instance's checkpoint keeps its
// channel-B anchor (seq=5) while its baseline advances to the new totals.
func TestMigrationKeepsUserDBIntact(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "live.db")
	raw, _ := sql.Open("sqlite", path)
	if _, err := raw.Exec(v2DDL); err != nil {
		t.Fatalf("seed v2: %v", err)
	}
	_ = raw.Close()
	db := openTestDBAt(t, path)

	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)

	// Unknown instance → first observation on the ALTER-migrated table.
	res, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-2", At: at.UnixMilli(),
		Totals: ChannelATotals{Requests: 10, Prompt: 100, Cached: 40, Written: 20},
	})
	if err != nil {
		t.Fatalf("ApplyChannelADelta on migrated DB: %v", err)
	}
	if res.Outcome != OutcomeFirstObservation {
		t.Fatalf("outcome = %q, want first_observation", res.Outcome)
	}

	// Seeded v2 instance (baseline 100 req / 1000 prompt, seq=5, v3 columns
	// NULL): the delta applies on top for the v2 columns; the NULL v3 columns
	// contribute 0 — the engine's full 800 cached is its LIFETIME mass, and
	// dumping it into this one window would double-count the pre-upgrade
	// cached already in the v2 request_log-derived daily row and push
	// cached > input. The channel-B anchor survives the baseline advance.
	res, err = db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: at.Add(time.Hour).UnixMilli(),
		Totals: ChannelATotals{Requests: 150, Prompt: 2000, Cached: 800, Written: 400},
	})
	if err != nil {
		t.Fatalf("ApplyChannelADelta(inst-1): %v", err)
	}
	if res.Outcome != OutcomeApplied {
		t.Fatalf("inst-1 outcome = %q, want applied", res.Outcome)
	}
	row, err := db.DailyRow("2026-12-20")
	if err != nil {
		t.Fatalf("DailyRow: %v", err)
	}
	// Delta vs the v2 baseline (100 req / 1000 prompt) with the NULL v3 columns
	// held at the sample totals: +50 req, +1000 input, +0 output, +0 cached
	// (the unknown window mass is undercounted, never fabricated), prefill =
	// 1000−0 = 1000.
	if row.Requests != 50 || row.InputTokens != 1000 || row.OutputTokens != 0 || row.CachedTokens != 0 {
		t.Errorf("daily on migrated DB = req%d in%d out%d cached%d, want 50/1000/0/0 (NULL v3 mass must not dump)",
			row.Requests, row.InputTokens, row.OutputTokens, row.CachedTokens)
	}
	if row.PrefillTokens == nil || *row.PrefillTokens != 1000 {
		t.Errorf("prefill = %v, want 1000 (1000−0)", row.PrefillTokens)
	}
	cp, err := db.LoadCheckpoint("inst-1")
	if err != nil {
		t.Fatalf("LoadCheckpoint: %v", err)
	}
	if cp.LastRequestIDSeq != 5 {
		t.Errorf("channel-B anchor lost on re-baseline: seq = %d, want 5", cp.LastRequestIDSeq)
	}
	if cp.TotalsRequestsAtCheckpoint != 150 || cp.TotalsPromptAtCheckpoint != 2000 ||
		cp.TotalsCachedAtCheckpoint != 800 || cp.TotalsWrittenAtCheckpoint != 400 {
		t.Errorf("baseline not advanced to sample: %+v", cp)
	}
}

// ---------------------------------------------------------------------------
// §三 channel A: first observation, replay idempotency, reset, attribution
// ---------------------------------------------------------------------------

// TestChannelAFirstObservationAndReplay pins the restart-recovery contract:
// the first sample only baselines (no double count), the second applies
// exactly once, and TEN consecutive replays of the same sample (simulated
// restarts) never duplicate the delta.
func TestChannelAFirstObservationAndReplay(t *testing.T) {
	db := openTestDB(t)
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.Local)
	at1 := day.Add(10 * time.Hour).UnixMilli()
	at2 := day.Add(11 * time.Hour).UnixMilli()

	// First observation: baseline only.
	res, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: at1,
		Totals: ChannelATotals{Requests: 100, Prompt: 1000, Cached: 400, Written: 200, PromptMS: 5000, DecodeMS: 3000},
	})
	if err != nil {
		t.Fatalf("first sample: %v", err)
	}
	if res.Outcome != OutcomeFirstObservation {
		t.Fatalf("first outcome = %q, want first_observation", res.Outcome)
	}
	if n := scalarI64(t, db, `SELECT COUNT(*) FROM daily_usage`); n != 0 {
		t.Errorf("first observation wrote %d daily rows, want 0 (engine history predates monitor)", n)
	}
	cp, err := db.LoadCheckpoint("inst-1")
	if err != nil {
		t.Fatalf("LoadCheckpoint: %v", err)
	}
	if cp.TotalsRequestsAtCheckpoint != 100 || cp.TotalsPromptAtCheckpoint != 1000 ||
		cp.TotalsCachedAtCheckpoint != 400 || cp.TotalsWrittenAtCheckpoint != 200 ||
		cp.TotalsPromptMSAtCheckpoint != 5000 || cp.TotalsDecodeMSAtCheckpoint != 3000 {
		t.Errorf("baseline = %+v, want the first sample totals", cp)
	}
	// Channel B's anchor must survive the baseline write.
	if err := db.UpsertCheckpoint(Checkpoint{
		InstanceID: "inst-1", LastRequestIDSeq: 7,
		TotalsRequestsAtCheckpoint: 100, TotalsPromptAtCheckpoint: 1000,
		TotalsCachedAtCheckpoint: 400, TotalsWrittenAtCheckpoint: 200,
		TotalsPromptMSAtCheckpoint: 5000, TotalsDecodeMSAtCheckpoint: 3000,
		UpdatedAt: at1,
	}); err != nil {
		t.Fatalf("UpsertCheckpoint: %v", err)
	}

	// Second sample: applied exactly once.
	res, err = db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: at2,
		Totals: ChannelATotals{Requests: 105, Prompt: 1500, Cached: 600, Written: 350, PromptMS: 8000, DecodeMS: 6000},
	})
	if err != nil {
		t.Fatalf("second sample: %v", err)
	}
	if res.Outcome != OutcomeApplied {
		t.Fatalf("second outcome = %q, want applied", res.Outcome)
	}
	row, err := db.DailyRow("2026-12-20")
	if err != nil {
		t.Fatalf("DailyRow: %v", err)
	}
	if row.Requests != 5 || row.InputTokens != 500 || row.CachedTokens != 200 ||
		row.OutputTokens != 150 || row.TotalTokens != 650 {
		t.Errorf("daily after apply = req%d in%d out%d cached%d total%d, want 5/500/150/200/650",
			row.Requests, row.InputTokens, row.OutputTokens, row.CachedTokens, row.TotalTokens)
	}
	if row.PrefillTokens == nil || *row.PrefillTokens != 300 {
		t.Errorf("daily prefill = %v, want 300 (500−200)", row.PrefillTokens)
	}
	// avg_decode = output / (Σdecode_ms/1000) = 150/3 = 50.
	if row.AvgDecodeTokS != 50.0 {
		t.Errorf("avg_decode_tok_s = %v, want 50", row.AvgDecodeTokS)
	}
	// Hourly bucket 11 carries the delta.
	hb, err := db.UsageHourly("2026-12-20")
	if err != nil {
		t.Fatalf("UsageHourly: %v", err)
	}
	var h11 *int
	for i := range hb {
		if hb[i].Hour == 11 {
			h11 = &i
		}
	}
	if h11 == nil || hb[*h11].InputTokens != 500 || hb[*h11].OutputTokens != 150 ||
		hb[*h11].Requests != 5 || hb[*h11].DecodeMs != 3000 ||
		hb[*h11].PrefillTokens == nil || *hb[*h11].PrefillTokens != 300 {
		t.Errorf("hour 11 bucket = %+v, want in500 out150 req5 decode3000 prefill300", hb)
	}
	// Checkpoint advanced; channel-B anchor preserved.
	cp, err = db.LoadCheckpoint("inst-1")
	if err != nil {
		t.Fatalf("LoadCheckpoint: %v", err)
	}
	if cp.TotalsRequestsAtCheckpoint != 105 || cp.LastRequestIDSeq != 7 || cp.UpdatedAt != at2 {
		t.Errorf("checkpoint after apply = %+v, want totals@105 seq7 updated@at2", cp)
	}

	// TEN restart-replays of the same sample: all no_change, nothing moves.
	for i := 0; i < 10; i++ {
		res, err = db.ApplyChannelADelta(ChannelASample{
			InstanceID: "inst-1", At: at2,
			Totals: ChannelATotals{Requests: 105, Prompt: 1500, Cached: 600, Written: 350, PromptMS: 8000, DecodeMS: 6000},
		})
		if err != nil {
			t.Fatalf("replay %d: %v", i, err)
		}
		if res.Outcome != OutcomeNoChange {
			t.Fatalf("replay %d outcome = %q, want no_change", i, res.Outcome)
		}
	}
	row2, err := db.DailyRow("2026-12-20")
	if err != nil {
		t.Fatalf("DailyRow after replays: %v", err)
	}
	if row2.Requests != 5 || row2.InputTokens != 500 || row2.OutputTokens != 150 ||
		row2.TotalTokens != 650 || (row2.PrefillTokens != nil && *row2.PrefillTokens != 300) {
		t.Errorf("daily changed after 10 replays: %+v", row2)
	}
	if n := scalarI64(t, db, `SELECT COUNT(*) FROM usage_gaps`); n != 0 {
		t.Errorf("replays recorded %d gaps, want 0", n)
	}
}

// TestChannelAPre35NullBaselineRebases pins the Phase 3.5 follow-up fix for
// the cache_hit_rate > 1 upgrade shape: a checkpoint row written before the
// v2→v3 migration carries NULL in the four channel-A baseline columns (the
// migration adds them nullable, no default). getCheckpointOn COALESCEs them
// to 0, so diffing against that row applied the engine's ENTIRE cached mass
// (its instance lifetime) as one delta on the first post-upgrade tick —
// Phase 3.5 observed rate 1.656 on 2026-12-28 (A-cached 236M vs A-input
// ~143M). The fix: the v2 columns (requests/prompt — advanced by channel B
// on every flush) stay a valid baseline; the NULL v3 columns are held at the
// sample totals for this one window (delta 0 — the unknown mass is
// undercounted, never fabricated), and the next tick diffs against
// fully-observed baselines, keeping cached ≤ input.
func TestChannelAPre35NullBaselineRebases(t *testing.T) {
	db := openTestDB(t)
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.Local)
	at1 := day.Add(10 * time.Hour).UnixMilli()
	at2 := day.Add(11 * time.Hour).UnixMilli()
	// Pre-3.5 checkpoint state: the v2 columns populated (a 09:00 flush
	// anchor), the four v3 baseline columns NULL — an INSERT omitting them is
	// exactly what the migration left behind for every row that existed
	// before 3.5.
	if _, err := db.db.Exec(`INSERT INTO collector_checkpoints
		(instance_id, last_request_id_seq, totals_requests_at_checkpoint,
		 totals_prompt_at_checkpoint, updated_at)
		VALUES ('inst-1', 5, 100, 1000, ?)`, day.Add(9*time.Hour).UnixMilli()); err != nil {
		t.Fatalf("seed pre-3.5 checkpoint: %v", err)
	}

	// First post-upgrade sample: the engine's full cached mass (900) is its
	// LIFETIME mass, not this window's. Pre-fix the COALESCE-0 baseline
	// applied it whole against a +500 input window → cached 900 / input 500 →
	// rate 1.8 > 1. Post-fix the NULL v3 columns hold at the sample totals:
	// only the true v2 window mass applies (req +10, input +500, cached 0).
	res, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: at1,
		Totals: ChannelATotals{Requests: 110, Prompt: 1500, Cached: 900, Written: 200, PromptMS: 8000, DecodeMS: 5000},
	})
	if err != nil {
		t.Fatalf("post-upgrade sample: %v", err)
	}
	if res.Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q, want applied (the v2 requests/prompt baseline is valid)", res.Outcome)
	}
	row, err := db.DailyRow("2026-12-20")
	if err != nil {
		t.Fatalf("DailyRow: %v", err)
	}
	if row.Requests != 10 || row.InputTokens != 500 || row.OutputTokens != 0 || row.CachedTokens != 0 {
		t.Errorf("daily after post-upgrade sample = req%d in%d out%d cached%d, want 10/500/0/0 (NULL v3 mass must not dump)",
			row.Requests, row.InputTokens, row.OutputTokens, row.CachedTokens)
	}
	if row.CachedTokens > row.InputTokens {
		t.Errorf("cached %d > input %d: cache_hit_rate > 1 on the upgrade window", row.CachedTokens, row.InputTokens)
	}
	// The v3 baseline columns are no longer NULL after the advance.
	if n := scalarI64(t, db, `SELECT COUNT(*) FROM collector_checkpoints WHERE instance_id = 'inst-1'
		AND (totals_cached_at_checkpoint IS NULL OR totals_written_at_checkpoint IS NULL
			OR totals_prompt_ms_at_checkpoint IS NULL OR totals_decode_ms_at_checkpoint IS NULL)`); n != 0 {
		t.Errorf("%d NULL v3 baseline columns remain after the advance, want 0", n)
	}

	// Second sample: fully-observed baselines → the true window mass applies
	// and the day keeps cached ≤ input (rate ≤ 1) — the invariant Phase 3.5
	// violated.
	res, err = db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: at2,
		Totals: ChannelATotals{Requests: 115, Prompt: 2000, Cached: 1300, Written: 350, PromptMS: 10000, DecodeMS: 7000},
	})
	if err != nil {
		t.Fatalf("second sample: %v", err)
	}
	if res.Outcome != OutcomeApplied {
		t.Fatalf("second outcome = %q, want applied", res.Outcome)
	}
	row, err = db.DailyRow("2026-12-20")
	if err != nil {
		t.Fatalf("DailyRow: %v", err)
	}
	if row.Requests != 15 || row.InputTokens != 1000 || row.OutputTokens != 150 || row.CachedTokens != 400 {
		t.Errorf("daily = req%d in%d out%d cached%d, want 15/1000/150/400",
			row.Requests, row.InputTokens, row.OutputTokens, row.CachedTokens)
	}
	if row.CachedTokens > row.InputTokens {
		t.Errorf("cached %d > input %d: cache_hit_rate > 1 on consistent data", row.CachedTokens, row.InputTokens)
	}
	if row.PrefillTokens == nil || *row.PrefillTokens != 600 {
		t.Errorf("prefill = %v, want 600 (1000−400)", row.PrefillTokens)
	}
	cp, err := db.LoadCheckpoint("inst-1")
	if err != nil {
		t.Fatalf("LoadCheckpoint: %v", err)
	}
	if cp.LastRequestIDSeq != 5 {
		t.Errorf("LastRequestIDSeq = %d, want 5 (channel B's anchor must survive)", cp.LastRequestIDSeq)
	}
	if cp.TotalsCachedAtCheckpoint != 1300 || cp.TotalsDecodeMSAtCheckpoint != 7000 {
		t.Errorf("baseline = %+v, want the second sample totals", cp)
	}
	if n := scalarI64(t, db, `SELECT COUNT(*) FROM usage_gaps`); n != 0 {
		t.Errorf("upgrade-window handling recorded %d gaps, want 0 (not a continuity gap)", n)
	}
}

// TestChannelACounterReset pins §三: Δ<0 records usage_gaps(kind=
// counter_reset), NEVER decrements aggregates, re-bases the checkpoint, and
// the next forward delta applies cleanly from the new baseline.
func TestChannelACounterReset(t *testing.T) {
	db := openTestDB(t)
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.Local)
	at := func(h int) int64 { return day.Add(time.Duration(h) * time.Hour).UnixMilli() }

	mustApply := func(s ChannelASample, want string) {
		t.Helper()
		res, err := db.ApplyChannelADelta(s)
		if err != nil {
			t.Fatalf("ApplyChannelADelta(%+v): %v", s.Totals, err)
		}
		if res.Outcome != want {
			t.Fatalf("outcome = %q, want %q (totals %+v)", res.Outcome, want, s.Totals)
		}
	}
	mustApply(ChannelASample{InstanceID: "inst-1", At: at(10),
		Totals: ChannelATotals{Requests: 100, Prompt: 1000, Cached: 400, Written: 200}}, OutcomeFirstObservation)
	mustApply(ChannelASample{InstanceID: "inst-1", At: at(11),
		Totals: ChannelATotals{Requests: 110, Prompt: 1600, Cached: 700, Written: 400}}, OutcomeApplied)

	row, err := db.DailyRow("2026-12-20")
	if err != nil {
		t.Fatalf("DailyRow: %v", err)
	}
	if row.Requests != 10 || row.InputTokens != 600 || row.OutputTokens != 200 {
		t.Fatalf("daily before reset = %+v, want req10 in600 out200", row)
	}

	// Engine restarts: every counter falls below the baseline.
	mustApply(ChannelASample{InstanceID: "inst-1", At: at(12),
		Totals: ChannelATotals{Requests: 5, Prompt: 100, Cached: 40, Written: 10}}, OutcomeCounterReset)

	row2, err := db.DailyRow("2026-12-20")
	if err != nil {
		t.Fatalf("DailyRow after reset: %v", err)
	}
	if row2.Requests != 10 || row2.InputTokens != 600 || row2.OutputTokens != 200 {
		t.Errorf("reset decremented aggregates: %+v (want unchanged 10/600/200)", row2)
	}
	if n := gapCount(t, db, "counter_reset", "2026-12-20"); n != 1 {
		t.Errorf("counter_reset gaps = %d, want 1", n)
	}
	cp, err := db.LoadCheckpoint("inst-1")
	if err != nil {
		t.Fatalf("LoadCheckpoint: %v", err)
	}
	if cp.TotalsRequestsAtCheckpoint != 5 || cp.TotalsPromptAtCheckpoint != 100 {
		t.Errorf("checkpoint not re-based: %+v", cp)
	}

	// Forward delta from the re-based baseline applies on top (no double count).
	mustApply(ChannelASample{InstanceID: "inst-1", At: at(13),
		Totals: ChannelATotals{Requests: 8, Prompt: 300, Cached: 100, Written: 60}}, OutcomeApplied)
	row3, err := db.DailyRow("2026-12-20")
	if err != nil {
		t.Fatalf("DailyRow after reset+apply: %v", err)
	}
	if row3.Requests != 13 || row3.InputTokens != 800 || row3.OutputTokens != 250 || row3.CachedTokens != 360 {
		t.Errorf("daily after reset+apply = req%d in%d out%d cached%d, want 13/800/250/360",
			row3.Requests, row3.InputTokens, row3.OutputTokens, row3.CachedTokens)
	}
}

// TestChannelAStaleSampleNoRollback pins out-of-order safety: a sample older
// than the checkpoint advances nothing and never moves updated_at backwards.
func TestChannelAStaleSampleNoRollback(t *testing.T) {
	db := openTestDB(t)
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.Local)
	at1 := day.Add(10 * time.Hour).UnixMilli()
	at2 := day.Add(12 * time.Hour).UnixMilli()
	stale := day.Add(8 * time.Hour).UnixMilli() // older than the checkpoint

	totals := ChannelATotals{Requests: 10, Prompt: 100, Cached: 40, Written: 20}
	if _, err := db.ApplyChannelADelta(ChannelASample{InstanceID: "inst-1", At: at1, Totals: totals}); err != nil {
		t.Fatalf("first: %v", err)
	}
	if _, err := db.ApplyChannelADelta(ChannelASample{InstanceID: "inst-1", At: at2, Totals: totals}); err != nil {
		t.Fatalf("second: %v", err)
	}
	// Stale sample, same totals → no_change; updated_at must stay at at2.
	res, err := db.ApplyChannelADelta(ChannelASample{InstanceID: "inst-1", At: stale, Totals: totals})
	if err != nil {
		t.Fatalf("stale: %v", err)
	}
	if res.Outcome != OutcomeNoChange {
		t.Errorf("stale outcome = %q, want no_change", res.Outcome)
	}
	cp, err := db.LoadCheckpoint("inst-1")
	if err != nil {
		t.Fatalf("LoadCheckpoint: %v", err)
	}
	if cp.UpdatedAt != at2 {
		t.Errorf("updated_at regressed to %d, want %d", cp.UpdatedAt, at2)
	}
	// Stale sample WITH new totals: delta computed against the (newer) baseline
	// — requests equal → still no_change here; a backwards counter would be a
	// reset, which TestChannelACounterReset covers.
}

// TestChannelABigNumbersAndRingOverflow pins int64 fidelity: deltas larger
// than 1e10 and ring-overflow-sized request counts (one sample carrying 100k
// requests after the collector's buffer overflowed) survive exactly.
func TestChannelABigNumbersAndRingOverflow(t *testing.T) {
	db := openTestDB(t)
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.Local)
	at := func(h int) int64 { return day.Add(time.Duration(h) * time.Hour).UnixMilli() }

	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: at(0), Totals: ChannelATotals{},
	}); err != nil {
		t.Fatalf("first: %v", err)
	}
	const (
		reqs    = 100000      // ring-overflow-sized single delta
		prompt  = 12345678901 // > 1e10 — must not truncate
		cached  = 5000000000
		written = 6000000000
	)
	res, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: at(1),
		Totals: ChannelATotals{Requests: reqs, Prompt: prompt, Cached: cached, Written: written,
			PromptMS: 99999999999, DecodeMS: 88888888888},
	})
	if err != nil {
		t.Fatalf("big sample: %v", err)
	}
	if res.Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q, want applied", res.Outcome)
	}
	row, err := db.DailyRow("2026-12-20")
	if err != nil {
		t.Fatalf("DailyRow: %v", err)
	}
	if row.Requests != reqs {
		t.Errorf("requests = %d, want %d (ring overflow truncated?)", row.Requests, reqs)
	}
	if row.InputTokens != prompt {
		t.Errorf("input = %d, want %d (>1e10 truncated?)", row.InputTokens, prompt)
	}
	if row.OutputTokens != written || row.CachedTokens != cached {
		t.Errorf("out/cached = %d/%d, want %d/%d", row.OutputTokens, row.CachedTokens, written, cached)
	}
	var wantPrefill int64 = prompt - cached
	if row.PrefillTokens == nil || *row.PrefillTokens != wantPrefill {
		t.Errorf("prefill = %v, want %d", row.PrefillTokens, wantPrefill)
	}
	// Hourly bucket agrees.
	hb, err := db.UsageHourly("2026-12-20")
	if err != nil {
		t.Fatalf("UsageHourly: %v", err)
	}
	for _, b := range hb {
		if b.Hour == 1 && b.InputTokens != prompt {
			t.Errorf("hour 1 input = %d, want %d", b.InputTokens, prompt)
		}
	}
}

// TestChannelACrossDayEstimatedTime pins the cross-midnight rule: a window
// spanning local midnight WITHOUT collector attribution lands wholly on the
// sample day, flags it completeness='estimated_time', and records an
// usage_gaps(kind=unattributed) row — it is NOT silently split or dropped.
// With exact Attribution, every day is exact and no estimated flag appears.
func TestChannelACrossDayEstimatedTime(t *testing.T) {
	db := openTestDB(t)
	day1 := time.Date(2026, 12, 20, 0, 0, 0, 0, time.Local)
	day2 := day1.AddDate(0, 0, 1)
	at1 := day1.Add(23*time.Hour + 30*time.Minute).UnixMilli()
	at2 := day2.Add(30 * time.Minute).UnixMilli()

	// Baseline late on day1.
	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: at1,
		Totals: ChannelATotals{Requests: 100, Prompt: 1000, Cached: 400, Written: 200},
	}); err != nil {
		t.Fatalf("first: %v", err)
	}
	// Cross-midnight delta, no attribution.
	res, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: at2,
		Totals: ChannelATotals{Requests: 105, Prompt: 1500, Cached: 600, Written: 500},
	})
	if err != nil {
		t.Fatalf("cross-day sample: %v", err)
	}
	if res.Outcome != OutcomeApplied || !res.CrossDay {
		t.Fatalf("cross-day result = %+v, want applied+CrossDay", res)
	}
	if len(res.Days) != 1 || res.Days[0] != "2026-12-21" {
		t.Errorf("days = %v, want [2026-12-21] (sample day)", res.Days)
	}
	row, err := db.DailyRow("2026-12-21")
	if err != nil {
		t.Fatalf("DailyRow day2: %v", err)
	}
	if row.Requests != 5 || row.InputTokens != 500 || row.Completeness != "estimated_time" {
		t.Errorf("day2 row = req%d in%d comp%q, want 5/500/estimated_time",
			row.Requests, row.InputTokens, row.Completeness)
	}
	if n := gapCount(t, db, "unattributed", "2026-12-21"); n != 1 {
		t.Errorf("unattributed gaps = %d, want 1", n)
	}
	// day1 has no daily row (first observation created none; the delta went to
	// day2) — honest absence, never fabricated zeros.
	if n, _ := db.DailyUsageCount("2026-12-20"); n != 0 {
		t.Errorf("day1 daily rows = %d, want 0", n)
	}
}

// TestChannelAAttributionExactSplit pins the attribution path: an exact
// multi-day/multi-hour split lands per bucket, the daily row gets the FULL
// day totals (not the first bucket's), and no estimated flag is raised.
func TestChannelAAttributionExactSplit(t *testing.T) {
	db := openTestDB(t)
	day1 := time.Date(2026, 12, 20, 0, 0, 0, 0, time.Local)
	day2 := day1.AddDate(0, 0, 1)
	at1 := day1.Add(23 * time.Hour).UnixMilli()
	at2 := day2.Add(1 * time.Hour).UnixMilli()

	if _, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: at1,
		Totals: ChannelATotals{Requests: 100, Prompt: 1000, Cached: 400, Written: 200},
	}); err != nil {
		t.Fatalf("first: %v", err)
	}
	// Exact split: part of the window belongs to day1 23h, part to day2 1h.
	res, err := db.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-1", At: at2,
		Totals: ChannelATotals{Requests: 110, Prompt: 2000, Cached: 800, Written: 600},
		Attribution: []ChannelAAttribution{
			{Day: "2026-12-20", Hour: 23, Totals: ChannelATotals{Requests: 4, Prompt: 400, Cached: 160, Written: 200}},
			{Day: "2026-12-21", Hour: 1, Totals: ChannelATotals{Requests: 6, Prompt: 600, Cached: 240, Written: 200}},
		},
	})
	if err != nil {
		t.Fatalf("attributed sample: %v", err)
	}
	if res.Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q, want applied", res.Outcome)
	}
	if len(res.Days) != 2 {
		t.Errorf("days = %v, want both days", res.Days)
	}
	if n := gapCount(t, db, "unattributed", "2026-12-21"); n != 0 {
		t.Errorf("attributed split recorded %d unattributed gaps, want 0", n)
	}
	r1, err := db.DailyRow("2026-12-20")
	if err != nil {
		t.Fatalf("DailyRow day1: %v", err)
	}
	if r1.Requests != 4 || r1.InputTokens != 400 || r1.Completeness != "complete" {
		t.Errorf("day1 = req%d in%d comp%q, want 4/400/complete", r1.Requests, r1.InputTokens, r1.Completeness)
	}
	r2, err := db.DailyRow("2026-12-21")
	if err != nil {
		t.Fatalf("DailyRow day2: %v", err)
	}
	if r2.Requests != 6 || r2.InputTokens != 600 || r2.Completeness != "complete" {
		t.Errorf("day2 = req%d in%d comp%q, want 6/600/complete", r2.Requests, r2.InputTokens, r2.Completeness)
	}

	// Same-day multi-hour attribution: the daily row must sum ALL buckets.
	db2 := openTestDB(t)
	d1 := time.Date(2026, 12, 22, 0, 0, 0, 0, time.Local)
	if _, err := db2.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-2", At: d1.Add(9 * time.Hour).UnixMilli(),
		Totals: ChannelATotals{Requests: 1, Prompt: 10, Cached: 4, Written: 2},
	}); err != nil {
		t.Fatalf("first: %v", err)
	}
	if _, err := db2.ApplyChannelADelta(ChannelASample{
		InstanceID: "inst-2", At: d1.Add(11 * time.Hour).UnixMilli(),
		Totals: ChannelATotals{Requests: 11, Prompt: 610, Cached: 244, Written: 272},
		Attribution: []ChannelAAttribution{
			{Day: "2026-12-22", Hour: 10, Totals: ChannelATotals{Requests: 2, Prompt: 200, Cached: 80, Written: 100}},
			{Day: "2026-12-22", Hour: 11, Totals: ChannelATotals{Requests: 8, Prompt: 400, Cached: 160, Written: 170}},
		},
	}); err != nil {
		t.Fatalf("multi-hour: %v", err)
	}
	mr, err := db2.DailyRow("2026-12-22")
	if err != nil {
		t.Fatalf("DailyRow multi-hour: %v", err)
	}
	if mr.Requests != 10 || mr.InputTokens != 600 || mr.OutputTokens != 270 || mr.CachedTokens != 240 {
		t.Errorf("multi-hour daily = req%d in%d out%d cached%d, want 10/600/270/240 (both buckets)",
			mr.Requests, mr.InputTokens, mr.OutputTokens, mr.CachedTokens)
	}
	hb, err := db2.UsageHourly("2026-12-22")
	if err != nil {
		t.Fatalf("UsageHourly multi-hour: %v", err)
	}
	byHour := map[int]int64{}
	for _, b := range hb {
		byHour[b.Hour] = b.InputTokens
	}
	if byHour[10] != 200 || byHour[11] != 400 {
		t.Errorf("hourly in = %v, want {10:200, 11:400}", byHour)
	}
}

// TestChannelARejectsBadSamples pins input validation.
func TestChannelARejectsBadSamples(t *testing.T) {
	db := openTestDB(t)
	if _, err := db.ApplyChannelADelta(ChannelASample{At: 1, Totals: ChannelATotals{}}); err == nil {
		t.Error("empty instance_id accepted")
	}
	if _, err := db.ApplyChannelADelta(ChannelASample{InstanceID: "i", At: 0, Totals: ChannelATotals{}}); err == nil {
		t.Error("zero At accepted")
	}
	if _, err := db.ApplyChannelADelta(ChannelASample{InstanceID: "i", At: 1,
		Attribution: []ChannelAAttribution{{Day: "2026-13-99", Hour: 0}}}); err == nil {
		t.Error("bad attribution date accepted")
	}
	if _, err := db.ApplyChannelADelta(ChannelASample{InstanceID: "i", At: 1,
		Attribution: []ChannelAAttribution{{Day: "2026-12-20", Hour: 24}}}); err == nil {
		t.Error("hour 24 accepted")
	}
}

// ---------------------------------------------------------------------------
// §四 channel B: guarded upserts
// ---------------------------------------------------------------------------

// TestChannelBUpsertRequestLog pins channel B's canonical write: composite
// primary key, terminal-only storage, idempotent replay, and the guards
// (nullable fields never lose a stored value; terminal status never downgrades).
func TestChannelBUpsertRequestLog(t *testing.T) {
	db := openTestDB(t)
	day := time.Date(2026, 12, 20, 9, 0, 0, 0, time.Local)

	rows := []RequestLogRow{
		{
			ID: "r1", EngineInstanceID: "inst-1", Model: "m1",
			StartedAt: day.UnixMilli(), EndedAt: i64Ptr(day.Add(5 * time.Second).UnixMilli()),
			Status: "completed", InputTokens: 1000, OutputTokens: 500, CachedTokens: 300,
			PrefillTokens: i64Ptr(700), TotalTokens: 1500, DurationMs: 5000,
			DecodeTokS: f64Ptr(150.0), FinishReason: strPtr("stop"), TTFTMs: f64Ptr(123.0),
		},
		{ID: "r2", EngineInstanceID: "inst-1", Model: "m1", StartedAt: day.UnixMilli(), Status: "queued"},
		{ID: "r3", EngineInstanceID: "inst-1", Model: "m1", StartedAt: day.UnixMilli(), Status: "generating"},
	}
	n, err := db.UpsertRequestLog(rows)
	if err != nil {
		t.Fatalf("UpsertRequestLog: %v", err)
	}
	if n != 1 {
		t.Errorf("stored = %d, want 1 (only the terminal row)", n)
	}
	if cnt := scalarI64(t, db, `SELECT COUNT(*) FROM request_log`); cnt != 1 {
		t.Errorf("request_log rows = %d, want 1 (queued/generating skipped)", cnt)
	}
	// Composite primary key.
	var id string
	if err := db.db.QueryRow(`SELECT id FROM request_log`).Scan(&id); err != nil {
		t.Fatalf("read id: %v", err)
	}
	if id != "inst-1:r1" {
		t.Errorf("id = %q, want inst-1:r1", id)
	}

	// Replay: same rows → idempotent, still one row, same values.
	if _, err := db.UpsertRequestLog(rows); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if cnt := scalarI64(t, db, `SELECT COUNT(*) FROM request_log`); cnt != 1 {
		t.Errorf("rows after replay = %d, want 1", cnt)
	}

	// Guards: a degraded re-delivery (nil nullable fields, downgraded status)
	// must NOT erase stored values.
	degraded := []RequestLogRow{{
		ID: "inst-1:r1", EngineInstanceID: "inst-1", Model: "m1",
		StartedAt: day.UnixMilli(), EndedAt: nil,
		Status: "interrupted", InputTokens: 1000, OutputTokens: 500, CachedTokens: 300,
		PrefillTokens: nil, TotalTokens: 1500, DurationMs: 5000,
		DecodeTokS: nil, FinishReason: nil, TTFTMs: nil,
	}}
	if _, err := db.UpsertRequestLog(degraded); err != nil {
		t.Fatalf("degraded upsert: %v", err)
	}
	got, err := db.rowsBetween(day.Add(-time.Hour).UnixMilli(), day.Add(time.Hour).UnixMilli())
	if err != nil {
		t.Fatalf("rowsBetween: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("rows = %d, want 1", len(got))
	}
	r := got[0]
	if r.Status != "completed" {
		t.Errorf("status downgraded to %q, want completed", r.Status)
	}
	if r.EndedAt == nil || *r.EndedAt != day.Add(5*time.Second).UnixMilli() {
		t.Errorf("ended_at lost: %v", r.EndedAt)
	}
	if r.PrefillTokens == nil || *r.PrefillTokens != 700 {
		t.Errorf("prefill lost: %v", r.PrefillTokens)
	}
	if r.DecodeTokS == nil || *r.DecodeTokS != 150.0 {
		t.Errorf("decode_tok_s lost: %v", r.DecodeTokS)
	}
	if r.FinishReason == nil || *r.FinishReason != "stop" {
		t.Errorf("finish_reason lost: %v", r.FinishReason)
	}
	if r.TTFTMs == nil || *r.TTFTMs != 123.0 {
		t.Errorf("ttft lost: %v", r.TTFTMs)
	}

	// Two instances, same bare request id → two distinct rows.
	two := []RequestLogRow{
		{ID: "same", EngineInstanceID: "inst-A", Model: "m", StartedAt: day.UnixMilli(), Status: "completed"},
		{ID: "same", EngineInstanceID: "inst-B", Model: "m", StartedAt: day.UnixMilli(), Status: "completed"},
	}
	if _, err := db.UpsertRequestLog(two); err != nil {
		t.Fatalf("two-instance upsert: %v", err)
	}
	if cnt := scalarI64(t, db, `SELECT COUNT(*) FROM request_log`); cnt != 3 {
		t.Errorf("rows = %d, want 3 (composite keys keep instances apart)", cnt)
	}
	// Ids that already carry the prefix are not double-prefixed.
	if got := compositeRequestID("inst-A", "inst-A:same"); got != "inst-A:same" {
		t.Errorf("compositeRequestID double-prefixed: %q", got)
	}
}

// TestChannelBUpsertRequestContent pins the COALESCE guard: empty/NULL
// incoming fields never overwrite stored non-empty values; enrichment fills
// gaps; created_at 0 stores NULL and a later real value wins.
func TestChannelBUpsertRequestContent(t *testing.T) {
	db := openTestDB(t)
	full := RequestContentRow{
		ID: "inst-1:r1", Model: "m1", OutputText: "hello", ReasoningText: "think",
		ToolCallsJSON: `["tc1"]`, CreatedAt: 1797000000000,
	}
	if err := db.UpsertRequestContent(full); err != nil {
		t.Fatalf("UpsertRequestContent: %v", err)
	}
	got, err := db.GetRequestContent("inst-1:r1")
	if err != nil {
		t.Fatalf("GetRequestContent: %v", err)
	}
	if got.OutputText != "hello" || got.ReasoningText != "think" || got.ToolCallsJSON != `["tc1"]` ||
		got.CreatedAt != 1797000000000 {
		t.Errorf("stored = %+v, want the full row", got)
	}

	// Partial re-delivery: empty output must NOT erase "hello"; reasoning can
	// still be enriched.
	partial := RequestContentRow{ID: "inst-1:r1", Model: "m1", OutputText: "", ReasoningText: "more", CreatedAt: 0}
	if err := db.UpsertRequestContent(partial); err != nil {
		t.Fatalf("partial upsert: %v", err)
	}
	got, err = db.GetRequestContent("inst-1:r1")
	if err != nil {
		t.Fatalf("GetRequestContent: %v", err)
	}
	if got.OutputText != "hello" {
		t.Errorf("output erased by empty re-delivery: %q", got.OutputText)
	}
	if got.ReasoningText != "more" {
		t.Errorf("reasoning not enriched: %q", got.ReasoningText)
	}
	if got.CreatedAt != 1797000000000 {
		t.Errorf("created_at lost on zero re-delivery: %d", got.CreatedAt)
	}

	// created_at NULL → later real value fills in.
	if err := db.UpsertRequestContent(RequestContentRow{ID: "inst-1:r2", OutputText: "x"}); err != nil {
		t.Fatalf("upsert r2: %v", err)
	}
	got, err = db.GetRequestContent("inst-1:r2")
	if err != nil {
		t.Fatalf("GetRequestContent r2: %v", err)
	}
	if got.CreatedAt != 0 {
		t.Errorf("r2 created_at = %d, want 0 (NULL)", got.CreatedAt)
	}
	if err := db.UpsertRequestContent(RequestContentRow{ID: "inst-1:r2", CreatedAt: 42}); err != nil {
		t.Fatalf("upsert r2 created_at: %v", err)
	}
	got, _ = db.GetRequestContent("inst-1:r2")
	if got.CreatedAt != 42 {
		t.Errorf("r2 created_at = %d, want 42", got.CreatedAt)
	}
	if _, err := db.GetRequestContent("missing"); err != sql.ErrNoRows {
		t.Errorf("missing content err = %v, want sql.ErrNoRows", err)
	}
}

// ---------------------------------------------------------------------------
// §五 retention: independence
// ---------------------------------------------------------------------------

// TestCleanupIndependence pins the contract §五 guarantee: deleting expired
// DETAIL (request_log + request_content) leaves HISTORY aggregates
// (daily_usage/usage_hourly) completely untouched, and vice versa — no
// recompute, ever.
func TestCleanupIndependence(t *testing.T) {
	db := openTestDB(t)
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.Local)
	dayAgo := func(days int) time.Time { return now.AddDate(0, 0, -days) }

	// Detail rows: 45 days old (expired at 30) and 10 days old (kept).
	oldMS, recentMS := dayAgo(45).UnixMilli(), dayAgo(10).UnixMilli()
	rows := []RequestLogRow{
		{ID: "old", EngineInstanceID: "inst-1", Model: "m", StartedAt: oldMS, Status: "completed"},
		{ID: "recent", EngineInstanceID: "inst-1", Model: "m", StartedAt: recentMS, Status: "completed"},
	}
	if _, err := db.UpsertRequestLog(rows); err != nil {
		t.Fatalf("UpsertRequestLog: %v", err)
	}
	for _, id := range []string{"inst-1:old", "inst-1:recent"} {
		if err := db.UpsertRequestContent(RequestContentRow{ID: id, OutputText: "t", CreatedAt: 0}); err != nil {
			t.Fatalf("content %s: %v", id, err)
		}
	}
	// A content row with UNKNOWN age must survive every cleanup.
	if err := db.UpsertRequestContent(RequestContentRow{ID: "inst-1:unknown-age", OutputText: "u"}); err != nil {
		t.Fatalf("unknown-age content: %v", err)
	}
	// Fix the ages explicitly (created_at drives content expiry).
	if _, err := db.db.Exec(`UPDATE request_content SET created_at = ? WHERE id = 'inst-1:old'`, oldMS); err != nil {
		t.Fatalf("age old: %v", err)
	}
	if _, err := db.db.Exec(`UPDATE request_content SET created_at = ? WHERE id = 'inst-1:recent'`, recentMS); err != nil {
		t.Fatalf("age recent: %v", err)
	}

	// History rows: 180, 100 and 10 days old — all within a 366-day window.
	for _, d := range []struct {
		date string
		in   int64
	}{{"2026-07-01", 180}, {"2026-09-19", 100}, {"2026-12-18", 10}} {
		if err := db.UpsertDailyUsage(DailyUsageRow{
			Date: d.date, InputTokens: d.in, OutputTokens: d.in, CachedTokens: 0,
			TotalTokens: d.in * 2, Requests: 1,
		}); err != nil {
			t.Fatalf("daily %s: %v", d.date, err)
		}
		if _, err := db.db.Exec(`INSERT INTO usage_hourly (day, hour, input_tokens, output_tokens, cached_tokens, total_tokens, requests, decode_ms, completeness) VALUES (?, 0, ?, ?, 0, ?, 1, 0, 'complete')`,
			d.date, d.in, d.in, d.in*2); err != nil {
			t.Fatalf("hourly %s: %v", d.date, err)
		}
	}

	// First cleanup: 30-day detail / 366-day history.
	if err := db.CleanupExpired(30, 366, now); err != nil {
		t.Fatalf("CleanupExpired(30,366): %v", err)
	}
	if n := scalarI64(t, db, `SELECT COUNT(*) FROM request_log WHERE started_at < ?`, dayAgo(30).UnixMilli()); n != 0 {
		t.Errorf("45-day-old detail survived: %d rows", n)
	}
	if n := scalarI64(t, db, `SELECT COUNT(*) FROM request_log`); n != 1 {
		t.Errorf("recent detail lost: %d rows remain, want 1", n)
	}
	if n := scalarI64(t, db, `SELECT COUNT(*) FROM request_content WHERE created_at IS NOT NULL AND created_at < ?`, dayAgo(30).UnixMilli()); n != 0 {
		t.Errorf("45-day-old content survived: %d rows", n)
	}
	if n := scalarI64(t, db, `SELECT COUNT(*) FROM request_content WHERE id = 'inst-1:unknown-age'`); n != 1 {
		t.Errorf("unknown-age content deleted, want kept")
	}
	// THE independence assertion: all 180-day aggregates untouched.
	if n := scalarI64(t, db, `SELECT COUNT(*) FROM daily_usage`); n != 3 {
		t.Errorf("daily rows = %d after detail cleanup, want 3 (untouched)", n)
	}
	if n := scalarI64(t, db, `SELECT COUNT(*) FROM usage_hourly`); n != 3 {
		t.Errorf("hourly rows = %d after detail cleanup, want 3 (untouched)", n)
	}
	if v := scalarI64(t, db, `SELECT input_tokens FROM daily_usage WHERE date = '2026-07-01'`); v != 180 {
		t.Errorf("180-day aggregate changed: %d", v)
	}

	// Second cleanup: same detail window, 90-day history → only aggregates go.
	if err := db.CleanupExpired(30, 90, now); err != nil {
		t.Fatalf("CleanupExpired(30,90): %v", err)
	}
	if n := scalarI64(t, db, `SELECT COUNT(*) FROM daily_usage`); n != 1 {
		t.Errorf("daily rows = %d after 90-day history cleanup, want 1 (2026-12-18)", n)
	}
	if n := scalarI64(t, db, `SELECT COUNT(*) FROM request_log`); n != 1 {
		t.Errorf("detail touched by history cleanup: %d rows, want 1", n)
	}
	// Defaults: 0/0 → contract defaults 30/366 (no error, idempotent).
	if err := db.CleanupExpired(0, 0, now); err != nil {
		t.Fatalf("CleanupExpired(0,0): %v", err)
	}
}

// ---------------------------------------------------------------------------
// prefill round-trips (E's DTO fields)
// ---------------------------------------------------------------------------

// TestPrefillRoundTrip pins that prefill_tokens survives every read path:
// DailyRow/DailyPage (stored), RequestLogPage (stored), UsageHourly (stored,
// channel-A written) and UsageHourlyLive (derived from request_log).
func TestPrefillRoundTrip(t *testing.T) {
	db := openTestDB(t)
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.Local)

	// Stored daily prefill.
	if err := db.UpsertDailyUsage(DailyUsageRow{
		Date: "2026-12-20", InputTokens: 1000, OutputTokens: 500, CachedTokens: 300,
		TotalTokens: 1500, Requests: 1, AvgDecodeTokS: 100, PrefillTokens: i64Ptr(700),
	}); err != nil {
		t.Fatalf("UpsertDailyUsage: %v", err)
	}
	row, err := db.DailyRow("2026-12-20")
	if err != nil {
		t.Fatalf("DailyRow: %v", err)
	}
	if row.PrefillTokens == nil || *row.PrefillTokens != 700 {
		t.Errorf("DailyRow prefill = %v, want 700", row.PrefillTokens)
	}
	page, err := db.DailyPage("", "", 1, 10, "date", "desc")
	if err != nil {
		t.Fatalf("DailyPage: %v", err)
	}
	if len(page.Items) != 1 || page.Items[0].PrefillTokens == nil || *page.Items[0].PrefillTokens != 700 {
		t.Errorf("DailyPage prefill = %+v, want 700", page.Items)
	}

	// Stored request prefill + v2 refresh path derives hourly prefill.
	reqRows := []RequestLogRow{{
		ID: "inst-1:p1", EngineInstanceID: "inst-1", Model: "m1",
		StartedAt: day.Add(9 * time.Hour).UnixMilli(), Status: "completed",
		InputTokens: 1000, OutputTokens: 500, CachedTokens: 300, PrefillTokens: i64Ptr(700),
		TotalTokens: 1500, DurationMs: 5000,
	}}
	if err := db.CommitRequests(reqRows, []string{"2026-12-20"}); err != nil {
		t.Fatalf("CommitRequests: %v", err)
	}
	rpage, err := db.RequestLogPage("", "", 1, 10, "started_at", "desc", "", "")
	if err != nil {
		t.Fatalf("RequestLogPage: %v", err)
	}
	if len(rpage.Items) != 1 || rpage.Items[0].PrefillTokens == nil || *rpage.Items[0].PrefillTokens != 700 {
		t.Errorf("RequestLogPage prefill = %+v, want 700", rpage.Items)
	}
	hb, err := db.UsageHourly("2026-12-20")
	if err != nil {
		t.Fatalf("UsageHourly: %v", err)
	}
	var found9 bool
	for _, b := range hb {
		if b.Hour == 9 {
			found9 = true
			if b.PrefillTokens == nil || *b.PrefillTokens != 700 {
				t.Errorf("hour 9 prefill = %v, want 700", b.PrefillTokens)
			}
		}
	}
	if !found9 {
		t.Error("hour 9 bucket missing")
	}

	// Live path: a day with ONLY request_log rows (no stored rollup).
	liveDay := "2026-12-21"
	liveRows := []RequestLogRow{
		{ID: "inst-1:p2", EngineInstanceID: "inst-1", Model: "m1",
			StartedAt: day.AddDate(0, 0, 1).Add(10 * time.Hour).UnixMilli(), Status: "completed",
			InputTokens: 800, OutputTokens: 100, CachedTokens: 200, PrefillTokens: i64Ptr(600),
			TotalTokens: 900, DurationMs: 1000},
		{ID: "inst-1:p3", EngineInstanceID: "inst-1", Model: "m1",
			StartedAt: day.AddDate(0, 0, 1).Add(11 * time.Hour).UnixMilli(), Status: "completed",
			InputTokens: 500, OutputTokens: 50, CachedTokens: 0, // nil prefill → derived 500
			TotalTokens: 550, DurationMs: 500},
	}
	if err := db.InsertRequests(liveRows); err != nil {
		t.Fatalf("InsertRequests: %v", err)
	}
	live, err := db.UsageHourlyLive(liveDay)
	if err != nil {
		t.Fatalf("UsageHourlyLive: %v", err)
	}
	for _, b := range live {
		switch b.Hour {
		case 10:
			if b.PrefillTokens == nil || *b.PrefillTokens != 600 {
				t.Errorf("live hour 10 prefill = %v, want 600", b.PrefillTokens)
			}
		case 11:
			if b.PrefillTokens == nil || *b.PrefillTokens != 500 {
				t.Errorf("live hour 11 prefill = %v, want 500 (derived)", b.PrefillTokens)
			}
		default:
			if b.PrefillTokens != nil {
				t.Errorf("live hour %d prefill = %v, want nil (empty bucket)", b.Hour, *b.PrefillTokens)
			}
		}
	}
}

// ---------------------------------------------------------------------------
// §六 reconciliation coverage
// ---------------------------------------------------------------------------

// TestReconciliationCoverage pins the cross-channel panel: aligned windows
// produce B/A ratios, unaligned windows or missing daily rows produce nil
// coverage with counts still filled, degenerate windows are harmless.
func TestReconciliationCoverage(t *testing.T) {
	db := openTestDB(t)
	day1 := time.Date(2026, 12, 20, 0, 0, 0, 0, time.Local)
	day2 := day1.AddDate(0, 0, 1)
	from, to2, err := DayRangeMS("2026-12-20")
	if err != nil {
		t.Fatalf("DayRangeMS: %v", err)
	}
	_, to, err := DayRangeMS("2026-12-21")
	if err != nil {
		t.Fatalf("DayRangeMS: %v", err)
	}
	_ = to2

	// Channel A (denominator): two daily rows.
	if err := db.UpsertDailyUsage(DailyUsageRow{Date: "2026-12-20", InputTokens: 1000, OutputTokens: 500, CachedTokens: 300, TotalTokens: 1500, Requests: 10}); err != nil {
		t.Fatalf("daily day1: %v", err)
	}
	if err := db.UpsertDailyUsage(DailyUsageRow{Date: "2026-12-21", InputTokens: 500, OutputTokens: 250, CachedTokens: 100, TotalTokens: 750, Requests: 5}); err != nil {
		t.Fatalf("daily day2: %v", err)
	}
	// Channel B (numerator): a SUBSET of the detail within the same window.
	if _, err := db.UpsertRequestLog([]RequestLogRow{
		{ID: "b1", EngineInstanceID: "inst-1", Model: "m", StartedAt: day1.Add(9 * time.Hour).UnixMilli(), Status: "completed", InputTokens: 300, OutputTokens: 100, CachedTokens: 50, TotalTokens: 400},
		{ID: "b2", EngineInstanceID: "inst-1", Model: "m", StartedAt: day1.Add(10 * time.Hour).UnixMilli(), Status: "completed", InputTokens: 150, OutputTokens: 80, CachedTokens: 40, TotalTokens: 230},
		{ID: "b3", EngineInstanceID: "inst-1", Model: "m", StartedAt: day1.Add(11 * time.Hour).UnixMilli(), Status: "completed", InputTokens: 50, OutputTokens: 20, CachedTokens: 10, TotalTokens: 70},
		{ID: "b4", EngineInstanceID: "inst-1", Model: "m", StartedAt: day2.Add(9 * time.Hour).UnixMilli(), Status: "completed", InputTokens: 200, OutputTokens: 100, CachedTokens: 50, TotalTokens: 300},
	}); err != nil {
		t.Fatalf("UpsertRequestLog: %v", err)
	}

	cov, err := db.ReconciliationCoverage(from, to)
	if err != nil {
		t.Fatalf("ReconciliationCoverage: %v", err)
	}
	if !cov.Aligned {
		t.Fatalf("aligned window reported unaligned: %+v", cov)
	}
	if cov.ChannelBRequests != 4 || cov.ChannelBInput != 700 || cov.ChannelBOutput != 300 || cov.ChannelBCached != 150 {
		t.Errorf("channel B counts = %+v, want 4/700/300/150", cov)
	}
	if cov.ChannelARequests != 15 || cov.ChannelAInput != 1500 || cov.ChannelAOutput != 750 || cov.ChannelACached != 400 {
		t.Errorf("channel A counts = %+v, want 15/1500/750/400", cov)
	}
	wantReq, wantIn, wantOut, wantCached := 4.0/15.0, 700.0/1500.0, 300.0/750.0, 150.0/400.0
	if cov.RequestsCoverage == nil || *cov.RequestsCoverage != wantReq {
		t.Errorf("requests coverage = %v, want %v", cov.RequestsCoverage, wantReq)
	}
	if cov.InputCoverage == nil || *cov.InputCoverage != wantIn {
		t.Errorf("input coverage = %v, want %v", cov.InputCoverage, wantIn)
	}
	if cov.OutputCoverage == nil || *cov.OutputCoverage != wantOut {
		t.Errorf("output coverage = %v, want %v", cov.OutputCoverage, wantOut)
	}
	if cov.CachedCoverage == nil || *cov.CachedCoverage != wantCached {
		t.Errorf("cached coverage = %v, want %v", cov.CachedCoverage, wantCached)
	}

	// Unaligned window (from = day1 + 1h): coverage nil, counts still filled.
	cov2, err := db.ReconciliationCoverage(from+3600_000, to)
	if err != nil {
		t.Fatalf("unaligned: %v", err)
	}
	if cov2.Aligned {
		t.Errorf("unaligned window reported aligned")
	}
	if cov2.RequestsCoverage != nil || cov2.InputCoverage != nil || cov2.OutputCoverage != nil || cov2.CachedCoverage != nil {
		t.Errorf("unaligned coverage fields not nil: %+v", cov2)
	}
	if cov2.ChannelBRequests != 4 || cov2.ChannelARequests != 15 {
		t.Errorf("unaligned counts not filled: B=%d A=%d, want 4/15", cov2.ChannelBRequests, cov2.ChannelARequests)
	}

	// Missing daily row for a covered day → unaligned (downtime = unknown).
	if _, err := db.db.Exec(`DELETE FROM daily_usage WHERE date = '2026-12-21'`); err != nil {
		t.Fatalf("delete day2: %v", err)
	}
	cov3, err := db.ReconciliationCoverage(from, to)
	if err != nil {
		t.Fatalf("missing-day: %v", err)
	}
	if cov3.Aligned || cov3.RequestsCoverage != nil {
		t.Errorf("missing-day window = aligned %+v, want unaligned + nil coverage", cov3)
	}
	if cov3.ChannelARequests != 10 {
		t.Errorf("missing-day A counts = %d, want 10 (day1 only)", cov3.ChannelARequests)
	}

	// Degenerate window: harmless empty struct, no error.
	cov4, err := db.ReconciliationCoverage(to, from)
	if err != nil {
		t.Fatalf("degenerate: %v", err)
	}
	if cov4.Aligned || cov4.ChannelBRequests != 0 || cov4.ChannelARequests != 0 {
		t.Errorf("degenerate = %+v, want empty unaligned", cov4)
	}
}
