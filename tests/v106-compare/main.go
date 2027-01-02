// Command v106-compare — v1.0.5 vs v1.0.6 基准对比（契约 §6 目标判定）。
//
// 读取两份 v106-aggregate 索引 JSON，按 (规模, 分布, 负载) 匹配运行、按端点名
// 匹配单元，输出对比表（P50/P95/P99/max 比值）+ 目标达标判定 + Markdown 报告。
//
// 目标（1M 规模，契约 §6）：
//
//	overview        P50 ≤ 100ms，P95 ≤ 300ms
//	summary_today   P95 ≤ 200ms
//	summary_365d    P95 ≤ 500ms
//	requests_p1     P95 ≤ 300ms
//	核心只读（正常并发 clients1/3/5，除 cleanup_preview）max ≤ 2000ms
//	核心只读 >5s 单元数 = 0
//
// 用法：
//
//	go run ./tests/v106-compare -before shots\v106-baseline-v105.json \
//	    -after shots\v106-after.json -out shots\v106-verify\compare.md
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type cellDoc struct {
	Name      string  `json:"name"`
	P50Ms     float64 `json:"p50_ms"`
	P95Ms     float64 `json:"p95_ms"`
	P99Ms     float64 `json:"p99_ms"`
	MaxMs     float64 `json:"max_ms"`
	ColdFirst float64 `json:"cold_first_ms"`
	QPerOp    float64 `json:"q_per_op"`
	WaitMs    float64 `json:"db_wait_ms_per_op"`
	CPUMs     float64 `json:"cpu_ms_per_op"`
	AllocKB   float64 `json:"allocs_per_op_kb"`
	Errs      int     `json:"errs"`
	WarmIters int     `json:"warm_iters"`
}

type runDoc struct {
	Version string    `json:"version"`
	Tag     string    `json:"tag"`
	Rows    int64     `json:"rows"`
	Dist    string    `json:"dist"`
	Load    string    `json:"load"`
	Cells   []cellDoc `json:"cells"`
}

type indexDoc struct {
	Version string `json:"version"`
	Runs    []struct {
		Tag string          `json:"tag"`
		Doc json.RawMessage `json:"doc"`
	} `json:"runs"`
}

// verdict 是单条目标判定（1M 规模）。
type verdict struct {
	check string
	ok    bool
	got   string
}

func main() {
	beforePath := flag.String("before", "", "v1.0.5 基线索引 JSON")
	afterPath := flag.String("after", "", "v1.0.6 复跑索引 JSON")
	out := flag.String("out", "", "Markdown 报告输出（空 = 不写）")
	flag.Parse()
	if *beforePath == "" || *afterPath == "" {
		fmt.Fprintln(os.Stderr, "需要 -before 与 -after")
		os.Exit(2)
	}

	before := loadIndex(*beforePath)
	after := loadIndex(*afterPath)
	beforeRuns := keyRuns(before)
	afterRuns := keyRuns(after)

	var sb strings.Builder
	sb.WriteString("# v1.0.5 vs v1.0.6 基准对比\n\n")

	keys := unionKeys(beforeRuns, afterRuns)
	sort.Strings(keys)
	var allVerdicts []verdict

	for _, key := range keys {
		br, bok := beforeRuns[key]
		ar, aok := afterRuns[key]
		sb.WriteString("## " + key + "\n\n")
		if !bok || !aok {
			sb.WriteString("> 仅单侧存在数据，跳过。\n\n")
			continue
		}
		sb.WriteString("| 端点 | v1.0.5 P50 | v1.0.6 P50 | P50比 | v1.0.5 P95 | v1.0.6 P95 | P95比 | v1.0.5 max | v1.0.6 max | max比 | q/op 5→6 | 判定 |\n")
		sb.WriteString("|---|---|---|---|---|---|---|---|---|---|---|---|\n")
		bcells := cellsByName(br.Cells)
		acells := cellsByName(ar.Cells)
		names := unionCellNames(bcells, acells)
		for _, name := range names {
			bc, bck := bcells[name]
			ac, ack := acells[name]
			if !bck || !ack {
				sb.WriteString(fmt.Sprintf("| %s | - | - | - | - | - | - | - | - | - | - | 单侧缺失 |\n", name))
				continue
			}
			vs, note := judgeCell(br, bc, ac, name)
			allVerdicts = append(allVerdicts, vs...)
			sb.WriteString(fmt.Sprintf("| %s | %.1f | %.1f | %s | %.1f | %.1f | %s | %.0f | %.0f | %s | %.1f→%.1f | %s |\n",
				name, bc.P50Ms, ac.P50Ms, ratio(bc.P50Ms, ac.P50Ms),
				bc.P95Ms, ac.P95Ms, ratio(bc.P95Ms, ac.P95Ms),
				bc.MaxMs, ac.MaxMs, ratio(bc.MaxMs, ac.MaxMs),
				bc.QPerOp, ac.QPerOp, note))
		}
		sb.WriteString("\n")
	}

	// 汇总判定（1M 目标）。
	sb.WriteString("## 目标达标汇总（1M）\n\n")
	sb.WriteString("| 检查项 | 结果 | 实际 |\n|---|---|---|\n")
	for _, v := range allVerdicts {
		mark := "FAIL"
		if v.ok {
			mark = "PASS"
		}
		sb.WriteString(fmt.Sprintf("| %s | %s | %s |\n", v.check, mark, v.got))
	}

	report := sb.String()
	fmt.Print(report)
	if *out != "" {
		if err := os.MkdirAll(filepath.Dir(*out), 0o755); err == nil {
			if err := os.WriteFile(*out, []byte(report), 0o644); err != nil {
				fmt.Fprintln(os.Stderr, "写入失败:", err)
				os.Exit(1)
			}
			fmt.Println("written:", *out)
		}
	}
}

