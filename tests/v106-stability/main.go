// Command v106-stability — v1.0.6 契约 §8：≥4h 连续后台稳定性采样与趋势分析
// （Agent C）。
//
// sample 模式（守护进程）：每 -interval 秒采样一行 JSONL：
//
//   - 进程：存活/CPU（GetProcessTimes 增量）/私有字节/工作集/句柄/线程数/
//     WebView2 子进程数/全部子进程数；
//
//   - 运行时：heap_alloc/heap_sys/goroutines（/api/v1/debug/stats，需
//     TOKENMONITOR_DEBUG=1）；SSE clients/dropped_frames（/api/v1/debug/sse）；
//
//   - 延迟探针：overview / summary today / summary 365d（各 1 样本）；
//
//   - 文件：monitor.db 与 monitor.db-wal 大小（数据目录）；
//
//   - 采集错误：应用 stderr 日志中错误行增量（按模式匹配）。
//
//     应用进程退出 → 写末行后自行退出；-max-hours 到期 → 退出（由编排脚本收尾）。
//
// analyze 模式：读 JSONL → **分段回归趋势分析**（契约 §8：不得仅首尾对比）：
//
//   - 全窗口 OLS 斜率（每小时变化量）+ R²；
//   - 分段均值（默认 30min/段）+ 阶跃检测（段均值相对首段 >+50% 且持续 ≥2 段）；
//   - 分类：growing / shrinking / stable / step-up / step-down / noisy
//     （阈值按指标族设定，见 metricPolicy）；
//   - 首尾对比仅作附表，不作结论依据。
//
// 用法：
//
//	go run ./tests/v106-stability -mode sample -pid 1234 -base http://127.0.0.1:9197 \
//	    -datadir %APPDATA%\TokenMonitor -out shots\v106-stability\samples.jsonl \
//	    -interval 30 -max-hours 4.2 -log app.log
//	go run ./tests/v106-stability -mode analyze -in samples.jsonl \
//	    -out shots\v106-stability\trend.md -segment-min 30
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func main() {
	mode := flag.String("mode", "sample", "sample|analyze")
	pid := flag.Int("pid", 0, "sample：目标进程 PID")
	base := flag.String("base", "http://127.0.0.1:9197", "sample：应用 HTTP 基址")
	dataDir := flag.String("datadir", "", "sample：数据目录（monitor.db 所在）")
	out := flag.String("out", "", "sample：JSONL 输出；analyze：Markdown 输出")
	intervalSec := flag.Int("interval", 30, "采样间隔秒")
	maxHours := flag.Float64("max-hours", 0, "sample：最大运行小时（0 = 直到应用退出）")
	logPath := flag.String("log", "", "sample：应用 stderr 日志（错误行计数）")
	in := flag.String("in", "", "analyze：JSONL 输入")
	segmentMin := flag.Int("segment-min", 30, "analyze：分段分钟数")
	flag.Parse()

	switch *mode {
	case "sample":
		runSample(*pid, *base, *dataDir, *out, time.Duration(*intervalSec)*time.Second, *maxHours, *logPath)
	case "analyze":
		runAnalyze(*in, *out, *segmentMin)
	case "children":
		runChildrenDump(*pid)
	default:
		fmt.Fprintln(os.Stderr, "需要 -mode sample|analyze|children")
		os.Exit(2)
	}
}

// runChildrenDump 诊断：列出目标进程的全部直接子进程（名称+PID），与
// Get-CimInstance 对照用。
func runChildrenDump(pid int) {
	if pid == 0 {
		fmt.Fprintln(os.Stderr, "children 需要 -pid")
		os.Exit(2)
	}
	names := childProcessNames(pid)
	fmt.Printf("pid=%d children=%d\n", pid, len(names))
	fmt.Printf("webview2_machine=%d\n", countWebview2All())
	for _, n := range names {
		fmt.Printf("  pid=%d name=%q\n", n.PID, n.Name)
		fmt.Printf("    raw=%v\n", n.Raw)
	}
}

// ---------------------------------------------------------------------------
// sample
// ---------------------------------------------------------------------------

