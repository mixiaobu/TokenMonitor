// Command v106-migrate — v1.0.6 契约 §7：迁移/升级验证 harness（Agent C）。
//
// 模式：
//
//	create-old    （worktree/v1.0.5 代码运行）种子一个小型旧库 + 指纹快照。
//	migrate       （主树/v1.0.6 代码运行）一致快照复制旧库 → Open 触发迁移 →
//	              校验：数据完整（计数/聚合/每日行一致）、版本位行为（升级或
//	              索引化不变）、新写入可用、重开幂等。
//	rollback      只读库强制迁移中途失败 → 验证事务回滚（版本/计数不变）→
//	              恢复可写 → 迁移成功。
//	restore-drill 恢复方案演练：备份 → 主库截断损坏 → 备份恢复 → 校验指纹。
//
// 指纹（fingerprint）= 版本位 + 七表行数 + 全窗口聚合 + 采样每日行 + 完整性 +
// 缺口数 + first_recorded/max_daily_date。两版本代码各自计算，JSON 桥接对比。
//
// 用法：
//
//	# v1.0.5 侧（worktree）
//	go run ./tests/v106-migrate -mode create-old -dir tmp\v106-migrate\old -out tmp\v106-migrate\old-fingerprint.json
//	# v1.0.6 侧（主树）
//	go run ./tests/v106-migrate -mode migrate -old tmp\v106-migrate\old\monitor.db -workdir tmp\v106-migrate -fingerprint tmp\v106-migrate\old-fingerprint.json -out tmp\v106-migrate\migrate-report.json
//	go run ./tests/v106-migrate -mode rollback -old tmp\v106-migrate\old\monitor.db -workdir tmp\v106-migrate -out tmp\v106-migrate\rollback-report.json
//	go run ./tests/v106-migrate -mode restore-drill -db tmp\v106-migrate\migrated\monitor.db -workdir tmp\v106-migrate -out tmp\v106-migrate\restore-report.json
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"time"

	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

// 驱动说明：sql.Open("sqlite", ...) 的 "sqlite" 驱动名由 internal/storage
// 导入的 modernc.org/sqlite 在 init 中注册（本文件不直接依赖该包）。

func main() {
	mode := flag.String("mode", "", "create-old|migrate|rollback|restore-drill")
	dir := flag.String("dir", "", "create-old 隔离目录")
	oldDB := flag.String("old", "", "旧库路径（migrate/rollback）")
	dbPath := flag.String("db", "", "restore-drill 源库路径")
	workdir := flag.String("workdir", "", "工作目录（migrate/rollback/restore-drill）")
	fingerprintPath := flag.String("fingerprint", "", "旧指纹 JSON（migrate）")
	out := flag.String("out", "", "报告 JSON 输出")
	anchorStr := flag.String("anchor", "", "种子锚点日期 yyyy-mm-dd")
	rows := flag.Int64("rows", 10000, "create-old 种子行数")
	flag.Parse()

	anchor := time.Now()
	if *anchorStr != "" {
		t, err := time.ParseInLocation("2006-01-02", *anchorStr, time.Local)
		if err != nil {
			fmt.Fprintln(os.Stderr, "anchor 解析失败:", err)
			os.Exit(2)
		}
		anchor = t
	}

	switch *mode {
	case "create-old":
		runCreateOld(*dir, *rows, anchor, *out)
	case "migrate":
		runMigrate(*oldDB, *workdir, *fingerprintPath, anchor, *out)
	case "rollback":
		runRollback(*oldDB, *workdir, anchor, *out)
	case "restore-drill":
		runRestoreDrill(*dbPath, *workdir, *out)
	default:
		fmt.Fprintln(os.Stderr, "需要 -mode create-old|migrate|rollback|restore-drill")
		os.Exit(2)
	}
}

// ---------------------------------------------------------------------------
// 指纹
// ---------------------------------------------------------------------------

