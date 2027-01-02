// seed.go — 确定性种子注入（固定种子 42 + 锚点时间 → 同数据集可复跑）。
//
// 分布（契约 §6「分布」维度）：
//
//	uniform    均匀：今日 10%，其余 364 天均摊（v1.0.5 R2 harness 同款基线分布）
//	recent     近期高频：60% 历史行落在最近 30 天，40% 摊在更早 334 天
//	burst      单日集中：50% 历史行集中在昨天一天，其余均摊
//	highcache  高缓存：cached/input ≈ 0.70–0.95（其余同 uniform）
//	multimodel 多模型：6 个模型混合，各有 token 画像（其余同 uniform）
//	mixed      普通+异常混合：uniform 基础上 2% 异常行（failed/interrupted、
//	           ended_at 缺失、cached>input、duration=0、decode 缺失、超大 TTFT）
package main

import (
	"fmt"
	"math/rand"
	"time"

	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

const seedRNG = 42

func seedAll(db *storage.DB, rows int64, dist string, anchor time.Time) error {
	rng := rand.New(rand.NewSource(seedRNG))
	instance := "v106-bench-seed"
	finish := "stop"
	todayStart := time.Date(anchor.Year(), anchor.Month(), anchor.Day(), 0, 0, 0, 0, time.Local)
	nowMS := anchor.UnixMilli()

	// 行数按分布切分：今日份额 + 历史份额。
	todayCount := rows / 10
	histCount := rows - todayCount

	// 历史 364 天的每日条数计划（确定性）。
	perDay := make([]int64, 364) // perDay[0]=昨天 … perDay[363]=364 天前
	switch dist {
	case "recent":
		recentDays, recentRows := int64(30), histCount*6/10
		oldDays := int64(334)
		oldRows := histCount - recentRows
		for i := int64(0); i < recentDays; i++ {
			perDay[i] = recentRows / recentDays
		}
		perDay[0] += recentRows - (recentRows/recentDays)*recentDays
		for i := int64(0); i < oldDays; i++ {
			perDay[30+i] = oldRows / oldDays
		}
		perDay[30] += oldRows - (oldRows/oldDays)*oldDays
	case "burst":
		burstRows := histCount / 2
		rest := histCount - burstRows
		perDay[0] = burstRows
		restDays := int64(363)
		for i := int64(0); i < restDays; i++ {
			perDay[1+i] = rest / restDays
		}
		perDay[1] += rest - (rest/restDays)*restDays
	default: // uniform / highcache / multimodel / mixed
		for i := range perDay {
			perDay[i] = histCount / 364
		}
		perDay[0] += histCount - (histCount/364)*364
	}

	const batch = 2000
	idx := int64(0)
	batchRows := make([]storage.RequestLogRow, 0, batch)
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
	makeRow := func(i int64, startedMS int64) storage.RequestLogRow {
		input := int64(800 + rng.Intn(4000))
		output := int64(100 + rng.Intn(900))
		cached := int64(rng.Intn(int(input) + 1))
		modelName := "Qwen4-35B-A3B-UD-Q8_K_XL"
		switch dist {
		case "highcache":
			cached = int64(float64(input) * (0.70 + rng.Float64()*0.25))
		case "multimodel":
			models := []struct {
				name            string
				inBase, inVar   int64
				outBase, outVar int64
				cacheRatio      float64
			}{
				{"Qwen4-35B-A3B-UD-Q8_K_XL", 1200, 3000, 300, 600, 0.3},
				{"Llama-3.1-8B-Instruct-Q4_K_M", 600, 1500, 150, 400, 0.5},
				{"DeepSeek-R1-Distill-Qwen-14B-Q5", 2000, 5000, 800, 1600, 0.2},
				{"Phi-3-mini-128k-instruct-Q4", 400, 900, 100, 250, 0.6},
				{"Mistral-7B-Instruct-v0.3-Q5_K_M", 900, 2200, 200, 500, 0.4},
				{"Yi-1.5-9B-Chat-Q4_K_M", 700, 1800, 180, 350, 0.35},
			}
			m := models[rng.Intn(len(models))]
			modelName = m.name
			input = m.inBase + int64(rng.Intn(int(m.inVar)))
			output = m.outBase + int64(rng.Intn(int(m.outVar)))
			cached = int64(float64(input) * m.cacheRatio * (0.8 + rng.Float64()*0.4))
			if cached > input {
				cached = input
			}
		}
		duration := int64(2000 + rng.Intn(28000))
		decode := 20.0 + rng.Float64()*60.0
		ttft := 50.0 + rng.Float64()*400.0
		ended := startedMS + duration
		row := storage.RequestLogRow{
			ID:               fmt.Sprintf("v106s-%s-%09d", dist, i),
			EngineInstanceID: instance,
			Model:            modelName,
			StartedAt:        startedMS,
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
		}
		// mixed：2% 异常行（独立异常子流，固定种子下确定性）。
		if dist == "mixed" && rng.Float64() < 0.02 {
			switch rng.Intn(6) {
			case 0:
				row.Status = "failed"
				row.EndedAt = nil
				row.DecodeTokS = nil
			case 1:
				row.Status = "interrupted"
				row.OutputTokens = 0
				row.TotalTokens = row.InputTokens
			case 2:
				row.CachedTokens = row.InputTokens + int64(50+rng.Intn(200)) // cached > input
			case 3:
				row.DurationMs = 0 // 零时长
			case 4:
				big := 5000.0 + rng.Float64()*20000.0
				row.TTFTMs = &big // 超大 TTFT
			case 5:
				row.Status = "completed"
				row.InputTokens = 0 // 零输入
				row.TotalTokens = row.OutputTokens
			}
		}
		return row
	}
	add := func(startedMS int64) error {
		batchRows = append(batchRows, makeRow(idx, startedMS))
		idx++
		if len(batchRows) >= batch {
			return flush()
		}
		return nil
	}

	// 今日行：均匀落在 00:00 → anchor。
	daySpanMS := nowMS - todayStart.UnixMilli()
	if daySpanMS < 1 {
		daySpanMS = 1
	}
	for i := int64(0); i < todayCount; i++ {
		if err := add(todayStart.UnixMilli() + rng.Int63n(daySpanMS)); err != nil {
			return err
		}
	}
	// 历史行：昨天起逐日。
	for day := 0; day < 364; day++ {
		dayStart := todayStart.AddDate(0, 0, -(day + 1))
		for j := int64(0); j < perDay[day]; j++ {
			if err := add(dayStart.UnixMilli() + rng.Int63n(24*3600*1000)); err != nil {
				return err
			}
		}
	}
	if err := flush(); err != nil {
		return err
	}

	// 通道A：365 天每日增量样本（累计值逐日增长）→ daily_usage + usage_hourly。
	totals := storage.ChannelATotals{}
	for day := 364; day >= 0; day-- {
		noon := todayStart.AddDate(0, 0, -day).Add(12 * time.Hour)
		d64 := int64(day)
		totals.Requests += 200 + d64%7*37
		totals.Prompt += 4_000_000 + d64%5*500_000
		totals.Cached += 1_200_000 + d64%3*300_000
		totals.Written += 900_000 + d64%4*120_000
		totals.PromptMS += 500_000 + d64%6*60_000
		totals.DecodeMS += 800_000 + d64%5*90_000
		if _, err := db.ApplyChannelADelta(storage.ChannelASample{
			InstanceID: instance,
			At:         noon.UnixMilli(),
			Totals:     totals,
		}); err != nil {
			return fmt.Errorf("day-%d 通道A样本: %w", day, err)
		}
	}

	// 引擎实例：首观测 = 365 天前（coverageStart 覆盖全范围）。
	firstSeen := todayStart.AddDate(0, 0, -365).UnixMilli()
	if err := db.UpsertEngineInstance(model.EngineInstanceInfo{
		InstanceID:  instance,
		EngineSince: firstSeen,
		Commit:      "seed",
		Started:     firstSeen,
		FirstSeenAt: firstSeen,
	}, anchor); err != nil {
		return fmt.Errorf("引擎实例注册: %w", err)
	}
	return nil
}
