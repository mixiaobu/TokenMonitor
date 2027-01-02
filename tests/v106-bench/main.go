// Command v106-bench — v1.0.6 契约 §6：可重复性能基准 harness（Agent C）。
//
// 与 tests/v105r2-summary 同栈（storage.Open → api.Deps → server.New，
// SSE hub + slowlog 接线镜像 app.go 生产形态），但扩展为完整矩阵：
//
//   - 规模 1万/10万/100万 × 分布 6 种（均匀/近期高频/单日集中/高缓存/
//     多模型/普通+异常混合）× 负载（空载/持续采集/1/3/5 客户端/采集+查询+清理）；
//   - 端点 overview/summary/daily/hourly/trend/requests/status/cleanup；
//   - 指标 P50/P95/P99/max + 语句数/op + DB 池统计差值 + 内存分配/op +
//     进程 CPU/op + 错误数；冷启动段与预热段分报；
//   - 固定种子（42）+ 可选 -anchor 固定锚点时间 → 同数据集可复跑；
//   - 隔离目录（默认 tmp/v106-bench/<tag>/）+ 隔离库。
//
// v1.0.5 对照：同一 harness 源码拷入 git worktree（tmp/v105-worktree @c3be8c3）
// 构建，库/数据/测量代码完全一致，仅内部包版本不同（scripts/v106-bench.ps1 编排）。
//
// 用法（仓库根目录）：
//
//	$env:Path = "C:\Go\bin;" + $env:Path
//	go run ./tests/v106-bench -rows 1000000 -dist uniform -profile core \
//	    -tag v105-1m -commit <sha> -out shots\v106-runs\v105-1m.json
//
// 输出：控制台摘要 + JSON 报告（schema 1）。package main，无测试（harness 命令）。
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"

	sqlitedrv "modernc.org/sqlite"
	"tokenmonitor/internal/api"
	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/server"
	"tokenmonitor/internal/storage"
	"tokenmonitor/internal/usageevent"
)

// 确保 modernc 驱动被链接（注册 "sqlite" 驱动名，backupCopy 直连用）。
var _ = sqlitedrv.Driver{}

