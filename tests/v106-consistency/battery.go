// battery.go — 事件回放 + 查询电池 + 独立参考（ground truth）+ dump。
package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"time"

	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

// ---------------------------------------------------------------------------
// 独立参考（ground truth）：直接从事件日志计算，不经任何 DB 代码。
// ---------------------------------------------------------------------------

type groundTruth struct {
	Requests     int64             `json:"requests"`
	InputTokens  int64             `json:"input_tokens"`
	OutputTokens int64             `json:"output_tokens"`
	CachedTokens int64             `json:"cached_tokens"`
	TotalTokens  int64             `json:"total_tokens"`
	Prefill      int64             `json:"prefill_tokens"`
	CacheHitRate float64           `json:"cache_hit_rate"`
	Windows      map[string]gtWin  `json:"windows"`
	PerDay       map[string]gtDay  `json:"per_day"`
	TodayHourly  map[string]gtHour `json:"today_hourly"`
	Anomalies    gtAnom            `json:"anomalies"`
	GapCount     int               `json:"gap_count"`
}

type gtWin struct {
	Requests          int64    `json:"requests"`
	InputTokens       int64    `json:"input_tokens"`
	OutputTokens      int64    `json:"output_tokens"`
	CachedTokens      int64    `json:"cached_tokens"`
	TotalTokens       int64    `json:"total_tokens"`
	Prefill           int64    `json:"prefill_tokens"`
	CacheHitRate      float64  `json:"cache_hit_rate"`
	WeightedDecodeTok *float64 `json:"weighted_decode_tok_s"`
}

type gtDay struct {
	Requests     int64 `json:"requests"`
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	CachedTokens int64 `json:"cached_tokens"`
	TotalTokens  int64 `json:"total_tokens"`
}

type gtHour struct {
	Requests     int64 `json:"requests"`
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
}

type gtAnom struct {
	Failed       int `json:"failed"`
	Interrupted  int `json:"interrupted"`
	CachedOverIn int `json:"cached_over_input"`
	ZeroDuration int `json:"zero_duration"`
}

