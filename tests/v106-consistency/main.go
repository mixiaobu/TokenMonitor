// Command v106-consistency — v1.0.6 契约 §7：一致性差分 harness（Agent C）。
//
// 设计（记录裁定）：采用「包级回放 + 查询电池」而非 API 级快照——
// 理由：① 差分粒度更细（checkpoint/coverage/schema 等 API 不暴露面）；
// ② 无需端口/server 接线，两版本各自 fresh 库回放，环境干扰最小；
// ③ API 级一致性由基准矩阵 + 迁移 harness 覆盖。
//
// 流程：
//
//  1. events 模式：固定种子（106）生成确定性事件日志（通道A 400 天日样本 +
//     通道B 400 天×250 请求批次 + 缺口事件），两版本共享同一事件文件；
//  2. replay 模式：fresh 库按时间序回放事件 → 执行查询电池（聚合/每日/小时/
//     趋势/分页/完整性/缺口/覆盖/检查点/计数）→ 输出 dump JSON（含独立参考
//     ground_truth：直接从事件日志计算，不经 DB 代码）；
//  3. diff 模式：两份 dump 深度比对，差异路径对照 ground_truth 分类：
//     既有正确行为必须一致；不一致处用独立参考判定哪侧正确（如通道B双行）。
//
// 用法：
//
//	go run ./tests/v106-consistency -mode events -out tmp\v106-consistency\events.json
//	go run ./tests/v106-consistency -mode replay -events tmp\v106-consistency\events.json \
//	    -dir tmp\v106-consistency\v105 -out tmp\v106-consistency\dump-v105.json
//	go run ./tests/v106-consistency -mode diff -before dump-v105.json -after dump-v106.json \
//	    -out tmp\v106-consistency\diff.md
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"time"
)

func main() {
	mode := flag.String("mode", "", "events|replay|diff")
	eventsPath := flag.String("events", "", "事件日志路径（replay 必填）")
	dir := flag.String("dir", "", "replay 隔离目录（库落此处）")
	before := flag.String("before", "", "diff：v1.0.5 dump")
	after := flag.String("after", "", "diff：v1.0.6 dump")
	out := flag.String("out", "", "输出 JSON/Markdown 路径")
	anchor := flag.String("anchor", "", "锚点日期 yyyy-mm-dd（默认今天；两版本必须一致）")
	flag.Parse()

	switch *mode {
	case "events":
		runEvents(*anchor, *out)
	case "replay":
		runReplay(*eventsPath, *dir, *anchor, *out)
	case "diff":
		runDiff(*before, *after, *out)
	default:
		fmt.Fprintln(os.Stderr, "需要 -mode events|replay|diff")
		os.Exit(2)
	}
}

func runEvents(anchorStr, out string) {
	anchor := parseAnchor(anchorStr)
	ev := generateEvents(106, anchor, 400, 250)
	data, _ := json.MarshalIndent(ev, "", " ")
	if out == "" {
		out = filepath.Join("tmp", "v106-consistency", "events.json")
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err == nil {
		if err := os.WriteFile(out, data, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "写入失败:", err)
			os.Exit(1)
		}
	}
	fmt.Printf("events: anchor=%s batches=%d rows=%d channela=%d gaps=%d -> %s\n",
		ev.AnchorDate, len(ev.Batches), ev.TotalRows, len(ev.ChannelA), len(ev.Gaps), out)
}

func parseAnchor(s string) time.Time {
	if s == "" {
		now := time.Now()
		return time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, time.Local)
	}
	t, err := time.ParseInLocation("2006-01-02", s, time.Local)
	if err != nil {
		fmt.Fprintln(os.Stderr, "anchor 解析失败（需 yyyy-mm-dd）:", err)
		os.Exit(2)
	}
	return t
}

// ---------------------------------------------------------------------------
// 事件日志
// ---------------------------------------------------------------------------

type eventLog struct {
	Seed       int             `json:"seed"`
	InstanceID string          `json:"instance_id"`
	AnchorDate string          `json:"anchor_date"`
	WindowDays int             `json:"window_days"`
	TotalRows  int             `json:"total_rows"`
	ChannelA   []channelAEvent `json:"channela"`
	Batches    []batchEvent    `json:"batches"` // 按时间序（最旧 → 今日）
	Gaps       []gapEvent      `json:"gaps"`
}

type channelAEvent struct {
	At       int64 `json:"at"`
	Requests int64 `json:"requests"`
	Prompt   int64 `json:"prompt"`
	Cached   int64 `json:"cached"`
	Written  int64 `json:"written"`
	PromptMS int64 `json:"prompt_ms"`
	DecodeMS int64 `json:"decode_ms"`
}

type batchEvent struct {
	Day  string     `json:"day"`
	Rows []reqEvent `json:"rows"`
}

type reqEvent struct {
	ID           string   `json:"id"`
	StartedAt    int64    `json:"started_at"`
	EndedAt      *int64   `json:"ended_at,omitempty"`
	Status       string   `json:"status"`
	Model        string   `json:"model"`
	InputTokens  int64    `json:"input_tokens"`
	OutputTokens int64    `json:"output_tokens"`
	CachedTokens int64    `json:"cached_tokens"`
	TotalTokens  int64    `json:"total_tokens"`
	DurationMs   int64    `json:"duration_ms"`
	DecodeTokS   *float64 `json:"decode_tok_s,omitempty"`
	TTFTMs       *float64 `json:"ttft_ms,omitempty"`
	FinishReason *string  `json:"finish_reason,omitempty"`
}