type fingerprint struct {
	SchemaVersion   int                       `json:"schema_version"`
	Counts          map[string]int64          `json:"counts"`
	AggFull         aggFingerprint            `json:"agg_full"`
	DailySample     map[string]dayFingerprint `json:"daily_sample"`
	Completeness    string                    `json:"completeness"`
	GapCount        int                       `json:"gap_count"`
	FirstRecordedAt int64                     `json:"first_recorded_at"`
	MaxDailyDate    string                    `json:"max_daily_date"`
}

type aggFingerprint struct {
	Requests     int64 `json:"requests"`
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	CachedTokens int64 `json:"cached_tokens"`
	TotalTokens  int64 `json:"total_tokens"`
}

type dayFingerprint struct {
	Requests     int64  `json:"requests"`
	InputTokens  int64  `json:"input_tokens"`
	CachedTokens int64  `json:"cached_tokens"`
	Completeness string `json:"completeness"`
}

var fingerprintTables = []string{
	"request_log", "daily_usage", "usage_hourly", "engine_instances",
	"collector_checkpoints", "usage_gaps", "request_content",
}

func buildFingerprint(db *storage.DB, anchor time.Time, windowDays int) (fingerprint, error) {
	var fp fingerprint
	fp.Counts = map[string]int64{}
	// 计数走独立 raw 连接（storage.DB 不暴露 *sql.DB；两版本通用）。
	raw, rawErr := sql.Open("sqlite", db.Path())
	if rawErr == nil {
		defer raw.Close()
		for _, t := range fingerprintTables {
			var n int64
			if err := raw.QueryRow("SELECT COUNT(*) FROM " + t).Scan(&n); err == nil {
				fp.Counts[t] = n
			}
		}
	}
	if v, err := db.SchemaVersion(); err == nil {
		fp.SchemaVersion = v
	}
	anchorDayStart := time.Date(anchor.Year(), anchor.Month(), anchor.Day(), 0, 0, 0, 0, time.Local)
	from := anchorDayStart.AddDate(0, 0, -(windowDays - 1)).UnixMilli()
	to := anchorDayStart.Add(24 * time.Hour).UnixMilli()
	if agg, err := db.Aggregate(from, to); err == nil {
		fp.AggFull = aggFingerprint{
			Requests: agg.RequestCount, InputTokens: agg.InputTokens,
			OutputTokens: agg.OutputTokens, CachedTokens: agg.CachedTokens,
			TotalTokens: agg.TotalTokens,
		}
	}
	fp.DailySample = map[string]dayFingerprint{}
	for _, off := range []int{0, -1, -(windowDays - 1)} {
		date := anchorDayStart.AddDate(0, 0, off).Format("2006-01-02")
		d := dayFingerprint{}
		if agg, err := db.DailyAggregate(date); err == nil {
			d.Requests = agg.RequestCount
			d.InputTokens = agg.InputTokens
			d.CachedTokens = agg.CachedTokens
		}
		if row, err := db.DailyRow(date); err == nil {
			d.Completeness = row.Completeness
		}
		fp.DailySample[date] = d
	}
	if c, err := db.CompletenessForRange(
		anchorDayStart.AddDate(0, 0, -(windowDays-1)).Format("2006-01-02"),
		anchorDayStart.Format("2006-01-02")); err == nil {
		fp.Completeness = c
	}
	if gaps, err := db.RecentGaps(200); err == nil {
		fp.GapCount = len(gaps)
	}
	if v, err := db.FirstRecordedAt(); err == nil {
		fp.FirstRecordedAt = v
	}
	if v, err := db.MaxDailyDate(); err == nil {
		fp.MaxDailyDate = v
	}
	return fp, nil
}

// ---------------------------------------------------------------------------
// create-old
// ---------------------------------------------------------------------------

