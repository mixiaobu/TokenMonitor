// load.go — 负载发生器（契约 §6「负载」维度）：
//
//	collect  持续采集：通道A增量 + 通道B明细 + usage_updated 事件
//	clientsN N 条 SSE 客户端 + N 路 HTTP 轮询（overview/summary7d/trend30d/daily 轮换）
//	full     采集 + 3 SSE + 3 HTTP + 清理副本 server 每 60s 一次 CleanupUsage
//
// SSE 送达：帧计数/重连数/首帧延迟；采集写入：通道A/通道B 写延迟分位数。
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"tokenmonitor/internal/api"
	"tokenmonitor/internal/storage"
)

type loadCtl struct {
	done     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
	stack    *stack
	startAt  time.Time

	// 采集写入
	writerCommits atomic.Int64
	chanALats     safeLatencyList
	reqUpsertLats safeLatencyList
	notifyCalls   atomic.Int64

	// SSE
	sseFrames    [8]atomic.Int64
	sseReconnect [8]atomic.Int64
	sseFirstMs   [8]atomic.Int64
	sseCount     atomic.Int64

	// HTTP 客户端
	httpOK   atomic.Int64
	httpErr  atomic.Int64
	httpLats safeLatencyList

	// 清理副本（full 负载）
	cleanupLats safeLatencyList
	stopCleanup func()
}

type safeLatencyList struct {
	mu   sync.Mutex
	lats []float64
}

func (l *safeLatencyList) add(ms float64) {
	l.mu.Lock()
	l.lats = append(l.lats, ms)
	l.mu.Unlock()
}

func (l *safeLatencyList) summary() (p50, max float64, n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n = len(l.lats)
	if n == 0 {
		return 0, 0, 0
	}
	s := append([]float64(nil), l.lats...)
	sort.Float64s(s)
	rank := int(0.5 * float64(n))
	if rank < 1 {
		rank = 1
	}
	return s[rank-1], s[n-1], n
}

func startLoad(stack *stack, loadName string, anchor time.Time) *loadCtl {
	l := &loadCtl{done: make(chan struct{}), stack: stack, startAt: time.Now()}
	todayStr := anchor.Format("2006-01-02")
	instance := "v106-bench-load"

	// ---- 持续采集写入 ----
	if loadName == "collect" || loadName == "full" {
		l.wg.Add(1)
		go l.runWriter(instance, todayStr)
	}

	// ---- SSE + HTTP 客户端 ----
	sseN, httpN := 0, 0
	switch loadName {
	case "clients1":
		sseN, httpN = 1, 1
	case "clients3":
		sseN, httpN = 3, 3
	case "clients5":
		sseN, httpN = 5, 5
	case "full":
		sseN, httpN = 3, 3
	}
	for i := 0; i < sseN; i++ {
		l.wg.Add(1)
		go func(idx int) {
			l.sseCount.Add(1)
			l.runSSE(idx)
		}(i)
	}
	if httpN > 0 {
		l.wg.Add(httpN)
		for i := 0; i < httpN; i++ {
			go func(idx int) {
				l.runHTTP(idx)
			}(i)
		}
	}

	// ---- 清理副本 server（full：清理与采集/查询并发） ----
	if loadName == "full" {
		l.wg.Add(1)
		go l.runCleanupServer()
	}
	return l
}

// runWriter 采集写入循环：500ms 通道A增量 + usage_updated；1s 通道B明细。
func (l *loadCtl) runWriter(instance, todayStr string) {
	defer l.wg.Done()
	db := l.stack.db
	totals := storage.ChannelATotals{Requests: 5000, Prompt: 20_000_000, Cached: 6_000_000, Written: 4_500_000, PromptMS: 2_500_000, DecodeMS: 4_000_000}
	reqIdx := int64(0)
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-l.done:
			return
		case <-tick.C:
		}
		totals.Requests += 3
		totals.Prompt += 30_000
		totals.Cached += 9_000
		totals.Written += 7_500
		totals.PromptMS += 4_000
		totals.DecodeMS += 6_000
		t0 := time.Now()
		if _, err := db.ApplyChannelADelta(storage.ChannelASample{
			InstanceID: instance, At: time.Now().UnixMilli(), Totals: totals,
		}); err == nil {
			l.writerCommits.Add(1)
			l.chanALats.add(float64(time.Since(t0).Microseconds()) / 1000.0)
		}
		l.notifyCalls.Add(1)
		l.stack.notifier.NotifyUsageUpdated(api.UsageUpdateFields{
			AffectedDates:         []string{todayStr},
			ChangedBuckets:        []api.UsageBucketKey{},
			RequestHistoryChanged: reqIdx%2 == 0,
			AggregatesChanged:     true,
		})
		if reqIdx%2 == 0 {
			nowMS := time.Now().UnixMilli()
			t1 := time.Now()
			_, _ = db.UpsertRequestLog([]storage.RequestLogRow{{
				ID:               fmt.Sprintf("v106load-%d-%06d", l.startAt.UnixMilli()%1000000, reqIdx),
				EngineInstanceID: instance,
				Model:            "load-model",
				StartedAt:        nowMS - 3000,
				Status:           "completed",
				InputTokens:      1200,
				OutputTokens:     300,
				CachedTokens:     200,
				TotalTokens:      1500,
				DurationMs:       3000,
			}})
			l.reqUpsertLats.add(float64(time.Since(t1).Microseconds()) / 1000.0)
		}
		reqIdx++
	}
}