type gapEvent struct {
	Day      string `json:"day"`
	Kind     string `json:"kind"`
	StartTS  int64  `json:"start_ts"`
	EndTS    int64  `json:"end_ts"`
	Affected int64  `json:"affected"`
	Note     string `json:"note"`
}

// generateEvents 确定性生成事件日志（同种子同锚点产出完全一致）。
func generateEvents(seed int, anchor time.Time, windowDays, rowsPerDay int) *eventLog {
	rng := rand.New(rand.NewSource(int64(seed)))
	ev := &eventLog{
		Seed:       seed,
		InstanceID: "v106-consistency-seed",
		AnchorDate: anchor.Format("2006-01-02"),
		WindowDays: windowDays,
	}
	models := []string{"model-alpha", "model-beta", "model-gamma"}
	finish := "stop"

	// 通道A：windowDays 天，每日正午一个累计样本（最旧 → 今日，时间序）。
	var totals chanAcc
	for off := windowDays - 1; off >= 0; off-- {
		dayStart := anchor.AddDate(0, 0, -off)
		noon := dayStart.Add(12 * time.Hour)
		d := int64(off)
		totals.Requests += 200 + d%7*13
		totals.Prompt += 3_000_000 + d%5*400_000
		totals.Cached += 900_000 + d%3*250_000
		totals.Written += 700_000 + d%4*100_000
		totals.PromptMS += 400_000 + d%6*50_000
		totals.DecodeMS += 600_000 + d%5*80_000
		ev.ChannelA = append(ev.ChannelA, channelAEvent{
			At:       noon.UnixMilli(),
			Requests: totals.Requests, Prompt: totals.Prompt, Cached: totals.Cached,
			Written: totals.Written, PromptMS: totals.PromptMS, DecodeMS: totals.DecodeMS,
		})
	}

	// 通道B：windowDays 天 × rowsPerDay 行，按天分批（最旧 → 今日）。
	total := 0
	for off := windowDays - 1; off >= 0; off-- {
		dayStart := anchor.AddDate(0, 0, -off)
		dayMS := dayStart.UnixMilli()
		batch := batchEvent{Day: dayStart.Format("2006-01-02")}
		for i := 0; i < rowsPerDay; i++ {
			input := int64(500 + rng.Intn(5000))
			output := int64(50 + rng.Intn(1200))
			cached := int64(rng.Intn(int(input) + 1))
			duration := int64(1000 + rng.Intn(30000))
			decode := 10.0 + rng.Float64()*80.0
			ttft := 20.0 + rng.Float64()*500.0
			ended := dayMS + rng.Int63n(24*3600*1000)
			started := ended - duration
			if started < dayMS {
				started = dayMS
			}
			row := reqEvent{
				ID:           fmt.Sprintf("ev-%03d-%04d", off, i),
				StartedAt:    started,
				EndedAt:      &ended,
				Status:       "completed",
				Model:        models[i%len(models)],
				InputTokens:  input,
				OutputTokens: output,
				CachedTokens: cached,
				TotalTokens:  input + output,
				DurationMs:   duration,
				DecodeTokS:   &decode,
				TTFTMs:       &ttft,
				FinishReason: &finish,
			}
			// 异常行（确定性轮转，每 ~33 行一个）：覆盖 failed/interrupted/
			// cached>input/零时长 四类旧错误敏感形态。
			if i%33 == 7 {
				row.Status = "failed"
				row.EndedAt = nil
				row.DecodeTokS = nil
				row.FinishReason = nil
			} else if i%33 == 15 {
				row.Status = "interrupted"
				row.OutputTokens = 0
				row.TotalTokens = input
			} else if i%33 == 21 {
				row.CachedTokens = input + 1 + int64(rng.Intn(100))
			} else if i%33 == 29 {
				row.DurationMs = 0
			}
			batch.Rows = append(batch.Rows, row)
			total++
		}
		ev.Batches = append(ev.Batches, batch)
	}
	ev.TotalRows = total

	// 缺口事件：3 个（不同 kind，覆盖判定路径）。
	gapOffsets := []int{150, 300, 399}
	gapKinds := []string{"timer_miss", "monitor_restart", "engine_restart"}
	for k, off := range gapOffsets {
		dayStart := anchor.AddDate(0, 0, -off)
		ev.Gaps = append(ev.Gaps, gapEvent{
			Day:      dayStart.Format("2006-01-02"),
			Kind:     gapKinds[k],
			StartTS:  dayStart.UnixMilli(),
			EndTS:    dayStart.Add(24 * time.Hour).UnixMilli(),
			Affected: int64(rowsPerDay),
			Note:     "v106-consistency simulated gap",
		})
	}
	return ev
}

// chanAcc 是事件生成期的通道A累计器（字段与 storage.ChannelATotals 对应）。
type chanAcc struct {
	Requests, Prompt, Cached, Written, PromptMS, DecodeMS int64
}