type sampleRow struct {
	TSUnixMS         int64   `json:"ts_unix_ms"`
	TSRFC3339        string  `json:"ts"`
	ElapsedMin       float64 `json:"elapsed_min"`
	Alive            bool    `json:"alive"`
	CPUMs            float64 `json:"cpu_ms"` // 距上次采样增量
	PrivateMB        float64 `json:"private_mb"`
	WorkingSetMB     float64 `json:"workingset_mb"`
	Handles          int     `json:"handles"`
	Threads          int     `json:"threads"`
	Webview2Children int     `json:"webview2_children"`
	ChildrenTotal    int     `json:"children_total"`
	Webview2Machine  int     `json:"webview2_machine"` // 全机参考（归属不明）
	HeapAllocMB      float64 `json:"heap_alloc_mb"`
	HeapSysMB        float64 `json:"heap_sys_mb"`
	Goroutines       int     `json:"goroutines"`
	SSEClients       int     `json:"sse_clients"`
	SSEDropped       int64   `json:"sse_dropped_frames"`
	HealthOK         bool    `json:"health_ok"`
	LatOverviewMs    float64 `json:"lat_overview_ms"`
	LatSumTodayMs    float64 `json:"lat_summary_today_ms"`
	LatSum365Ms      float64 `json:"lat_summary_365d_ms"`
	DBMB             float64 `json:"db_mb"`
	WALMB            float64 `json:"wal_mb"`
	LogErrDelta      int     `json:"log_err_delta"`
	LogErrTotal      int     `json:"log_err_total"`
}

func runSample(pid int, base, dataDir, out string, interval time.Duration, maxHours float64, logPath string) {
	if pid == 0 || dataDir == "" || out == "" {
		fmt.Fprintln(os.Stderr, "sample 需要 -pid -datadir -out")
		os.Exit(2)
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "创建目录失败:", err)
		os.Exit(1)
	}
	f, err := os.Create(out)
	if err != nil {
		fmt.Fprintln(os.Stderr, "创建输出失败:", err)
		os.Exit(1)
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	client := &http.Client{Timeout: 8 * time.Second}
	start := time.Now()
	deadline := time.Time{}
	if maxHours > 0 {
		deadline = start.Add(time.Duration(maxHours * float64(time.Hour)))
	}

	todayStr := time.Now().Format("2006-01-02")
	d364 := time.Now().AddDate(0, 0, -364).Format("2006-01-02")
	probeURLs := map[string]string{
		"overview": base + "/api/v1/overview",
		"today":    base + "/api/v1/usage/summary?range=today",
		"365d":     base + "/api/v1/usage/summary?range=custom&from=" + d364 + "&to=" + todayStr,
	}

	var lastCPU float64
	logOffset := int64(0)
	logErrTotal := 0
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		row := sampleRow{TSRFC3339: time.Now().Format(time.RFC3339)}
		row.TSUnixMS = time.Now().UnixMilli()
		row.ElapsedMin = time.Since(start).Minutes()
		row.Alive = processAlive(pid)
		if row.Alive {
			cpu := processCPUMs(pid)
			row.CPUMs = cpu - lastCPU
			if lastCPU == 0 {
				row.CPUMs = 0
			}
			lastCPU = cpu
			row.PrivateMB = processPrivateMB(pid)
			row.WorkingSetMB = processWorkingSetMB(pid)
			row.Handles = processHandleCount(pid)
			row.Threads = processThreadCount(pid)
			row.Webview2Children, row.ChildrenTotal = childProcessCounts(pid)
			row.Webview2Machine = countWebview2All()
		}
		// 运行时 API。
		if stats, ok := fetchDebugStats(client, base); ok {
			row.HeapAllocMB = float64(stats.HeapAlloc) / (1024 * 1024)
			row.HeapSysMB = float64(stats.HeapSys) / (1024 * 1024)
			row.Goroutines = stats.Goroutines
			row.SSEClients = stats.SSEClients
		}
		if sse, ok := fetchSSEStats(client, base); ok {
			row.SSEDropped = sse.DroppedFrames
		}
		row.HealthOK = httpProbeOK(client, base+"/api/v1/health")
		row.LatOverviewMs = timeGet(client, probeURLs["overview"])
		row.LatSumTodayMs = timeGet(client, probeURLs["today"])
		row.LatSum365Ms = timeGet(client, probeURLs["365d"])
		// 文件大小。
		row.DBMB = fileSizeMB(filepath.Join(dataDir, "monitor.db"))
		row.WALMB = fileSizeMB(filepath.Join(dataDir, "monitor.db-wal"))
		// 日志错误增量。
		if logPath != "" {
			delta := logErrorDelta(logPath, &logOffset, &logErrTotal)
			row.LogErrDelta = delta
			row.LogErrTotal = logErrTotal
		}

		data, _ := json.Marshal(row)
		w.Write(data)
		w.WriteByte('\n')
		w.Flush()

		if !row.Alive {
			fmt.Println("stability-sample: 应用进程已退出，写出末行")
			return
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			fmt.Println("stability-sample: 达到 max-hours，退出")
			return
		}
		<-ticker.C
	}
}

