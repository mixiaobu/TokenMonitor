// diff.go — 两份 dump 的深度比对 + 独立参考分类。
//
// 分类语义：
//
//	MATCHES-BOTH   完全一致（既有正确行为）
//	GT-V105        不一致，独立参考与 v1.0.5 一致（v1.0.6 回归或口径变化）
//	GT-V106        不一致，独立参考与 v1.0.6 一致（v1.0.5 旧错误被修复）
//	GT-NEITHER     不一致，两侧都不符合参考（需人工分析）
//	EXPECTED       预期内差异（如 schema_version 升级）
//	UNCLASSIFIED   无参考可对照（内部状态/派生值），列出供人工判断
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
)

type diffEntry struct {
	Path   string
	Before string
	After  string
	Class  string
	Note   string
}

func runDiff(beforePath, afterPath, out string) {
	if beforePath == "" || afterPath == "" {
		fmt.Fprintln(os.Stderr, "diff 需要 -before 与 -after")
		os.Exit(2)
	}
	bm := loadDumpMap(beforePath)
	am := loadDumpMap(afterPath)
	gt := extractGT(bm)

	var entries []diffEntry
	compareMaps("$", bm, am, gt, &entries)

	// 汇总。
	counts := map[string]int{}
	for _, e := range entries {
		counts[e.Class]++
	}
	var sb strings.Builder
	sb.WriteString("# v1.0.5 vs v1.0.6 一致性差分\n\n")
	sb.WriteString(fmt.Sprintf("一致 %d | GT-v1.0.5 %d | GT-v1.0.6 %d | 两侧不符 %d | 预期 %d | 未分类 %d\n\n",
		counts["MATCHES-BOTH"], counts["GT-V105"], counts["GT-V106"], counts["GT-NEITHER"], counts["EXPECTED"], counts["UNCLASSIFIED"]))
	sb.WriteString("| 路径 | v1.0.5 | v1.0.6 | 分类 | 备注 |\n|---|---|---|---|---|\n")
	for _, e := range entries {
		if e.Class == "MATCHES-BOTH" {
			continue
		}
		sb.WriteString(fmt.Sprintf("| %s | %s | %s | %s | %s |\n", e.Path, e.Before, e.After, e.Class, e.Note))
	}
	if counts["MATCHES-BOTH"] > 0 {
		sb.WriteString(fmt.Sprintf("\n（另有 %d 条路径完全一致，略）\n", counts["MATCHES-BOTH"]))
	}
	report := sb.String()
	fmt.Print(report)
	if out != "" {
		if err := os.WriteFile(out, []byte(report), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "写入失败:", err)
			os.Exit(1)
		}
		fmt.Println("written:", out)
	}
	// 退出码：存在 GT-NEITHER 或 UNCLASSIFIED 视为需要人工关注。
	if counts["GT-NEITHER"]+counts["UNCLASSIFIED"] > 0 {
		os.Exit(1)
	}
}

func loadDumpMap(path string) map[string]any {
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "读取失败:", path, err)
		os.Exit(1)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		fmt.Fprintln(os.Stderr, "解析失败:", path, err)
		os.Exit(1)
	}
	return m
}

func extractGT(m map[string]any) map[string]any {
	if gt, ok := m["ground_truth"].(map[string]any); ok {
		return gt
	}
	return map[string]any{}
}