// computeGT 从事件日志独立计算参考值。加权解码口径与 aggregateRequestLogSQL
// 一致：有效样本 = decode_tok_s 非空 >0 且 output>0；每行解码 ms = output/decode*1000。
func computeGT(ev *eventLog, anchor time.Time) *groundTruth {
	gt := &groundTruth{
		Windows:     map[string]gtWin{},
		PerDay:      map[string]gtDay{},
		TodayHourly: map[string]gtHour{},
	}
	type winDef struct {
		name    string
		fromDay int // anchor 偏移（负 = 过去）
		toDay   int
	}
	windows := []winDef{
		{"full", -(ev.WindowDays - 1), 0},
		{"365d", -364, 0},
		{"30d", -29, 0},
		{"7d", -6, 0},
		{"today", 0, 0},
	}
	anchorDayStart := time.Date(anchor.Year(), anchor.Month(), anchor.Day(), 0, 0, 0, 0, time.Local)
	winRanges := map[string][2]int64{}
	for _, w := range windows {
		from := anchorDayStart.AddDate(0, 0, w.fromDay)
		to := anchorDayStart.AddDate(0, 0, w.toDay+1)
		winRanges[w.name] = [2]int64{from.UnixMilli(), to.UnixMilli()}
	}
	acc := map[string]*gtWin{}
	for _, w := range windows {
		acc[w.name] = &gtWin{}
	}
	decodeOut := map[string]float64{}
	decodeMS := map[string]float64{}

	for _, b := range ev.Batches {
		for _, r := range b.Rows {
			gt.Requests++
			gt.InputTokens += r.InputTokens
			gt.OutputTokens += r.OutputTokens
			gt.CachedTokens += r.CachedTokens
			gt.TotalTokens += r.TotalTokens
			switch r.Status {
			case "failed":
				gt.Anomalies.Failed++
			case "interrupted":
				gt.Anomalies.Interrupted++
			}
			if r.CachedTokens > r.InputTokens {
				gt.Anomalies.CachedOverIn++
			}
			if r.DurationMs == 0 {
				gt.Anomalies.ZeroDuration++
			}
			// 按日归组（本地日）。
			day := time.UnixMilli(r.StartedAt).In(time.Local).Format("2006-01-02")
			d := gt.PerDay[day]
			d.Requests++
			d.InputTokens += r.InputTokens
			d.OutputTokens += r.OutputTokens
			d.CachedTokens += r.CachedTokens
			d.TotalTokens += r.TotalTokens
			gt.PerDay[day] = d
			// 今日小时归组。
			if day == ev.AnchorDate {
				h := time.UnixMilli(r.StartedAt).In(time.Local).Format("15")
				hh := gt.TodayHourly[h]
				hh.Requests++
				hh.InputTokens += r.InputTokens
				hh.OutputTokens += r.OutputTokens
				gt.TodayHourly[h] = hh
			}
			// 窗口归组。
			for name, rng := range winRanges {
				if r.StartedAt >= rng[0] && r.StartedAt < rng[1] {
					w := acc[name]
					w.Requests++
					w.InputTokens += r.InputTokens
					w.OutputTokens += r.OutputTokens
					w.CachedTokens += r.CachedTokens
					w.TotalTokens += r.TotalTokens
					if r.DecodeTokS != nil && *r.DecodeTokS > 0 && r.OutputTokens > 0 {
						decodeOut[name] += float64(r.OutputTokens)
						decodeMS[name] += float64(r.OutputTokens) / *r.DecodeTokS * 1000
					}
				}
			}
		}
	}
	gt.Prefill = gt.InputTokens - gt.CachedTokens
	if gt.InputTokens > 0 {
		gt.CacheHitRate = round6(float64(gt.CachedTokens) / float64(gt.InputTokens))
	}
	for name, w := range acc {
		w.Prefill = w.InputTokens - w.CachedTokens
		if w.InputTokens > 0 {
			w.CacheHitRate = round6(float64(w.CachedTokens) / float64(w.InputTokens))
		}
		if decodeMS[name] > 0 && decodeOut[name] > 0 {
			v := round6(decodeOut[name] / (decodeMS[name] / 1000))
			w.WeightedDecodeTok = &v
		}
		gt.Windows[name] = *w
	}
	gt.GapCount = len(ev.Gaps)
	return gt
}

func round6(f float64) float64 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return math.Round(f*1e6) / 1e6
}

// ---------------------------------------------------------------------------
// 回放 + 查询电池
// ---------------------------------------------------------------------------

type dumpMeta struct {
	Version   string `json:"version"`
	Anchor    string `json:"anchor"`
	EventsSHA string `json:"events_file"`
	Generated string `json:"generated"`
}

type dumpDoc struct {
	Meta            dumpMeta                      `json:"meta"`
	SchemaVersion   int                           `json:"schema_version"`
	FirstRecordedAt int64                         `json:"first_recorded_at"`
	MaxDailyDate    string                        `json:"max_daily_date"`
	GT              *groundTruth                  `json:"ground_truth"`
	Aggregates      map[string]aggDump            `json:"aggregates"`
	DailyRows       map[string]dailyDump          `json:"daily_rows"`
	Hourly          hourlyDump                    `json:"hourly"`
	Trends          map[string][]model.TrendPoint `json:"trends"`
	Pages           pagesDump                     `json:"pages"`
	Completeness    map[string]string             `json:"completeness"`
	Gaps            gapsDump                      `json:"gaps"`
	Coverage        *model.ReconciliationCoverage `json:"coverage"`
	Checkpoint      checkpointDump                `json:"checkpoint"`
	Counts          countsDump                    `json:"counts"`
}

type aggDump struct {
	Requests          int64    `json:"requests"`
	InputTokens       int64    `json:"input_tokens"`
	OutputTokens      int64    `json:"output_tokens"`
	CachedTokens      int64    `json:"cached_tokens"`
	TotalTokens       int64    `json:"total_tokens"`
	Prefill           int64    `json:"prefill_tokens"`
	CacheHitRate      *float64 `json:"cache_hit_rate"`
	WeightedDecodeTok *float64 `json:"weighted_decode_tok_s"`
}

