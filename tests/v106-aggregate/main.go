// Command v106-aggregate — 把 shots/v106-runs/ 下的多次 v106-bench 运行报告
// 聚合成单一索引 JSON（schema 1），供 v106-compare 与汇报使用。
//
// 用法：
//
//	go run ./tests/v106-aggregate -in shots\v106-runs -prefix v105- \
//	    -out shots\v106-baseline-v105.json -version v1.0.5
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func main() {
	in := flag.String("in", "", "运行报告目录（含多个 schema-1 JSON）")
	prefix := flag.String("prefix", "", "仅聚合标签前缀匹配的文件（可空 = 全部）")
	out := flag.String("out", "", "聚合输出路径")
	version := flag.String("version", "", "版本标签（写入聚合根）")
	commit := flag.String("commit", "", "commit（写入聚合根）")
	flag.Parse()
	if *in == "" || *out == "" {
		fmt.Fprintln(os.Stderr, "需要 -in 与 -out")
		os.Exit(2)
	}

	files, err := filepath.Glob(filepath.Join(*in, "*.json"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "glob 失败:", err)
		os.Exit(1)
	}
	sort.Strings(files)
	type runIndex struct {
		File string          `json:"file"`
		Tag  string          `json:"tag"`
		Doc  json.RawMessage `json:"doc"`
	}
	var runs []runIndex
	for _, f := range files {
		base := filepath.Base(f)
		if strings.HasPrefix(base, "index-") || strings.HasPrefix(base, "aggregate") {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			fmt.Fprintln(os.Stderr, "读取失败:", f, err)
			os.Exit(1)
		}
		var probe struct {
			Schema int    `json:"schema"`
			Tag    string `json:"tag"`
		}
		if err := json.Unmarshal(data, &probe); err != nil || probe.Schema != 1 {
			continue // 非 bench 报告（聚合索引自身等），跳过
		}
		if *prefix != "" && !strings.HasPrefix(probe.Tag, *prefix) {
			continue
		}
		runs = append(runs, runIndex{File: base, Tag: probe.Tag, Doc: data})
	}
	if len(runs) == 0 {
		fmt.Fprintln(os.Stderr, "未找到匹配的运行报告")
		os.Exit(1)
	}

	index := map[string]any{
		"schema":    1,
		"kind":      "v106-bench-index",
		"version":   *version,
		"commit":    *commit,
		"generated": time.Now().Format(time.RFC3339),
		"run_count": len(runs),
		"runs":      runs,
	}
	data, _ := json.MarshalIndent(index, "", " ")
	if err := os.WriteFile(*out, data, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "写入失败:", err)
		os.Exit(1)
	}
	fmt.Printf("aggregated %d runs -> %s\n", len(runs), *out)
}