func main() {
	rows := flag.Int64("rows", 100000, "注入的 request_log 行数（规模：10000/100000/1000000）")
	dist := flag.String("dist", "uniform", "数据分布：uniform/recent/burst/highcache/multimodel/mixed")
	profile := flag.String("profile", "core", "测量计划：core/dists/loads/key/custom")
	load := flag.String("load", "quiet", "负载：quiet/collect/clients1/clients3/clients5/full")
	tag := flag.String("tag", "", "报告标签（默认 v106-<rows>-<dist>-<load>）")
	commit := flag.String("commit", "", "构建对应的 git commit（报告元数据）")
	version := flag.String("version", "v1.0.6", "版本标签（v1.0.5/v1.0.6）")
	out := flag.String("out", "", "JSON 报告输出路径（相对仓库根；空 = 不写）")
	dir := flag.String("dir", "", "隔离工作目录（默认 tmp\\v106-bench\\<tag>）")
	anchor := flag.String("anchor", "", "种子锚点时间 RFC3339（空 = now；固定后跨日复跑同数据集）")
	reuseDB := flag.Bool("reuse-db", false, "库已存在时跳过种子直接测量")
	pristine := flag.String("pristine", "", "预置种子库副本路径：存在则 VACUUM INTO 恢复到隔离库（不重新种子），"+
		"保证同数据集跨多次运行严格一致（负载写入不污染后续运行）")
	makePristine := flag.String("make-pristine", "", "确保隔离库已种子后 VACUUM INTO 该路径并退出（为同族多次运行制备 pristine 副本）")
	seedOnly := flag.Bool("seed-only", false, "只注入种子后退出")
	skipCleanup := flag.Bool("skip-cleanup", false, "跳过清理副本阶段")
	itersScale := flag.Float64("iters-scale", 1.0, "迭代次数全局缩放（<1 加速冒烟）")
	minWindow := flag.Float64("min-window", 0, "带载运行的最小负载窗口秒数：测量单元跑完后若负载时长不足则继续维持负载（SSE 心跳/写入压力/争用统计需要足够窗口）")
	flag.Parse()

	if *rows <= 0 {
		fmt.Fprintln(os.Stderr, "rows 必须为正整数")
		os.Exit(2)
	}
	if !validDist(*dist) {
		fmt.Fprintln(os.Stderr, "无效分布:", *dist)
		os.Exit(2)
	}
	if !validLoad(*load) {
		fmt.Fprintln(os.Stderr, "无效负载:", *load)
		os.Exit(2)
	}

	repoRoot := cdMustBeRepo()
	runTag := *tag
	if runTag == "" {
		runTag = fmt.Sprintf("v106-%d-%s-%s", *rows, *dist, *load)
	}
	workDir := *dir
	if workDir == "" {
		workDir = filepath.Join(repoRoot, "tmp", "v106-bench", runTag)
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "创建目录失败:", err)
		os.Exit(1)
	}
	dbPath := filepath.Join(workDir, "monitor.db")

	anchorTime := time.Now()
	if *anchor != "" {
		parsed, err := time.Parse(time.RFC3339, *anchor)
		if err != nil {
			fmt.Fprintln(os.Stderr, "anchor 解析失败:", err)
			os.Exit(2)
		}
		anchorTime = parsed
	}

	report := &reportType{
		Schema:    1,
		Version:   *version,
		Tag:       runTag,
		Commit:    *commit,
		Timestamp: time.Now().Format(time.RFC3339),
		GOOS:      runtime.GOOS,
		Arch:      runtime.GOARCH,
		Rows:      *rows,
		Dist:      *dist,
		Load:      *load,
		Profile:   *profile,
		DBPath:    dbPath,
		Anchor:    anchorTime.Format(time.RFC3339),
	}

	// ---- 种子 ----
	seeded := *reuseDB && fileExists(dbPath)
	usePristine := *pristine != "" && fileExists(*pristine)
	// make-pristine 的种子判定必须在 openDBMust 之前：Open 会立即创建空库
	// 文件，先开再查会把「空 schema 库」误判为「已有数据」。无 -reuse-db
	// 时一律重新种子（确定性）；有 -reuse-db 且库存在时直接复用。
	needSeedForPristine := *makePristine != "" && (!*reuseDB || !fileExists(dbPath))
	if !seeded && !usePristine {
		for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
			_ = os.Remove(p)
		}
	}
	// pristine 恢复必须在 openDBMust 之前：backupCopy 会删除并重建 dbPath，
	// 先开连接再删文件会让旧连接指向已删除的 inode。
	if usePristine && !seeded {
		method, err := backupCopy(*pristine, dbPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "pristine 恢复失败:", err)
			os.Exit(1)
		}
		report.Pristine = *pristine
		report.PristineMethod = method
		fmt.Println("pristine: restored from", *pristine, "via", method)
	}
	db := openDBMust(dbPath)
	defer db.Close()
	if *makePristine != "" {
		if needSeedForPristine {
			fmt.Fprintln(os.Stderr, "make-pristine: 隔离库不存在或为空，先种子")
			seedStart := time.Now()
			if err := seedAll(db, *rows, *dist, anchorTime); err != nil {
				fmt.Fprintln(os.Stderr, "种子注入失败:", err)
				os.Exit(1)
			}
			fmt.Printf("seed: %d rows dist=%s in %.1fs\n", *rows, *dist, float64(time.Since(seedStart).Milliseconds())/1000)
		}
		method, err := backupCopy(dbPath, *makePristine)
		if err != nil {
			fmt.Fprintln(os.Stderr, "make-pristine 失败:", err)
			os.Exit(1)
		}
		fmt.Println("make-pristine:", *makePristine, "via", method)
		return
	}
	if !seeded && !usePristine {
		seedStart := time.Now()
		if err := seedAll(db, *rows, *dist, anchorTime); err != nil {
			fmt.Fprintln(os.Stderr, "种子注入失败:", err)
			os.Exit(1)
		}
		report.SeedMs = float64(time.Since(seedStart).Milliseconds())
		fmt.Printf("seed: %d rows dist=%s in %.1fs (db %.1f MB)\n", *rows, *dist, report.SeedMs/1000, report.DBSizeMB)
		if *seedOnly {
			fmt.Println("seed-only: done")
			return
		}
	} else if seeded {
		fmt.Println("seed: reusing existing db")
	}
	if fi, err := os.Stat(dbPath); err == nil {
		report.DBSizeMB = float64(fi.Size()) / (1024 * 1024)
	}

	// ---- server 接线（镜像 app.go 生产形态） ----
	stack := newStackMust(workDir, db, *rows)
	defer stack.shutdown()
	client := &http.Client{Timeout: 600 * time.Second}

	fmt.Printf("== bench: version=%s rows=%d dist=%s load=%s profile=%s ==\n",
		*version, *rows, *dist, *load, *profile)

	// ---- 负载发生器 ----
	var lc *loadCtl
	if *load != "quiet" {
		lc = startLoad(stack, *load, anchorTime)
		defer lc.stop()
	}

	// ---- 测量矩阵 ----
	cells := planCells(*profile, *load, *rows, *itersScale)
	if len(cells) == 0 {
		fmt.Fprintln(os.Stderr, "profile 未产生任何测量单元")
		os.Exit(2)
	}
	for i := range cells {
		_, r := measureCell(stack, client, cells[i])
		r.Scale = *rows
		r.DistName = *dist
		r.LoadName = *load
		report.Cells = append(report.Cells, r)
		printCell(r)
	}

	// ---- SSE 送达统计（先停负载再汇总：停机阶段的帧/重连也计入；
	// stop 幂等，defer 的二次 stop 为 no-op） ----
	if lc != nil {
		// 最小负载窗口：v1.0.6 单元跑得极快，窗口可能不足一个心跳周期
		// （15s），SSE 送达/采集写入延迟统计意义不足。
		if *minWindow > 0 {
			if remain := time.Duration(*minWindow*float64(time.Second)) - time.Since(lc.startAt); remain > 0 {
				fmt.Printf("min-window: 维持负载 %s 以补足统计窗口\n", remain.Round(time.Second))
				time.Sleep(remain)
			}
		}
		lc.stop()
		report.SSE = lc.sseSummary()
		report.WriteThroughput = lc.writeSummary()
	}

	// ---- 清理副本阶段（backup 副本 + 第二 server，不消耗主数据集） ----
	if !*skipCleanup {
		fmt.Println("== cleanup phase (db copy) ==")
		rep := measureCleanupCopy(workDir, dbPath, client)
		report.Cleanup = rep
	}

	// ---- 汇总 ----
	var errCells int
	for _, c := range report.Cells {
		errCells += c.Errs
	}
	report.ErrCells = errCells
	report.Pass = errCells == 0
	report.TS = time.Now().Format(time.RFC3339)

	if *out != "" {
		outPath := *out
		if !filepath.IsAbs(outPath) {
			outPath = filepath.Join(repoRoot, outPath)
		}
		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err == nil {
			data, _ := json.MarshalIndent(report, "", " ")
			_ = os.WriteFile(outPath, data, 0o644)
			fmt.Println("report written:", outPath)
		}
	}
}