func runCreateOld(dir string, rows int64, anchor time.Time, out string) {
	if dir == "" {
		fmt.Fprintln(os.Stderr, "create-old 需要 -dir")
		os.Exit(2)
	}
	dbPath := filepath.Join(dir, "monitor.db")
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		_ = os.Remove(p)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "创建目录失败:", err)
		os.Exit(1)
	}
	db, err := storage.Open(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "打开数据库失败:", err)
		os.Exit(1)
	}
	defer db.Close()
	const windowDays = 40
	if err := seedOld(db, rows, anchor, windowDays); err != nil {
		fmt.Fprintln(os.Stderr, "种子失败:", err)
		os.Exit(1)
	}
	fp, err := buildFingerprint(db, anchor, windowDays)
	if err != nil {
		fmt.Fprintln(os.Stderr, "指纹失败:", err)
		os.Exit(1)
	}
	payload := map[string]any{"fingerprint": fp, "window_days": windowDays, "anchor": anchor.Format("2006-01-02")}
	writeJSON(out, payload)
	fmt.Printf("create-old: db=%s schema=%d requests=%d\n", dbPath, fp.SchemaVersion, fp.AggFull.Requests)
}

// seedOld 小型确定性种子（固定种子 107）：windowDays 天 × rows/windowDays 行。
func seedOld(db *storage.DB, rows int64, anchor time.Time, windowDays int) error {
	rng := rand.New(rand.NewSource(107))
	instance := "v106-migrate-seed"
	finish := "stop"
	anchorDayStart := time.Date(anchor.Year(), anchor.Month(), anchor.Day(), 0, 0, 0, 0, time.Local)
	perDay := rows / int64(windowDays)

	const batch = 1000
	batchRows := make([]storage.RequestLogRow, 0, batch)
	idx := int64(0)
	flush := func() error {
		if len(batchRows) == 0 {
			return nil
		}
		if err := db.InsertRequests(batchRows); err != nil {
			return err
		}
		batchRows = batchRows[:0]
		return nil
	}
	for day := windowDays - 1; day >= 0; day-- {
		dayStart := anchorDayStart.AddDate(0, 0, -day)
		for j := int64(0); j < perDay; j++ {
			input := int64(500 + rng.Intn(4000))
			output := int64(50 + rng.Intn(1000))
			cached := int64(rng.Intn(int(input) + 1))
			duration := int64(1000 + rng.Intn(20000))
			decode := 15.0 + rng.Float64()*70.0
			ttft := 30.0 + rng.Float64()*400.0
			started := dayStart.UnixMilli() + rng.Int63n(24*3600*1000)
			ended := started + duration
			batchRows = append(batchRows, storage.RequestLogRow{
				ID:               fmt.Sprintf("mig-%03d-%05d", day, idx),
				EngineInstanceID: instance,
				Model:            "migrate-model",
				StartedAt:        started,
				EndedAt:          &ended,
				Status:           "completed",
				InputTokens:      input,
				OutputTokens:     output,
				CachedTokens:     cached,
				TotalTokens:      input + output,
				DurationMs:       duration,
				DecodeTokS:       &decode,
				FinishReason:     &finish,
				TTFTMs:           &ttft,
			})
			idx++
			if len(batchRows) >= batch {
				if err := flush(); err != nil {
					return err
				}
			}
		}
	}
	if err := flush(); err != nil {
		return err
	}

	totals := storage.ChannelATotals{}
	for day := windowDays - 1; day >= 0; day-- {
		noon := anchorDayStart.AddDate(0, 0, -day).Add(12 * time.Hour)
		d := int64(day)
		totals.Requests += 100 + d%5*17
		totals.Prompt += 1_000_000 + d%4*200_000
		totals.Cached += 400_000 + d%3*100_000
		totals.Written += 250_000 + d%5*50_000
		totals.PromptMS += 150_000 + d%6*20_000
		totals.DecodeMS += 200_000 + d%4*30_000
		if _, err := db.ApplyChannelADelta(storage.ChannelASample{
			InstanceID: instance, At: noon.UnixMilli(), Totals: totals,
		}); err != nil {
			return err
		}
	}
	// 两个缺口 + 引擎实例。
	for k, off := range []int{10, 30} {
		dayStart := anchorDayStart.AddDate(0, 0, -off)
		if _, err := db.RecordGap("timer_miss", instance, dayStart.Format("2006-01-02"),
			dayStart.UnixMilli(), dayStart.Add(24*time.Hour).UnixMilli(), perDay,
			"v106-migrate seed gap", anchor.Add(13*time.Hour)); err != nil {
			return err
		}
		_ = k
	}
	firstSeen := anchorDayStart.AddDate(0, 0, -windowDays).UnixMilli()
	return db.UpsertEngineInstance(model.EngineInstanceInfo{
		InstanceID: instance, EngineSince: firstSeen, Commit: "migrate-seed",
		Started: firstSeen, FirstSeenAt: firstSeen,
	}, anchor.Add(13*time.Hour))
}