// judgeCell 对单个单元产出目标判定列表（1M 规模；quiet 判 P50/P95 目标，
// 正常并发判 max 目标）。非目标单元返回空列表。
func judgeCell(run runDoc, bc, ac cellDoc, name string) ([]verdict, string) {
	coreRead := name != "cleanup_preview"
	normalConcurrent := run.Load == "clients1" || run.Load == "clients3" || run.Load == "clients5"
	is1M := run.Rows >= 1000000
	var vs []verdict
	note := "-"

	if is1M && run.Load == "quiet" {
		switch name {
		case "overview":
			ok := ac.P50Ms <= 100 && ac.P95Ms <= 300
			vs = append(vs, verdict{check: "1M overview P50≤100ms & P95≤300ms", ok: ok,
				got: fmt.Sprintf("P50=%.1f P95=%.1f", ac.P50Ms, ac.P95Ms)})
			note = boolNote(ok)
		case "summary_today":
			ok := ac.P95Ms <= 200
			vs = append(vs, verdict{check: "1M 今日 summary P95≤200ms", ok: ok,
				got: fmt.Sprintf("P95=%.1f", ac.P95Ms)})
			note = boolNote(ok)
		case "summary_365d":
			ok := ac.P95Ms <= 500
			vs = append(vs, verdict{check: "1M 全年 summary P95≤500ms", ok: ok,
				got: fmt.Sprintf("P95=%.1f", ac.P95Ms)})
			note = boolNote(ok)
		case "requests_p1":
			ok := ac.P95Ms <= 300
			vs = append(vs, verdict{check: "1M 历史请求首页 P95≤300ms", ok: ok,
				got: fmt.Sprintf("P95=%.1f", ac.P95Ms)})
			note = boolNote(ok)
		}
	}
	if is1M && normalConcurrent && coreRead {
		ok2 := ac.MaxMs <= 2000
		vs = append(vs, verdict{check: "1M 正常并发核心只读 max≤2s", ok: ok2,
			got: fmt.Sprintf("%s max=%.0fms", name, ac.MaxMs)})
		ok5 := ac.MaxMs <= 5000
		vs = append(vs, verdict{check: "1M 核心只读 >5s 单元数=0", ok: ok5,
			got: fmt.Sprintf("%s max=%.0fms", name, ac.MaxMs)})
		if note == "-" {
			note = boolNote(ok2 && ok5)
		}
	}
	return vs, note
}

func boolNote(ok bool) string {
	if ok {
		return "达标"
	}
	return "未达标"
}

func loadIndex(path string) indexDoc {
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "读取失败:", path, err)
		os.Exit(1)
	}
	var idx indexDoc
	if err := json.Unmarshal(data, &idx); err != nil {
		fmt.Fprintln(os.Stderr, "解析失败:", path, err)
		os.Exit(1)
	}
	return idx
}

func keyRuns(idx indexDoc) map[string]runDoc {
	out := map[string]runDoc{}
	for _, r := range idx.Runs {
		var doc runDoc
		if err := json.Unmarshal(r.Doc, &doc); err != nil {
			continue
		}
		key := fmt.Sprintf("%d|%s|%s", doc.Rows, doc.Dist, doc.Load)
		out[key] = doc
	}
	return out
}

func cellsByName(cells []cellDoc) map[string]cellDoc {
	out := map[string]cellDoc{}
	for _, c := range cells {
		out[c.Name] = c
	}
	return out
}

func unionKeys(a, b map[string]runDoc) []string {
	seen := map[string]bool{}
	var out []string
	for k := range a {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	for k := range b {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

func unionCellNames(a, b map[string]cellDoc) []string {
	seen := map[string]bool{}
	var out []string
	for k := range a {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	for k := range b {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func ratio(before, after float64) string {
	if before <= 0 {
		return "-"
	}
	r := after / before
	if r >= 0.999 && r <= 1.001 {
		return "≈1.00"
	}
	return fmt.Sprintf("%.2fx", r)
}