type debugStatsPayload struct {
	HeapAlloc  uint64 `json:"heap_alloc"`
	HeapSys    uint64 `json:"heap_sys"`
	Goroutines int    `json:"goroutines"`
	SSEClients int    `json:"sse_clients"`
}

func fetchDebugStats(client *http.Client, base string) (debugStatsPayload, bool) {
	var p debugStatsPayload
	resp, err := client.Get(base + "/api/v1/debug/stats")
	if err != nil || resp.StatusCode != 200 {
		if resp != nil {
			resp.Body.Close()
		}
		return p, false
	}
	defer resp.Body.Close()
	return p, json.NewDecoder(resp.Body).Decode(&p) == nil
}

type sseStatsPayload struct {
	Clients          int    `json:"clients"`
	ConnectionsTotal uint64 `json:"connections_total"`
	DroppedFrames    int64  `json:"dropped_frames"`
}

func fetchSSEStats(client *http.Client, base string) (sseStatsPayload, bool) {
	var p sseStatsPayload
	resp, err := client.Get(base + "/api/v1/debug/sse")
	if err != nil || resp.StatusCode != 200 {
		if resp != nil {
			resp.Body.Close()
		}
		return p, false
	}
	defer resp.Body.Close()
	return p, json.NewDecoder(resp.Body).Decode(&p) == nil
}

func httpProbeOK(client *http.Client, url string) bool {
	resp, err := client.Get(url)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == 200
}

func timeGet(client *http.Client, url string) float64 {
	t0 := time.Now()
	resp, err := client.Get(url)
	if err != nil {
		return -1
	}
	defer resp.Body.Close()
	buf := make([]byte, 32*1024)
	for {
		_, rerr := resp.Body.Read(buf)
		if rerr != nil {
			break
		}
	}
	if resp.StatusCode >= 400 {
		return -1
	}
	return float64(time.Since(t0).Microseconds()) / 1000.0
}

func fileSizeMB(p string) float64 {
	fi, err := os.Stat(p)
	if err != nil {
		return -1
	}
	return float64(fi.Size()) / (1024 * 1024)
}

// logErrorDelta 按文件偏移续读，返回错误行增量并把累计值写入 total。
var logErrPatterns = []string{"采集失败", "采集错误", "错误", "error", "failed", "panic"}

func logErrorDelta(path string, offset *int64, total *int) int {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return 0
	}
	if st.Size() < *offset {
		*offset = 0 // 日志被截断/轮转
	}
	if _, err := f.Seek(*offset, 0); err != nil {
		return 0
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 256*1024), 256*1024)
	delta := 0
	for sc.Scan() {
		line := sc.Text()
		lower := strings.ToLower(line)
		for _, pat := range logErrPatterns {
			if strings.Contains(lower, strings.ToLower(pat)) {
				delta++
				break
			}
		}
	}
	*offset = st.Size()
	*total += delta
	return delta
}

// ---------------------------------------------------------------------------
// analyze（分段回归趋势）
// ---------------------------------------------------------------------------