// ---------------------------------------------------------------------------
// migrate
// ---------------------------------------------------------------------------

type migrateReport struct {
	OldSchemaVersion   int      `json:"old_schema_version"`
	NewSchemaVersion   int      `json:"new_schema_version"`
	VersionBumped      bool     `json:"version_bumped"`
	DataIdentical      bool     `json:"data_identical"`
	CountDiffs         []string `json:"count_diffs,omitempty"`
	AggDiff            string   `json:"agg_diff,omitempty"`
	NewWriteOK         bool     `json:"new_write_ok"`
	ReopenIdempotentOK bool     `json:"reopen_idempotent_ok"`
	BackupDir          string   `json:"backup_dir"`
	Pass               bool     `json:"pass"`
}

func runMigrate(oldDB, workdir, fingerprintPath string, anchor time.Time, out string) {
	if oldDB == "" || workdir == "" || fingerprintPath == "" {
		fmt.Fprintln(os.Stderr, "migrate 需要 -old -workdir -fingerprint")
		os.Exit(2)
	}
	var fpDoc struct {
		Fingerprint fingerprint `json:"fingerprint"`
		WindowDays  int         `json:"window_days"`
	}
	readJSON(fingerprintPath, &fpDoc)
	oldFP := fpDoc.Fingerprint
	windowDays := fpDoc.WindowDays
	if windowDays <= 0 {
		windowDays = 40
	}

	targetDir := filepath.Join(workdir, "migrated")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "创建目录失败:", err)
		os.Exit(1)
	}
	target := filepath.Join(targetDir, "monitor.db")
	for _, p := range []string{target, target + "-wal", target + "-shm"} {
		_ = os.Remove(p)
	}
	method, err := backupCopy(oldDB, target)
	if err != nil {
		fmt.Fprintln(os.Stderr, "快照复制失败:", err)
		os.Exit(1)
	}
	fmt.Println("migrate: snapshot via", method)

	rep := migrateReport{OldSchemaVersion: oldFP.SchemaVersion}

	// Open 触发迁移。
	db, err := storage.Open(target)
	if err != nil {
		rep.Pass = false
		writeJSON(out, rep)
		fmt.Fprintln(os.Stderr, "迁移后打开失败:", err)
		os.Exit(1)
	}
	newFP, err := buildFingerprint(db, anchor, windowDays)
	db.Close()
	if err != nil {
		fmt.Fprintln(os.Stderr, "指纹失败:", err)
		os.Exit(1)
	}
	rep.NewSchemaVersion = newFP.SchemaVersion
	rep.VersionBumped = newFP.SchemaVersion > oldFP.SchemaVersion

	// 数据完整性对比。
	diffs := compareFingerprints(oldFP, newFP)
	rep.DataIdentical = len(diffs) == 0
	for _, d := range diffs {
		fmt.Println("  diff:", d)
		if len(d) < 80 {
			rep.CountDiffs = append(rep.CountDiffs, d)
		}
	}

	// 新写入可用性。
	db2, err := storage.Open(target)
	if err != nil {
		fmt.Fprintln(os.Stderr, "迁移后重开失败:", err)
		os.Exit(1)
	}
	defer db2.Close()
	nowMS := anchor.Add(20 * time.Hour).UnixMilli()
	_, werr := db2.UpsertRequestLog([]storage.RequestLogRow{{
		ID: "mig-post-1", EngineInstanceID: "v106-migrate-seed", Model: "post-model",
		StartedAt: nowMS, Status: "completed", InputTokens: 100, OutputTokens: 20,
		CachedTokens: 10, TotalTokens: 120, DurationMs: 500,
	}})
	if werr == nil {
		_, werr = db2.ApplyChannelADelta(storage.ChannelASample{
			InstanceID: "v106-migrate-seed", At: nowMS,
			Totals: storage.ChannelATotals{Requests: 1, Prompt: 100, Cached: 10, Written: 20, PromptMS: 10, DecodeMS: 30},
		})
	}
	if werr == nil {
		agg, aerr := db2.Aggregate(nowMS-1000, nowMS+60_000)
		if aerr == nil && agg.RequestCount >= 1 {
			rep.NewWriteOK = true
		} else {
			werr = aerr
		}
	}
	if werr != nil {
		fmt.Println("  new-write:", werr)
	}

	// 重开幂等。
	db2.Close()
	db3, err := storage.Open(target)
	if err == nil {
		fp3, _ := buildFingerprint(db3, anchor, windowDays)
		rep.ReopenIdempotentOK = fp3.SchemaVersion == newFP.SchemaVersion &&
			fp3.Counts["request_log"] == newFP.Counts["request_log"]+1 // +1 = 新写入
		db3.Close()
	}
	if rep.BackupDir == "" {
		rep.BackupDir = filepath.Join(targetDir, "backups")
	}
	rep.Pass = rep.DataIdentical && rep.NewWriteOK && rep.ReopenIdempotentOK
	writeJSON(out, rep)
	fmt.Printf("migrate: old=%d new=%d bumped=%v data_identical=%v new_write=%v reopen=%v pass=%v\n",
		rep.OldSchemaVersion, rep.NewSchemaVersion, rep.VersionBumped,
		rep.DataIdentical, rep.NewWriteOK, rep.ReopenIdempotentOK, rep.Pass)
}