// runSSE 订阅 /api/v1/events 并统计帧送达；断开自动重连（计数）。
func (l *loadCtl) runSSE(idx int) {
	defer l.wg.Done()
	client := &http.Client{Timeout: 0}
	url := l.stack.base + "/api/v1/events"
	reqCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// stop → cancel：解锁 streamSSE 在途 Read，避免最长一个心跳周期（15s）
	// 的停机挂起。该监视 goroutine 不入 wg（cancel 后自行退出）。
	go func() {
		select {
		case <-l.done:
			cancel()
		case <-reqCtx.Done():
		}
	}()
	for {
		select {
		case <-l.done:
			return
		default:
		}
		err := streamSSE(client, url, reqCtx, l.done, &l.sseFrames[idx], &l.sseFirstMs[idx])
		if errors.Is(err, context.Canceled) {
			return // 停机取消，不是重连
		}
		if err == nil {
			l.sseReconnect[idx].Add(1)
		}
		select {
		case <-l.done:
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// streamSSE 订阅 SSE 流；帧数/首字节延迟增量写入 counters（流存续期间实时
// 可见，不必等流结束）。返回 error（context.Canceled = 停机取消）。
func streamSSE(client *http.Client, url string, reqCtx context.Context, done chan struct{}, framesOut *atomic.Int64, firstMsOut *atomic.Int64) error {
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req = req.WithContext(reqCtx)
	req.Header.Set("Accept", "text/event-stream")
	t0 := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sse: client.Do 失败: %v\n", err)
		return err
	}
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "sse: 非 200 响应: %d\n", resp.StatusCode)
	}
	defer resp.Body.Close()
	buf := make([]byte, 8*1024)
	dataBuf := make([]byte, 0, 64*1024)
	for {
		select {
		case <-done:
			return nil
		default:
		}
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			dataBuf = append(dataBuf, buf[:n]...)
			for {
				i := indexDoubleNewline(dataBuf)
				if i < 0 {
					break
				}
				if framesOut.Add(1) == 1 && firstMsOut.Load() == 0 {
					// 首帧延迟：订阅开始 → 第一帧完整到达。
					firstMsOut.Store(int64(time.Since(t0).Microseconds()))
				}
				dataBuf = dataBuf[i+2:]
			}
			if len(dataBuf) > 256*1024 {
				dataBuf = dataBuf[len(dataBuf)-64*1024:]
			}
		}
		if rerr != nil {
			if rerr == io.EOF || strings.Contains(rerr.Error(), "use of closed") {
				return nil
			}
			return rerr
		}
	}
}

func indexDoubleNewline(b []byte) int {
	for i := 0; i+1 < len(b); i++ {
		if b[i] == '\n' && b[i+1] == '\n' {
			return i
		}
	}
	return -1
}

// runHTTP 多路并发读：overview / summary7d / trend30d / daily 轮换，300ms 间隔。
func (l *loadCtl) runHTTP(idx int) {
	defer l.wg.Done()
	client := &http.Client{Timeout: 60 * time.Second}
	urls := []string{
		l.stack.base + "/api/v1/overview",
		l.stack.base + "/api/v1/usage/summary?range=7d",
		l.stack.base + "/api/v1/usage/trend?range=30d",
		l.stack.base + "/api/v1/usage/daily?page_size=14",
	}
	n := idx
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-l.done:
			return
		case <-tick.C:
		}
		url := urls[n%len(urls)]
		n++
		t0 := time.Now()
		err := doGet(client, url)
		l.httpLats.add(float64(time.Since(t0).Microseconds()) / 1000.0)
		if err != nil {
			l.httpErr.Add(1)
		} else {
			l.httpOK.Add(1)
		}
	}
}