type analyzeMetric struct {
	Key          string  `json:"key"`
	Label        string  `json:"label"`
	Unit         string  `json:"unit"`
	First        float64 `json:"first"`
	Last         float64 `json:"last"`
	Min          float64 `json:"min"`
	Max          float64 `json:"max"`
	Mean         float64 `json:"mean"`
	SlopePerHour float64 `json:"slope_per_hour"`
	R2           float64 `json:"r2"`
	Class        string  `json:"class"`
	Note         string  `json:"note"`
}

func runAnalyze(in, out string, segmentMin int) {
	if in == "" {
		fmt.Fprintln(os.Stderr, "analyze 需要 -in")
		os.Exit(2)
	}
	rows := readSamples(in)
	if len(rows) < 4 {
		fmt.Fprintln(os.Stderr, "样本不足（<4）")
		os.Exit(1)
	}
	t0 := rows[0].TSUnixMS
	durationHours := float64(rows[len(rows)-1].TSUnixMS-t0) / 3600000.0
	hourOf := func(r sampleRow) float64 { return float64(r.TSUnixMS-t0) / 3600000.0 }

	// 派生指标：CPU 增量已是每样本值；日志错误用总量序列。
	type metricDef struct {
		key   string
		label string
		unit  string
		get   func(r sampleRow) float64
	}
	defs := []metricDef{
		{"private_mb", "私有内存", "MB", func(r sampleRow) float64 { return r.PrivateMB }},
		{"workingset_mb", "工作集", "MB", func(r sampleRow) float64 { return r.WorkingSetMB }},
		{"heap_alloc_mb", "Go 堆存活", "MB", func(r sampleRow) float64 { return r.HeapAllocMB }},
		{"goroutines", "goroutine 数", "", func(r sampleRow) float64 { return float64(r.Goroutines) }},
		{"handles", "句柄数", "", func(r sampleRow) float64 { return float64(r.Handles) }},
		{"threads", "线程数", "", func(r sampleRow) float64 { return float64(r.Threads) }},
		{"webview2_children", "WebView2 子进程", "", func(r sampleRow) float64 { return float64(r.Webview2Children) }},
		{"webview2_machine", "WebView2 全机(参考)", "", func(r sampleRow) float64 { return float64(r.Webview2Machine) }},
		{"children_total", "子进程总数", "", func(r sampleRow) float64 { return float64(r.ChildrenTotal) }},
		{"sse_clients", "SSE 客户端", "", func(r sampleRow) float64 { return float64(r.SSEClients) }},
		{"sse_dropped_frames", "SSE 丢帧(累计)", "", func(r sampleRow) float64 { return float64(r.SSEDropped) }},
		{"db_mb", "monitor.db", "MB", func(r sampleRow) float64 { return r.DBMB }},
		{"wal_mb", "monitor.db-wal", "MB", func(r sampleRow) float64 { return r.WALMB }},
		{"lat_overview_ms", "延迟 overview", "ms", func(r sampleRow) float64 { return r.LatOverviewMs }},
		{"lat_summary_today_ms", "延迟 summary today", "ms", func(r sampleRow) float64 { return r.LatSumTodayMs }},
		{"lat_summary_365d_ms", "延迟 summary 365d", "ms", func(r sampleRow) float64 { return r.LatSum365Ms }},
		{"cpu_ms", "CPU 增量/样本", "ms", func(r sampleRow) float64 { return r.CPUMs }},
		{"log_err_total", "采集错误行(累计)", "", func(r sampleRow) float64 { return float64(r.LogErrTotal) }},
	}

	var metrics []analyzeMetric
	for _, d := range defs {
		// 仅存活样本进入指标序列：进程退出后的末行（全零指标）会污染趋势。
		vals := make([]float64, 0, len(rows))
		times := make([]float64, 0, len(rows))
		for _, r := range rows {
			if !r.Alive {
				continue
			}
			v := d.get(r)
			if v < 0 {
				continue // -1 = 探测失败
			}
			vals = append(vals, v)
			times = append(times, hourOf(r))
		}
		if len(vals) < 4 {
			continue
		}
		m := analyzeMetric{Key: d.key, Label: d.label, Unit: d.unit}
		m.First, m.Last = vals[0], vals[len(vals)-1]
		m.Min, m.Max, m.Mean = stats(vals)
		m.SlopePerHour, m.R2 = olsSlope(times, vals)
		m.Class, m.Note = classifyTrend(d.key, m, vals, times, segmentMin)
		metrics = append(metrics, m)
	}

	// 报告。
	var sb strings.Builder
	sb.WriteString("# v1.0.6 ≥4h 稳定性趋势分析\n\n")
	sb.WriteString(fmt.Sprintf("样本数 %d，时长 %.2f 小时，分段 %d 分钟。**趋势结论基于分段回归（OLS 斜率 + 分段均值/阶跃），首尾对比仅作附表**。\n\n",
		len(rows), durationHours, segmentMin))
	sb.WriteString("| 指标 | 首值 | 末值 | 均值 | min/max | 斜率/小时 | R² | 分类 | 备注 |\n")
	sb.WriteString("|---|---|---|---|---|---|---|---|---|\n")
	for _, m := range metrics {
		sb.WriteString(fmt.Sprintf("| %s (%s) | %.2f | %.2f | %.2f | %.2f/%.2f | %+.4f | %.2f | **%s** | %s |\n",
			m.Label, m.Unit, m.First, m.Last, m.Mean, m.Min, m.Max, m.SlopePerHour, m.R2, m.Class, m.Note))
	}
	// 存活/健康摘要。
	deadIdx := -1
	for i, r := range rows {
		if !r.Alive {
			deadIdx = i
			break
		}
	}
	healthBad := 0
	latBad := 0
	for _, r := range rows {
		if !r.Alive {
			continue
		}
		if !r.HealthOK {
			healthBad++
		}
		if r.LatOverviewMs > 5000 || r.LatSumTodayMs > 5000 {
			latBad++
		}
	}
	sb.WriteString(fmt.Sprintf("\n健康摘要：进程退出于样本 %d/%d；health 失败 %d 样本；overview/today 延迟 >5s 共 %d 样本。\n",
		deadIdx+1, len(rows), healthBad, latBad))
	// 首尾对比附表。
	sb.WriteString("\n## 附表：首尾对比（仅参考，非结论依据）\n\n| 指标 | 首值 | 末值 | 变化 |\n|---|---|---|---|\n")
	for _, m := range metrics {
		delta := m.Last - m.First
		sb.WriteString(fmt.Sprintf("| %s | %.2f | %.2f | %+.2f%s |\n", m.Label, m.First, m.Last, delta, m.Unit))
	}

	report := sb.String()
	fmt.Print(report)
	if out != "" {
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err == nil {
			if err := os.WriteFile(out, []byte(report), 0o644); err != nil {
				fmt.Fprintln(os.Stderr, "写入失败:", err)
				os.Exit(1)
			}
			fmt.Println("written:", out)
		}
	}
	// JSON 附带。
	if jsonOut := strings.TrimSuffix(out, ".md") + ".json"; out != "" {
		data, _ := json.MarshalIndent(map[string]any{"metrics": metrics, "sample_count": len(rows), "duration_hours": durationHours}, "", " ")
		_ = os.WriteFile(jsonOut, data, 0o644)
	}
}