func compareFingerprints(oldFP, newFP fingerprint) []string {
	var diffs []string
	for _, t := range fingerprintTables {
		o, n := oldFP.Counts[t], newFP.Counts[t]
		if o != n {
			diffs = append(diffs, fmt.Sprintf("count %s: old=%d new=%d", t, o, n))
		}
	}
	if oldFP.AggFull != newFP.AggFull {
		diffs = append(diffs, fmt.Sprintf("agg_full: old=%+v new=%+v", oldFP.AggFull, newFP.AggFull))
	}
	for date, o := range oldFP.DailySample {
		if n, ok := newFP.DailySample[date]; ok && o != n {
			diffs = append(diffs, fmt.Sprintf("daily %s: old=%+v new=%+v", date, o, n))
		}
	}
	if oldFP.Completeness != newFP.Completeness {
		diffs = append(diffs, fmt.Sprintf("completeness: old=%s new=%s", oldFP.Completeness, newFP.Completeness))
	}
	if oldFP.GapCount != newFP.GapCount {
		diffs = append(diffs, fmt.Sprintf("gap_count: old=%d new=%d", oldFP.GapCount, newFP.GapCount))
	}
	if oldFP.FirstRecordedAt != newFP.FirstRecordedAt {
		diffs = append(diffs, fmt.Sprintf("first_recorded: old=%d new=%d", oldFP.FirstRecordedAt, newFP.FirstRecordedAt))
	}
	return diffs
}

// ---------------------------------------------------------------------------
// rollback（只读强制迁移失败 → 事务回滚验证）
// ---------------------------------------------------------------------------

type rollbackReport struct {
	OpenFailedAsExpected bool   `json:"open_failed_as_expected"`
	OpenErr              string `json:"open_err,omitempty"`
	SchemaUnchanged      bool   `json:"schema_unchanged"`
	CountsUnchanged      bool   `json:"counts_unchanged"`
	RecoverOpenOK        bool   `json:"recover_open_ok"`
	RecoverSchemaVersion int    `json:"recover_schema_version"`
	Pass                 bool   `json:"pass"`
}