// runCleanupServer 清理副本：VACUUM INTO 一致快照 + 独立 server，60s 一次
// CleanupUsage（与主库采集/查询并发，测清理锁争用而不消耗主数据集）。
func (l *loadCtl) runCleanupServer() {
	defer l.wg.Done()
	copyPath := filepath.Join(l.stack.dir, "cleanup-copy.db")
	method, err := backupCopy(l.stack.db.Path(), copyPath)
	if err != nil {
		fmt.Println("cleanup-copy: 备份失败:", err)
		return
	}
	copyDB := openDBMust(copyPath)
	defer copyDB.Close()
	cs := newStackMust(filepath.Join(l.stack.dir, "cleanup-srv"), copyDB, 0)
	defer cs.shutdown()
	fmt.Printf("cleanup-copy: method=%s base=%s\n", method, cs.base)

	client := &http.Client{Timeout: 300 * time.Second}
	tick := time.NewTicker(60 * time.Second)
	defer tick.Stop()
	// 首次清理立即执行（不等 60s）。
	l.doCleanup(client, cs)
	for {
		select {
		case <-l.done:
			return
		case <-tick.C:
			l.doCleanup(client, cs)
		}
	}
}

func (l *loadCtl) doCleanup(client *http.Client, cs *stack) {
	req, _ := http.NewRequest(http.MethodPost, cs.base+"/api/v1/usage/cleanup", strings.NewReader(`{"type":"all","scope":"all"}`))
	req.Header.Set("Content-Type", "application/json")
	t0 := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		l.cleanupLats.add(float64(time.Since(t0).Microseconds()) / 1000.0)
		return
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	l.cleanupLats.add(float64(time.Since(t0).Microseconds()) / 1000.0)
	_ = body
}

func (l *loadCtl) stop() {
	l.stopOnce.Do(func() {
		close(l.done)
		if l.stopCleanup != nil {
			l.stopCleanup()
		}
		l.wg.Wait()
	})
}

func (l *loadCtl) sseSummary() *sseSummaryType {
	s := l.stack.sseStats()
	var frames int64
	var reconnects int64
	for i := range l.sseFrames {
		frames += l.sseFrames[i].Load()
		reconnects += l.sseReconnect[i].Load()
	}
	window := time.Since(l.startAt).Seconds()
	fps := 0.0
	if window > 0 {
		fps = float64(frames) / window
	}
	return &sseSummaryType{
		Clients:        int(l.sseCount.Load()),
		FramesTotal:    frames,
		FramesPerSec:   fps,
		Reconnects:     reconnects,
		DroppedFrames:  int64(s.DroppedFrames),
		ConnectionsAll: int64(s.ConnectionsTotal),
		WindowSec:      window,
	}
}

func (l *loadCtl) writeSummary() *writeSummary {
	aP50, aMax, _ := l.chanALats.summary()
	rP50, rMax, _ := l.reqUpsertLats.summary()
	return &writeSummary{
		ChannelACommits:    l.writerCommits.Load(),
		ChannelAWriteP50Ms: aP50,
		ChannelAWriteMaxMs: aMax,
		RequestUpserts:     l.notifyCalls.Load() / 2,
		RequestUpserTP50Ms: rP50,
		RequestUpsertMaxMs: rMax,
		NotifyCalls:        l.notifyCalls.Load(),
		WindowSec:          time.Since(l.startAt).Seconds(),
	}
}

// ---------------------------------------------------------------------------
// 清理副本阶段（主矩阵跑完后；独立备份副本 + 第二 server，不消耗主数据集）
// ---------------------------------------------------------------------------

func measureCleanupCopy(workDir, dbPath string, client *http.Client) *cleanupReport {
	copyPath := filepath.Join(workDir, "cleanup-main.db")
	method, err := backupCopy(dbPath, copyPath)
	if err != nil {
		fmt.Println("cleanup-main: 备份失败:", err)
		return &cleanupReport{BackupMethod: "failed", Resp: err.Error()}
	}
	copyDB := openDBMust(copyPath)
	defer copyDB.Close()
	cs := newStackMust(filepath.Join(workDir, "cleanup-main-srv"), copyDB, 0)
	defer cs.shutdown()

	rep := &cleanupReport{BackupMethod: method}
	t0 := time.Now()
	resp, err := client.Get(cs.base + "/api/v1/usage/cleanup/preview?type=all&scope=all")
	if err == nil {
		rep.PreviewMs = float64(time.Since(t0).Microseconds()) / 1000.0
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		rep.Resp = truncate(string(body), 400)
	}
	t0 = time.Now()
	req, _ := http.NewRequest(http.MethodPost, cs.base+"/api/v1/usage/cleanup", strings.NewReader(`{"type":"all","scope":"all"}`))
	req.Header.Set("Content-Type", "application/json")
	resp2, err := client.Do(req)
	if err == nil {
		rep.ExecuteMs = float64(time.Since(t0).Microseconds()) / 1000.0
		body, _ := io.ReadAll(io.LimitReader(resp2.Body, 4096))
		resp2.Body.Close()
		_ = body
	}
	return rep
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