type dailyDump struct {
	Requests      int64   `json:"requests"`
	InputTokens   int64   `json:"input_tokens"`
	OutputTokens  int64   `json:"output_tokens"`
	CachedTokens  int64   `json:"cached_tokens"`
	TotalTokens   int64   `json:"total_tokens"`
	PrefillTokens *int64  `json:"prefill_tokens"`
	AvgDecodeTokS float64 `json:"avg_decode_tok_s"`
	Completeness  string  `json:"completeness"`
	GapCount      int64   `json:"gap_count"`
	RowCount      int64   `json:"daily_usage_count"`
}

type hourlyDump struct {
	TodayPersistedCount int      `json:"today_persisted_count"`
	TodayPersistedSum   int64    `json:"today_persisted_sum_requests"`
	TodayLiveCount      int      `json:"today_live_count"`
	TodayLiveSum        int64    `json:"today_live_sum_requests"`
	PastDay             string   `json:"past_day"`
	PastPersistedCount  int      `json:"past_persisted_count"`
	PastPersistedSum    int64    `json:"past_persisted_sum_requests"`
	Agg30Output         int64    `json:"agg30_output_tokens"`
	Agg30DecodeMS       int64    `json:"agg30_decode_ms"`
	Agg30DecodeBuckets  int64    `json:"agg30_decode_buckets"`
	Agg30Rows           int64    `json:"agg30_rows"`
	Agg30WeightedDecode *float64 `json:"agg30_weighted_decode_tok_s"`
}

type pageDigest struct {
	Total     int64  `json:"total"`
	Items     int    `json:"items"`
	FirstID   string `json:"first_id"`
	LastID    string `json:"last_id"`
	SumInput  int64  `json:"sum_input"`
	SumOutput int64  `json:"sum_output"`
}

type pagesDump struct {
	DailyFullP1  pageDigest `json:"daily_full_p1"`
	DailyFullP2  pageDigest `json:"daily_full_p2"`
	Req7dP1      pageDigest `json:"req7d_p1"`
	ReqFullP5    pageDigest `json:"req_full_p5"`
	ReqTodayFail pageDigest `json:"req_today_failed"`
}

type gapsDump struct {
	RecentCount   int      `json:"recent_count"`
	RecentFirstID int64    `json:"recent_first_id"`
	RecentDays    []string `json:"recent_days"`
	PerDay        []int    `json:"per_day_counts"`
	PerDayDates   []string `json:"per_day_dates"`
}

type checkpointDump struct {
	Found          bool  `json:"found"`
	LastRequestSeq int64 `json:"last_request_id_seq"`
	TotalsRequests int64 `json:"totals_requests_at_checkpoint"`
	TotalsPrompt   int64 `json:"totals_prompt_at_checkpoint"`
	TotalsCached   int64 `json:"totals_cached_at_checkpoint"`
	TotalsWritten  int64 `json:"totals_written_at_checkpoint"`
	Generation     int64 `json:"generation"`
}

type countsDump struct {
	ByInstance int64            `json:"requests_by_instance"`
	DailyCount map[string]int64 `json:"daily_usage_count"`
}