func runRollback(oldDB, workdir string, anchor time.Time, out string) {
	if oldDB == "" || workdir == "" {
		fmt.Fprintln(os.Stderr, "rollback 需要 -old -workdir")
		os.Exit(2)
	}
	target := filepath.Join(workdir, "rollback-target.db")
	for _, p := range []string{target, target + "-wal", target + "-shm"} {
		_ = os.Remove(p)
	}
	if _, err := backupCopy(oldDB, target); err != nil {
		fmt.Fprintln(os.Stderr, "快照失败:", err)
		os.Exit(1)
	}
	// 强制 journal_mode=DELETE（只读 + WAL 的 shm 写限制会污染测试）。
	raw, err := sql.Open("sqlite", target)
	if err != nil {
		fmt.Fprintln(os.Stderr, "打开失败:", err)
		os.Exit(1)
	}
	if _, err := raw.Exec("PRAGMA journal_mode=DELETE"); err != nil {
		fmt.Fprintln(os.Stderr, "journal_mode 失败:", err)
		raw.Close()
		os.Exit(1)
	}
	// 记录只读前状态。
	preSchema, preCounts := readRawState(raw)
	raw.Close()

	// 只读 → Open 应失败且库不变。
	if err := os.Chmod(target, 0o444); err != nil {
		fmt.Fprintln(os.Stderr, "chmod 失败:", err)
		os.Exit(1)
	}
	rep := rollbackReport{}
	db, openErr := storage.Open(target)
	rep.OpenFailedAsExpected = openErr != nil
	if openErr != nil {
		rep.OpenErr = openErr.Error()
		fmt.Println("rollback: 只读打开失败（预期）:", openErr)
	} else {
		db.Close()
		fmt.Println("rollback: 只读打开竟然成功（迁移未触发写？检查）")
	}
	// 只读状态核验。
	raw2, err := sql.Open("sqlite", target)
	if err == nil {
		postSchema, postCounts := readRawState(raw2)
		raw2.Close()
		rep.SchemaUnchanged = postSchema == preSchema
		rep.CountsUnchanged = countsEqual(preCounts, postCounts)
		if !rep.SchemaUnchanged || !rep.CountsUnchanged {
			fmt.Printf("rollback: 回滚不完整 schema %d→%d counts_eq=%v\n", preSchema, postSchema, rep.CountsUnchanged)
		}
	}

	// 恢复可写 → 迁移应成功。
	_ = os.Chmod(target, 0o644)
	db2, err := storage.Open(target)
	if err == nil {
		sv, _ := db2.SchemaVersion()
		rep.RecoverOpenOK = true
		rep.RecoverSchemaVersion = sv
		db2.Close()
	}
	rep.Pass = rep.OpenFailedAsExpected && rep.SchemaUnchanged && rep.CountsUnchanged && rep.RecoverOpenOK
	writeJSON(out, rep)
	fmt.Printf("rollback: fail_as_expected=%v schema_unchanged=%v counts_unchanged=%v recover=%v(v%d) pass=%v\n",
		rep.OpenFailedAsExpected, rep.SchemaUnchanged, rep.CountsUnchanged, rep.RecoverOpenOK, rep.RecoverSchemaVersion, rep.Pass)
}

func readRawState(raw *sql.DB) (int, map[string]int64) {
	schema := -1
	var v int
	if err := raw.QueryRow("SELECT version FROM schema_version WHERE id=1").Scan(&v); err == nil {
		schema = v
	}
	counts := map[string]int64{}
	for _, t := range fingerprintTables {
		var n int64
		if err := raw.QueryRow("SELECT COUNT(*) FROM " + t).Scan(&n); err == nil {
			counts[t] = n
		}
	}
	return schema, counts
}