// ---------------------------------------------------------------------------
// 栈接线
// ---------------------------------------------------------------------------

type stack struct {
	base     string
	db       *storage.DB
	srv      *server.Server
	hub      *collector.CollectorHub
	sse      *server.SSEHub
	notifier *usageevent.Notifier
	cancel   context.CancelFunc
	dir      string
}

func newStackMust(workDir string, db *storage.DB, rows int64) *stack {
	store := config.NewStore(workDir)
	if _, err := store.Load(); err != nil {
		fmt.Fprintln(os.Stderr, "加载配置失败:", err)
		os.Exit(1)
	}
	notifier := usageevent.NewNotifier()
	hub := collector.NewCollectorHub(&fakeCollector{})
	slowlog := api.NewSlowLogRecorder()
	sse := server.NewSSEHub(
		func() (int, int) { return 1000, 1000 },
		func() bool { return false },
		func() any { return hub.Snapshot() },
	)
	notifier.SetListener(sse)
	hub.AddListener(sse)
	sse.SetUsageRevisionProvider(notifier.CurrentRevision)
	ctx, cancelHub := context.WithCancel(context.Background())
	hub.Start(ctx, func() (int, int) { return 1000, 1000 })

	staticDir := filepath.Join(workDir, "static")
	_ = os.MkdirAll(staticDir, 0o755)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, "监听失败:", err)
		os.Exit(1)
	}
	srv, err := server.New(server.Options{
		Listener: lis,
		StaticFS: os.DirFS(staticDir),
		API: api.Deps{
			Cfg: store, DB: db, RealDB: db, Hub: hub,
			SSE: sse, UsageNotifier: notifier, SlowLog: slowlog,
		},
		SSE:     sse,
		SlowLog: func() any { return slowlog.Entries() },
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "创建 HTTP 服务失败:", err)
		os.Exit(1)
	}
	go func() { _ = srv.ListenAndServe() }()
	return &stack{
		base: "http://" + srv.CurrentAddr(), db: db, srv: srv,
		hub: hub, sse: sse, notifier: notifier, cancel: cancelHub, dir: workDir,
	}
}