func compareMaps(path string, b, a map[string]any, gt map[string]any, out *[]diffEntry) {
	keys := map[string]bool{}
	for k := range b {
		keys[k] = true
	}
	for k := range a {
		keys[k] = true
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	for _, k := range sorted {
		compareValues(path+"."+k, b[k], a[k], gt, out)
	}
}

func compareValues(path string, b, a any, gt map[string]any, out *[]diffEntry) {
	bNil, aNil := b == nil, a == nil
	if bNil || aNil {
		if bNil == aNil && fmt.Sprint(b) == fmt.Sprint(a) {
			*out = append(*out, diffEntry{Path: path, Class: "MATCHES-BOTH"})
			return
		}
		class, note := classify(path, fmt.Sprint(b), fmt.Sprint(a), gt)
		*out = append(*out, diffEntry{Path: path, Before: fmt.Sprint(b), After: fmt.Sprint(a), Class: class, Note: note})
		return
	}
	bMap, bIsMap := b.(map[string]any)
	aMap, aIsMap := a.(map[string]any)
	if bIsMap && aIsMap {
		compareMaps(path, bMap, aMap, gt, out)
		return
	}
	bList, bIsList := b.([]any)
	aList, aIsList := a.([]any)
	if bIsList && aIsList {
		compareLists(path, bList, aList, gt, out)
		return
	}
	if bIsList != aIsList {
		*out = append(*out, diffEntry{Path: path, Before: typeOf(b), After: typeOf(a), Class: "UNCLASSIFIED", Note: "类型不同"})
		return
	}
	if sameScalar(b, a) {
		*out = append(*out, diffEntry{Path: path, Class: "MATCHES-BOTH"})
		return
	}
	class, note := classify(path, fmt.Sprint(b), fmt.Sprint(a), gt)
	*out = append(*out, diffEntry{Path: path, Before: fmt.Sprint(b), After: fmt.Sprint(a), Class: class, Note: note})
}

func compareLists(path string, b, a []any, gt map[string]any, out *[]diffEntry) {
	n := len(b)
	if len(a) < n {
		n = len(a)
	}
	diffCount := 0
	for i := 0; i < n; i++ {
		if !sameScalar(b[i], a[i]) {
			// 列表元素若是对象则递归。
			if _, okB := b[i].(map[string]any); okB {
				if _, okA := a[i].(map[string]any); okA {
					before := fmtCount(diffCount)
					compareMaps(fmt.Sprintf("%s[%s]", path, before), b[i].(map[string]any), a[i].(map[string]any), gt, out)
					continue
				}
			}
			diffCount++
		}
	}
	if len(b) != len(a) {
		*out = append(*out, diffEntry{Path: path + ".length", Before: fmt.Sprint(len(b)), After: fmt.Sprint(a), Class: "UNCLASSIFIED", Note: "列表长度不同"})
		return
	}
	if diffCount == 0 {
		*out = append(*out, diffEntry{Path: path, Class: "MATCHES-BOTH"})
	}
}

func fmtCount(n int) string { return fmt.Sprint(n) }

func typeOf(v any) string {
	switch v.(type) {
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case nil:
		return "null"
	default:
		return "scalar"
	}
}

func sameScalar(b, a any) bool {
	// JSON 数字统一为 float64；字符串精确比较。
	if fb, ok := b.(float64); ok {
		if fa, ok2 := a.(float64); ok2 {
			return fb == fa
		}
	}
	return fmt.Sprint(b) == fmt.Sprint(a)
}

// classify 对照独立参考判定差异方向。
func classify(path, before, after string, gt map[string]any) (string, string) {
	// 预期内差异。
	if path == "$.schema_version" {
		return "EXPECTED", "schema 版本升级（迁移）"
	}
	if strings.HasPrefix(path, "$.meta.") {
		return "EXPECTED", "元数据（时间戳/路径）"
	}
	// GT 对照：windows.<w>.<field>。
	if val, ok := lookupGT(gt, path); ok {
		gtStr := fmt.Sprint(val)
		switch {
		case before == gtStr && after == gtStr:
			return "GT-NEITHER", fmt.Sprintf("GT=%s（两侧同值但不同于 GT？检查）", gtStr)
		case after == gtStr:
			return "GT-V106", fmt.Sprintf("GT=%s；v1.0.5 旧错误被修复或口径变化", gtStr)
		case before == gtStr:
			return "GT-V105", fmt.Sprintf("GT=%s；v1.0.6 回归或口径变化", gtStr)
		default:
			return "GT-NEITHER", fmt.Sprintf("GT=%s；两侧均不符", gtStr)
		}
	}
	return "UNCLASSIFIED", "无独立参考对照"
}

// lookupGT 把 dump 路径映射到 ground_truth 路径。
func lookupGT(gt map[string]any, path string) (any, bool) {
	// $.aggregates.<w>.<field> → gt.windows.<w>.<field>
	if rest, ok := strings.CutPrefix(path, "$.aggregates."); ok {
		parts := strings.SplitN(rest, ".", 2)
		if len(parts) == 2 {
			if w, ok := gt["windows"].(map[string]any); ok {
				if win, ok := w[parts[0]].(map[string]any); ok {
					field := gtFieldMap(parts[1])
					if v, ok := win[field]; ok {
						return v, true
					}
				}
			}
		}
	}
	// $.daily_rows.<date>.<field> → gt.per_day.<date>.<field>
	if rest, ok := strings.CutPrefix(path, "$.daily_rows."); ok {
		parts := strings.SplitN(rest, ".", 2)
		if len(parts) == 2 {
			if pd, ok := gt["per_day"].(map[string]any); ok {
				if day, ok := pd[parts[0]].(map[string]any); ok {
					field := gtFieldMap(parts[1])
					if v, ok := day[field]; ok {
						return v, true
					}
				}
			}
		}
	}
	// $.counts.requests_by_instance → gt.requests
	if path == "$.counts.requests_by_instance" {
		if v, ok := gt["requests"]; ok {
			return v, true
		}
	}
	// $.gaps.recent_count → gt.gap_count
	if path == "$.gaps.recent_count" {
		if v, ok := gt["gap_count"]; ok {
			return v, true
		}
	}
	return nil, false
}

// gtFieldMap 把 dump 字段名映射到 GT 字段名。
func gtFieldMap(field string) string {
	switch field {
	case "requests":
		return "requests"
	case "input_tokens":
		return "input_tokens"
	case "output_tokens":
		return "output_tokens"
	case "cached_tokens":
		return "cached_tokens"
	case "total_tokens":
		return "total_tokens"
	case "prefill_tokens", "prefill":
		return "prefill_tokens"
	case "cache_hit_rate":
		return "cache_hit_rate"
	case "weighted_decode_tok_s", "avg_decode_tok_s":
		return "weighted_decode_tok_s"
	}
	return field
}