func readSamples(path string) []sampleRow {
	f, err := os.Open(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "读取失败:", err)
		os.Exit(1)
	}
	defer f.Close()
	var rows []sampleRow
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r sampleRow
		if err := json.Unmarshal([]byte(line), &r); err == nil {
			rows = append(rows, r)
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].TSUnixMS < rows[j].TSUnixMS })
	return rows
}

func stats(vals []float64) (min, max, mean float64) {
	min = vals[0]
	max = vals[0]
	sum := 0.0
	for _, v := range vals {
		if v < min {
			min = v
		}
		if v > max {
			max = v
		}
		sum += v
	}
	mean = sum / float64(len(vals))
	return
}

// olsSlope 普通最小二乘回归：y = a + b·x；返回斜率 b（每小时）与 R²。
func olsSlope(xs, ys []float64) (float64, float64) {
	n := len(xs)
	if n < 2 {
		return 0, 0
	}
	mx, my := 0.0, 0.0
	for i := 0; i < n; i++ {
		mx += xs[i]
		my += ys[i]
	}
	mx /= float64(n)
	my /= float64(n)
	var sxy, sxx, syy float64
	for i := 0; i < n; i++ {
		dx := xs[i] - mx
		dy := ys[i] - my
		sxy += dx * dy
		sxx += dx * dx
		syy += dy * dy
	}
	if sxx == 0 {
		return 0, 0
	}
	b := sxy / sxx
	r2 := 0.0
	if syy > 0 {
		r2 = (sxy * sxy) / (sxx * syy)
	}
	return b, r2
}

