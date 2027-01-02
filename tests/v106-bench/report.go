// report.go — v106-bench JSON 报告类型（schema 1）。
package main

// reportType 是 JSON 报告根结构（schema 1：v1.0.6 契约 §6 基准 harness）。
type reportType struct {
	Schema          int             `json:"schema"`
	Version         string          `json:"version"`
	Tag             string          `json:"tag"`
	Commit          string          `json:"commit,omitempty"`
	Timestamp       string          `json:"timestamp"`
	TS              string          `json:"ts"`
	GOOS            string          `json:"goos"`
	Arch            string          `json:"arch"`
	Rows            int64           `json:"rows"`
	Dist            string          `json:"dist"`
	Load            string          `json:"load"`
	Profile         string          `json:"profile"`
	DBPath          string          `json:"db_path"`
	DBSizeMB        float64         `json:"db_size_mb"`
	SeedMs          float64         `json:"seed_ms"`
	Anchor          string          `json:"anchor"`
	Pristine        string          `json:"pristine,omitempty"`
	PristineMethod  string          `json:"pristine_method,omitempty"`
	Cells           []cellReport    `json:"cells"`
	SSE             *sseSummaryType `json:"sse,omitempty"`
	WriteThroughput *writeSummary   `json:"write_throughput,omitempty"`
	Cleanup         *cleanupReport  `json:"cleanup,omitempty"`
	ErrCells        int             `json:"err_cells"`
	Pass            bool            `json:"pass"`
}

// cellReport 是单个「端点×范围×负载」测量单元的结果。
// 冷启动段（cold_*）与预热段（warm_*）分报；warm 为主指标。
// qPerOp/dbWait* 在带载下包含背景 goroutine 的贡献（全局口径，仅 quiet 精确）。
type cellReport struct {
	Name          string    `json:"name"`
	URL           string    `json:"url"`
	Scale         int64     `json:"scale"`
	DistName      string    `json:"dist"`
	LoadName      string    `json:"load"`
	Iters         int       `json:"iters"`
	ColdFirstMs   float64   `json:"cold_first_ms"` // 进程冷启动首请求（1 次）
	ColdIters     int       `json:"cold_iters"`
	ColdP50Ms     float64   `json:"cold_p50_ms"`
	ColdP95Ms     float64   `json:"cold_p95_ms"`
	ColdMaxMs     float64   `json:"cold_max_ms"`
	WarmIters     int       `json:"warm_iters"`
	P50Ms         float64   `json:"p50_ms"`
	P95Ms         float64   `json:"p95_ms"`
	P99Ms         float64   `json:"p99_ms"`
	MaxMs         float64   `json:"max_ms"`
	AllMs         []float64 `json:"all_ms,omitempty"` // 全样本（带载尾部分析用）
	AllocsPerOpKB float64   `json:"allocs_per_op_kb"`
	QPerOp        float64   `json:"q_per_op"`
	DBWaitMsPerOp float64   `json:"db_wait_ms_per_op"` // 窗口内池等待全局差值/op
	DBConnMax     int       `json:"db_conn_max"`
	DBInUse       int       `json:"db_in_use"`
	CPUMsPerOp    float64   `json:"cpu_ms_per_op"`
	HeapAllocKB   float64   `json:"heap_alloc_kb"`
	Errs          int       `json:"errs"`
	LastErr       string    `json:"last_err,omitempty"`
}

type sseSummaryType struct {
	Clients        int     `json:"clients"`
	FramesTotal    int64   `json:"frames_total"`
	FramesPerSec   float64 `json:"frames_per_sec"`
	Reconnects     int64   `json:"reconnects"`
	DroppedFrames  int64   `json:"dropped_frames"`
	ConnectionsAll int64   `json:"connections_total"`
	WindowSec      float64 `json:"window_sec"`
}

type writeSummary struct {
	ChannelACommits    int64   `json:"channela_commits"`
	ChannelAWriteP50Ms float64 `json:"channela_write_p50_ms"`
	ChannelAWriteMaxMs float64 `json:"channela_write_max_ms"`
	RequestUpserts     int64   `json:"request_upserts"`
	RequestUpserTP50Ms float64 `json:"request_upsert_p50_ms"`
	RequestUpsertMaxMs float64 `json:"request_upsert_max_ms"`
	NotifyCalls        int64   `json:"notify_calls"`
	WindowSec          float64 `json:"window_sec"`
}

type cleanupReport struct {
	BackupMethod string  `json:"backup_method"`
	PreviewMs    float64 `json:"preview_ms"`
	ExecuteMs    float64 `json:"execute_ms"`
	Resp         string  `json:"resp,omitempty"`
}