func runReplay(eventsPath, dir, anchorStr, out string) {
	if eventsPath == "" || dir == "" {
		fmt.Fprintln(os.Stderr, "replay 需要 -events 与 -dir")
		os.Exit(2)
	}
	data, err := os.ReadFile(eventsPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "读取事件失败:", err)
		os.Exit(1)
	}
	var ev eventLog
	if err := json.Unmarshal(data, &ev); err != nil {
		fmt.Fprintln(os.Stderr, "解析事件失败:", err)
		os.Exit(1)
	}
	anchor := parseAnchor(anchorStr)
	if ev.AnchorDate != anchor.Format("2006-01-02") {
		fmt.Fprintf(os.Stderr, "警告: 事件锚点 %s 与 -anchor %s 不一致\n", ev.AnchorDate, anchor.Format("2006-01-02"))
	}

	dbPath := filepath.Join(dir, "monitor.db")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "创建目录失败:", err)
		os.Exit(1)
	}
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		_ = os.Remove(p)
	}
	db, err := storage.Open(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "打开数据库失败:", err)
		os.Exit(1)
	}
	defer db.Close()

	if err := replayEvents(db, &ev, anchor); err != nil {
		fmt.Fprintln(os.Stderr, "回放失败:", err)
		os.Exit(1)
	}
	fmt.Printf("replay: done (rows=%d channela=%d gaps=%d)\n", ev.TotalRows, len(ev.ChannelA), len(ev.Gaps))

	dump := buildBattery(db, &ev, anchor, eventsPath)
	if out == "" {
		out = filepath.Join(dir, "dump.json")
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err == nil {
		raw, _ := json.MarshalIndent(dump, "", " ")
		if err := os.WriteFile(out, raw, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "写入 dump 失败:", err)
			os.Exit(1)
		}
	}
	fmt.Println("dump written:", out)
}

// replayEvents 按时间序回放：通道A样本（正午）+ 通道B批次（日始）+ 缺口（日末）。
func replayEvents(db *storage.DB, ev *eventLog, anchor time.Time) error {
	type timedOp struct {
		at   int64
		kind int // 0=channelA 1=batch 2=gap
		idx  int
	}
	var ops []timedOp
	for i, s := range ev.ChannelA {
		ops = append(ops, timedOp{at: s.At, kind: 0, idx: i})
	}
	dayStartMS := func(offset int) int64 {
		return anchor.AddDate(0, 0, -offset).UnixMilli()
	}
	for i, b := range ev.Batches {
		// 批次日期 → 偏移。
		t, _ := time.ParseInLocation("2006-01-02", b.Day, time.Local)
		off := int(anchorDayDiff(anchor, t))
		ops = append(ops, timedOp{at: dayStartMS(off) + 1, kind: 1, idx: i})
	}
	for i, g := range ev.Gaps {
		t, _ := time.ParseInLocation("2006-01-02", g.Day, time.Local)
		off := int(anchorDayDiff(anchor, t))
		ops = append(ops, timedOp{at: dayStartMS(off) + 24*3600*1000 - 1, kind: 2, idx: i})
	}
	sort.SliceStable(ops, func(i, j int) bool { return ops[i].at < ops[j].at })

	for _, op := range ops {
		switch op.kind {
		case 0:
			s := ev.ChannelA[op.idx]
			if _, err := db.ApplyChannelADelta(storage.ChannelASample{
				InstanceID: ev.InstanceID,
				At:         s.At,
				Totals: storage.ChannelATotals{
					Requests: s.Requests, Prompt: s.Prompt, Cached: s.Cached,
					Written: s.Written, PromptMS: s.PromptMS, DecodeMS: s.DecodeMS,
				},
			}); err != nil {
				return fmt.Errorf("通道A样本 @%d: %w", s.At, err)
			}
		case 1:
			b := ev.Batches[op.idx]
			rows := make([]storage.RequestLogRow, 0, len(b.Rows))
			for _, r := range b.Rows {
				row := storage.RequestLogRow{
					ID:               r.ID,
					EngineInstanceID: ev.InstanceID,
					Model:            r.Model,
					StartedAt:        r.StartedAt,
					Status:           r.Status,
					InputTokens:      r.InputTokens,
					OutputTokens:     r.OutputTokens,
					CachedTokens:     r.CachedTokens,
					TotalTokens:      r.TotalTokens,
					DurationMs:       r.DurationMs,
				}
				row.EndedAt = r.EndedAt
				row.DecodeTokS = r.DecodeTokS
				row.TTFTMs = r.TTFTMs
				row.FinishReason = r.FinishReason
				rows = append(rows, row)
			}
			if _, err := db.UpsertRequestLog(rows); err != nil {
				return fmt.Errorf("通道B批次 %s: %w", b.Day, err)
			}
		case 2:
			g := ev.Gaps[op.idx]
			if _, err := db.RecordGap(g.Kind, ev.InstanceID, g.Day, g.StartTS, g.EndTS, g.Affected, g.Note, anchor.Add(13*time.Hour)); err != nil {
				return fmt.Errorf("缺口 %s: %w", g.Day, err)
			}
		}
	}
	// 引擎实例注册（first_seen = 窗口起点）。
	firstSeen := anchor.AddDate(0, 0, -(ev.WindowDays - 1)).UnixMilli()
	return db.UpsertEngineInstance(model.EngineInstanceInfo{
		InstanceID:  ev.InstanceID,
		EngineSince: firstSeen,
		Commit:      "consistency-seed",
		Started:     firstSeen,
		FirstSeenAt: firstSeen,
	}, anchor.Add(13*time.Hour))
}