func countsEqual(a, b map[string]int64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// restore-drill（恢复方案演练）
// ---------------------------------------------------------------------------

type restoreReport struct {
	BackupMethod   string `json:"backup_method"`
	CorruptedOK    bool   `json:"corrupted_ok"`
	RestoredOpenOK bool   `json:"restored_open_ok"`
	SchemaVersion  int    `json:"schema_version"`
	RequestCount   int64  `json:"request_count"`
	Pass           bool   `json:"pass"`
}

func runRestoreDrill(dbPath, workdir, out string) {
	if dbPath == "" || workdir == "" {
		fmt.Fprintln(os.Stderr, "restore-drill 需要 -db -workdir")
		os.Exit(2)
	}
	rep := restoreReport{}
	// 源库指纹（恢复前基准）。
	srcDB, err := storage.Open(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "打开源库失败:", err)
		os.Exit(1)
	}
	srcFP, _ := buildFingerprint(srcDB, time.Now(), 400)
	srcCount := srcFP.Counts["request_log"]
	schema := srcFP.SchemaVersion
	srcDB.Close()

	backup := filepath.Join(workdir, "restore-drill-backup.db")
	_ = os.Remove(backup)
	method, err := backupCopy(dbPath, backup)
	if err != nil {
		fmt.Fprintln(os.Stderr, "备份失败:", err)
		os.Exit(1)
	}
	rep.BackupMethod = method

	// 损坏主库：截断 + 写垃圾页。
	f, err := os.OpenFile(dbPath, os.O_RDWR, 0o644)
	if err == nil {
		f.Truncate(0)
		f.WriteAt([]byte("CORRUPTED-PAGE-GARBAGE............................"), 0)
		f.Close()
		rep.CorruptedOK = true
	}
	// 清除 WAL/SHM 残留。
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")

	// 恢复：备份覆盖主库路径。
	_ = os.Remove(dbPath)
	if _, err := backupCopy(backup, dbPath); err != nil {
		fmt.Fprintln(os.Stderr, "恢复失败:", err)
		rep.Pass = false
		writeJSON(out, rep)
		os.Exit(1)
	}
	db, err := storage.Open(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "恢复后打开失败:", err)
		rep.Pass = false
		writeJSON(out, rep)
		os.Exit(1)
	}
	defer db.Close()
	fp, _ := buildFingerprint(db, time.Now(), 400)
	rep.RestoredOpenOK = true
	rep.SchemaVersion = fp.SchemaVersion
	rep.RequestCount = fp.Counts["request_log"]
	rep.Pass = fp.Counts["request_log"] == srcCount && fp.SchemaVersion == schema
	writeJSON(out, rep)
	fmt.Printf("restore-drill: method=%s corrupted=%v open=%v count=%d(schema ok=%v) pass=%v\n",
		rep.BackupMethod, rep.CorruptedOK, rep.RestoredOpenOK, rep.RequestCount,
		fp.SchemaVersion == schema, rep.Pass)
}

// ---------------------------------------------------------------------------
// 共用
// ---------------------------------------------------------------------------

// backupCopy SQLite 一致快照复制（VACUUM INTO 首选，静默三文件复制回退）。
func backupCopy(src, dst string) (string, error) {
	raw, err := sql.Open("sqlite", src)
	if err != nil {
		return "", err
	}
	defer raw.Close()
	if _, err := raw.ExecContext(context.Background(), "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return "", fmt.Errorf("checkpoint: %w", err)
	}
	_ = os.Remove(dst)
	if _, err := raw.ExecContext(context.Background(), "VACUUM INTO '"+filepath.ToSlash(dst)+"'"); err == nil {
		if fileExists(dst) {
			return "vacuum-into", nil
		}
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		data, rerr := os.ReadFile(src + suffix)
		if rerr != nil {
			if suffix == "" {
				return "", fmt.Errorf("vacuum-into 失败且复制失败: %w", rerr)
			}
			continue
		}
		if werr := os.WriteFile(dst+suffix, data, 0o644); werr != nil {
			return "", werr
		}
	}
	return "file-copy-quiesced", nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func writeJSON(path string, v any) {
	if path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	data, _ := json.MarshalIndent(v, "", " ")
	_ = os.WriteFile(path, data, 0o644)
	fmt.Println("report written:", path)
}

func readJSON(path string, v any) {
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "读取失败:", path, err)
		os.Exit(1)
	}
	if err := json.Unmarshal(data, v); err != nil {
		fmt.Fprintln(os.Stderr, "解析失败:", path, err)
		os.Exit(1)
	}
}