// classifyTrend 按指标族阈值分类趋势。
func classifyTrend(key string, m analyzeMetric, vals, times []float64, segmentMin int) (string, string) {
	span := times[len(times)-1] - times[0]
	if span <= 0 {
		return "noisy", "时间跨度为零"
	}
	base := m.Mean
	if base == 0 {
		base = 1
	}
	// 分段均值。
	segCount := int(math.Ceil(span * 60 / float64(segmentMin)))
	if segCount < 2 {
		segCount = 2
	}
	segMeans := make([]float64, segCount)
	segCounts := make([]int, segCount)
	for i := range vals {
		s := int((times[i] - times[0]) * 60 / float64(segmentMin))
		if s >= segCount {
			s = segCount - 1
		}
		segMeans[s] += vals[i]
		segCounts[s]++
	}
	for i := range segMeans {
		if segCounts[i] > 0 {
			segMeans[i] /= float64(segCounts[i])
		}
	}
	// 阶跃检测：后段均值相对首段 >+50%（或 <-50%）且持续 ≥2 段。
	step := ""
	firstSeg := segMeans[0]
	if firstSeg <= 0 {
		firstSeg = 1
	}
	sustainedUp, sustainedDown := 0, 0
	for i := 1; i < len(segMeans); i++ {
		ratio := segMeans[i] / firstSeg
		if ratio > 1.5 {
			sustainedUp++
			sustainedDown = 0
		} else if ratio < 0.5 {
			sustainedDown++
			sustainedUp = 0
		} else {
			sustainedUp, sustainedDown = 0, 0
		}
		if sustainedUp >= 2 {
			step = "step-up"
			break
		}
		if sustainedDown >= 2 {
			step = "step-down"
			break
		}
	}
	// 斜率阈值（相对首段均值的每小时变化百分比）。
	relSlope := m.SlopePerHour / firstSeg * 100 // %/小时
	strong := m.R2 >= 0.3
	var class string
	switch key {
	case "sse_dropped_frames", "log_err_total":
		// 累计量：斜率 > 0 即增长（错误/丢帧不应持续增长）。
		if m.SlopePerHour > 0.01 && strong {
			class = "growing"
		} else if m.SlopePerHour <= 0.01 {
			class = "stable"
		} else {
			class = "noisy"
		}
	case "lat_overview_ms", "lat_summary_today_ms", "lat_summary_365d_ms":
		switch {
		case step != "":
			class = step
		case strong && relSlope > 20:
			class = "growing"
		case strong && relSlope < -20:
			class = "shrinking"
		default:
			class = "stable"
		}
	default:
		switch {
		case step != "":
			class = step
		case strong && relSlope > 5:
			class = "growing"
		case strong && relSlope < -5:
			class = "shrinking"
		default:
			class = "stable"
		}
	}
	note := fmt.Sprintf("分段均值 %s；relSlope=%+.1f%%/h", fmtSegMeans(segMeans, segCounts), relSlope)
	return class, note
}

func fmtSegMeans(segMeans []float64, segCounts []int) string {
	parts := make([]string, 0, len(segMeans))
	for i, v := range segMeans {
		if i < len(segCounts) && segCounts[i] == 0 {
			continue // 空段不显示（样本不足以覆盖该段）
		}
		parts = append(parts, fmt.Sprintf("%.1f", v))
	}
	return strings.Join(parts, "→")
}