func anchorDayDiff(anchor, t time.Time) int {
	a := time.Date(anchor.Year(), anchor.Month(), anchor.Day(), 0, 0, 0, 0, time.Local)
	b := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local)
	return int(a.Sub(b).Hours() / 24)
}

// buildBattery 执行查询电池并组装 dump。
func buildBattery(db *storage.DB, ev *eventLog, anchor time.Time, eventsFile string) *dumpDoc {
	gt := computeGT(ev, anchor)
	anchorDayStart := time.Date(anchor.Year(), anchor.Month(), anchor.Day(), 0, 0, 0, 0, time.Local)
	dateStr := func(offset int) string {
		return anchorDayStart.AddDate(0, 0, offset).Format("2006-01-02")
	}
	rangeMS := func(fromOff, toOff int) (int64, int64) {
		f := anchorDayStart.AddDate(0, 0, fromOff)
		t := anchorDayStart.AddDate(0, 0, toOff+1)
		return f.UnixMilli(), t.UnixMilli()
	}

	dump := &dumpDoc{
		Meta: dumpMeta{
			Version:   os.Getenv("V106_CONSISTENCY_VERSION"),
			Anchor:    ev.AnchorDate,
			EventsSHA: filepath.Base(eventsFile),
			Generated: time.Now().Format(time.RFC3339),
		},
		GT:           gt,
		Aggregates:   map[string]aggDump{},
		DailyRows:    map[string]dailyDump{},
		Trends:       map[string][]model.TrendPoint{},
		Completeness: map[string]string{},
	}
	if v, err := db.SchemaVersion(); err == nil {
		dump.SchemaVersion = v
	}
	if v, err := db.FirstRecordedAt(); err == nil {
		dump.FirstRecordedAt = v
	}
	if v, err := db.MaxDailyDate(); err == nil {
		dump.MaxDailyDate = v
	}

	// 聚合窗口。
	winOffsets := map[string][2]int{"full": {-(ev.WindowDays - 1), 0}, "365d": {-364, 0}, "30d": {-29, 0}, "7d": {-6, 0}, "today": {0, 0}}
	for name, off := range winOffsets {
		f, t := rangeMS(off[0], off[1])
		agg, err := db.Aggregate(f, t)
		if err != nil {
			fmt.Fprintln(os.Stderr, "Aggregate", name, "失败:", err)
			continue
		}
		ad := aggDump{
			Requests:     agg.RequestCount,
			InputTokens:  agg.InputTokens,
			OutputTokens: agg.OutputTokens,
			CachedTokens: agg.CachedTokens,
			TotalTokens:  agg.TotalTokens,
			Prefill:      agg.InputTokens - agg.CachedTokens,
		}
		if agg.InputTokens > 0 {
			hr := round6(float64(agg.CachedTokens) / float64(agg.InputTokens))
			ad.CacheHitRate = &hr
		}
		if wd := agg.WeightedAvgDecodeTokS(); wd != nil {
			v := round6(*wd)
			ad.WeightedDecodeTok = &v
		}
		dump.Aggregates[name] = ad
	}

	// 每日行（采样日：今日/-1/-30/-100/-364/-399 + 缺口日）。
	sampleOffsets := []int{0, -1, -30, -100, -364, -(ev.WindowDays - 1), -150, -300}
	for _, off := range sampleOffsets {
		date := dateStr(off)
		agg, errAgg := db.DailyAggregate(date)
		row, errRow := db.DailyRow(date)
		cnt, errCnt := db.DailyUsageCount(date)
		dd := dailyDump{}
		if errAgg == nil {
			dd.Requests = agg.RequestCount
			dd.InputTokens = agg.InputTokens
			dd.OutputTokens = agg.OutputTokens
			dd.CachedTokens = agg.CachedTokens
			dd.TotalTokens = agg.TotalTokens
			prefill := agg.InputTokens - agg.CachedTokens
			dd.PrefillTokens = &prefill
			if agg.InputTokens > 0 {
				dd.AvgDecodeTokS = round6(0) // 占位，下面覆盖
			}
			if wd := agg.WeightedAvgDecodeTokS(); wd != nil {
				dd.AvgDecodeTokS = round6(*wd)
			}
		}
		if errRow == nil {
			dd.Completeness = row.Completeness
			dd.GapCount = row.GapCount
			if row.PrefillTokens != nil {
				dd.PrefillTokens = row.PrefillTokens
			}
		}
		if errCnt == nil {
			dd.RowCount = cnt
		}
		dump.DailyRows[date] = dd
	}

	// 小时。
	hd := hourlyDump{PastDay: dateStr(-40)}
	if buckets, err := db.UsageHourly(dateStr(0)); err == nil {
		hd.TodayPersistedCount = len(buckets)
		for _, b := range buckets {
			hd.TodayPersistedSum += b.Requests
		}
	}
	if buckets, err := db.UsageHourlyLive(dateStr(0)); err == nil {
		hd.TodayLiveCount = len(buckets)
		for _, b := range buckets {
			hd.TodayLiveSum += b.Requests
		}
	}
	if buckets, err := db.UsageHourly(hd.PastDay); err == nil {
		hd.PastPersistedCount = len(buckets)
		for _, b := range buckets {
			hd.PastPersistedSum += b.Requests
		}
	}
	f30, t30 := rangeMS(-29, 0)
	_ = f30
	_ = t30
	if agg, err := db.UsageHourlyAgg(dateStr(-29), dateStr(0)); err == nil {
		hd.Agg30Output = agg.OutputTokens
		hd.Agg30DecodeMS = agg.DecodeMS
		hd.Agg30DecodeBuckets = agg.DecodeBuckets
		hd.Agg30Rows = agg.Rows
		if wd := agg.WeightedAvgDecodeTokS(); wd != nil {
			v := round6(*wd)
			hd.Agg30WeightedDecode = &v
		}
	}
	dump.Hourly = hd

	// 趋势。
	trendWins := map[string][2]int{"today_hour": {0, 0}, "today_day": {0, 0}, "7d_day": {-6, 0}, "30d_day": {-29, 0}, "365d_day": {-364, 0}, "full_day_unified": {-(ev.WindowDays - 1), 0}}
	for name, off := range trendWins {
		f, t := rangeMS(off[0], off[1])
		gran := "day"
		if name == "today_hour" {
			gran = "hour"
		}
		var pts []model.TrendPoint
		var err error
		if name == "full_day_unified" {
			pts, err = db.TrendBucketsUnified(f, t, gran)
		} else {
			pts, err = db.TrendBuckets(f, t, gran)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "TrendBuckets", name, "失败:", err)
			continue
		}
		dump.Trends[name] = pts
	}

	// 分页。
	dump.Pages = buildPages(db, ev, anchorDayStart, dateStr, rangeMS)

	// 完整性。
	for _, name := range []string{"full", "365d", "30d", "7d", "today"} {
		off := winOffsets[name]
		c, err := db.CompletenessForRange(dateStr(off[0]), dateStr(off[1]))
		if err == nil {
			dump.Completeness[name] = c
		}
	}

	// 缺口。
	gd := gapsDump{}
	if gaps, err := db.RecentGaps(50); err == nil {
		gd.RecentCount = len(gaps)
		if len(gaps) > 0 {
			// ID 升序首个。
			sorted := append([]model.UsageGap(nil), gaps...)
			sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
			gd.RecentFirstID = sorted[0].ID
			for _, g := range sorted {
				gd.RecentDays = append(gd.RecentDays, g.Day+":"+g.Kind)
			}
		}
	}
	for _, off := range []int{0, -1, -150, -300, -(ev.WindowDays - 1)} {
		date := dateStr(off)
		n := 0
		if gaps, err := db.GapsForDay(date); err == nil {
			n = len(gaps)
		}
		gd.PerDay = append(gd.PerDay, n)
		gd.PerDayDates = append(gd.PerDayDates, date)
	}
	dump.Gaps = gd

	// 覆盖。
	cf, ct := rangeMS(-(ev.WindowDays - 1), 0)
	if cov, err := db.ReconciliationCoverage(cf, ct); err == nil {
		dump.Coverage = cov
	}

	// 检查点。
	if cp, err := db.GetCheckpoint(ev.InstanceID); err == nil {
		dump.Checkpoint = checkpointDump{
			Found:          true,
			LastRequestSeq: cp.LastRequestIDSeq,
			TotalsRequests: cp.TotalsRequestsAtCheckpoint,
			TotalsPrompt:   cp.TotalsPromptAtCheckpoint,
			TotalsCached:   cp.TotalsCachedAtCheckpoint,
			TotalsWritten:  cp.TotalsWrittenAtCheckpoint,
			Generation:     cp.Generation,
		}
	}

	// 计数。
	cd := countsDump{DailyCount: map[string]int64{}}
	if n, err := db.CountRequestsByInstance(ev.InstanceID); err == nil {
		cd.ByInstance = n
	}
	for _, off := range sampleOffsets {
		date := dateStr(off)
		if n, err := db.DailyUsageCount(date); err == nil {
			cd.DailyCount[date] = n
		}
	}
	dump.Counts = cd
	return dump
}