// sseStats 透传 SSEHub 连接统计（clients/connections_total/dropped_frames）。
func (s *stack) sseStats() server.SSEStats { return s.sse.Stats() }

func (s *stack) shutdown() {
	s.cancel()
	c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = s.srv.Shutdown(c)
}

func openDBMust(path string) *storage.DB {
	db, err := storage.Open(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "打开数据库失败:", err)
		os.Exit(1)
	}
	return db
}

// backupCopy 用 SQLite 一致的快照复制把 src 复制到 dst（禁止裸文件复制忽略 WAL）。
// 首选 VACUUM INTO（SQL 级一致快照，含 WAL 内容；独立 modernc 连接，不经
// storage.DB 的计数包装）；驱动不支持时回退「静默三文件复制」（调用方保证
// 无并发写）。返回实际使用的方法。
func backupCopy(src, dst string) (string, error) {
	raw, err := sql.Open("sqlite", src)
	if err != nil {
		return "", err
	}
	defer raw.Close()
	// VACUUM INTO 需要绝对/可解析路径；先 checkpoint 缩小 WAL 干扰。
	_, err = raw.ExecContext(context.Background(), "PRAGMA wal_checkpoint(TRUNCATE)")
	if err != nil {
		return "", fmt.Errorf("checkpoint: %w", err)
	}
	_ = os.Remove(dst)
	_, err = raw.ExecContext(context.Background(), "VACUUM INTO '"+filepath.ToSlash(dst)+"'")
	if err == nil {
		if fileExists(dst) {
			return "vacuum-into", nil
		}
	}
	// 回退：三文件复制（src 此刻已 checkpoint，且调用方静默）。
	for _, suffix := range []string{"", "-wal", "-shm"} {
		data, rerr := os.ReadFile(src + suffix)
		if rerr != nil {
			if suffix == "" {
				return "", fmt.Errorf("vacuum-into 失败(%v)且复制失败: %w", err, rerr)
			}
			continue
		}
		if werr := os.WriteFile(dst+suffix, data, 0o644); werr != nil {
			return "", werr
		}
	}
	return "file-copy-quiesced", nil
}

// ---------------------------------------------------------------------------
// 假采集器（HTTP/DB 路径测量用）
// ---------------------------------------------------------------------------

type fakeCollector struct{}

func (fakeCollector) Name() string                      { return "v106-fake" }
func (fakeCollector) Start(context.Context)             {}
func (fakeCollector) Stop()                             {}
func (fakeCollector) SetIntervals(collector.Intervals)  {}
func (fakeCollector) Tick(time.Time) []collector.Event  { return nil }
func (fakeCollector) Snapshot() collector.Snapshot      { return collector.Snapshot{} }
func (fakeCollector) EngineStatus() model.EngineStatus  { return model.EngineStatus{} }
func (fakeCollector) RequestList() []model.RequestInfo  { return nil }
func (fakeCollector) SystemStatus() *model.SystemStatus { return nil }
func (fakeCollector) LiveState() model.LiveState        { return model.LiveState{} }
func (fakeCollector) Today() model.TodayStats           { return model.TodayStats{} }
func (fakeCollector) ThroughputWindow(time.Duration) []model.ThroughputPoint {
	return nil
}
func (fakeCollector) SystemHistory(string, time.Duration, int) []model.HistPoint {
	return nil
}

// ---------------------------------------------------------------------------
// 杂项
// ---------------------------------------------------------------------------

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func validDist(d string) bool {
	switch d {
	case "uniform", "recent", "burst", "highcache", "multimodel", "mixed":
		return true
	}
	return false
}

func validLoad(l string) bool {
	switch l {
	case "quiet", "collect", "clients1", "clients3", "clients5", "full":
		return true
	}
	return false
}

// cdMustBeRepo 从工作目录向上找 go.mod 推断仓库根。
func cdMustBeRepo() string {
	cwd, err := os.Getwd()
	if err != nil {
		return "."
	}
	dir := cwd
	for i := 0; i < 6; i++ {
		if fileExists(filepath.Join(dir, "go.mod")) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return cwd
}