func buildPages(db *storage.DB, ev *eventLog, anchorDayStart time.Time, dateStr func(int) string, rangeMS func(int, int) (int64, int64)) pagesDump {
	pd := pagesDump{}
	digestDaily := func(page int) pageDigest {
		res, err := db.DailyPage(dateStr(-(ev.WindowDays - 1)), dateStr(0), page, 14, "date", "desc")
		if err != nil {
			return pageDigest{}
		}
		dg := pageDigest{Total: res.Total, Items: len(res.Items)}
		if len(res.Items) > 0 {
			dg.FirstID = res.Items[0].Date
			dg.LastID = res.Items[len(res.Items)-1].Date
			for _, it := range res.Items {
				dg.SumInput += it.InputTokens
				dg.SumOutput += it.OutputTokens
			}
		}
		return dg
	}
	pd.DailyFullP1 = digestDaily(1)
	pd.DailyFullP2 = digestDaily(2)

	digestReq := func(fromOff, toOff, page, pageSize int, modelFilter, statusFilter string) pageDigest {
		res, err := db.RequestLogPage(dateStr(fromOff), dateStr(toOff), page, pageSize, "started_at", "desc", modelFilter, statusFilter)
		if err != nil {
			return pageDigest{}
		}
		dg := pageDigest{Total: res.Total, Items: len(res.Items)}
		if len(res.Items) > 0 {
			dg.FirstID = res.Items[0].ID
			dg.LastID = res.Items[len(res.Items)-1].ID
			for _, it := range res.Items {
				dg.SumInput += it.InputTokens
				dg.SumOutput += it.OutputTokens
			}
		}
		return dg
	}
	pd.Req7dP1 = digestReq(-6, 0, 1, 20, "", "")
	pd.ReqFullP5 = digestReq(-(ev.WindowDays - 1), 0, 5, 20, "", "")
	pd.ReqTodayFail = digestReq(0, 0, 1, 20, "", "failed")
	_ = anchorDayStart
	_ = rangeMS
	return pd
}
