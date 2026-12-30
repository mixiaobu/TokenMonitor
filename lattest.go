//go:build ignore

// lattest.go — 契约 §八 接口延迟实测:P50/P95/最大,单/三/五客户端。
// 对每个端点以 K 个并发 worker、每 worker M 次顺序请求采样,汇总分位数。
// 用法: go run lattest.go [baseURL]
package main

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"sync"
	"time"
)

func pct(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	i := int(math.Ceil(p*float64(len(sorted)))) - 1
	if i < 0 {
		i = 0
	}
	if i >= len(sorted) {
		i = len(sorted) - 1
	}
	return sorted[i]
}

func main() {
	base := "http://127.0.0.1:9191"
	eps := []string{
		"/api/v1/overview",
		"/api/v1/engine/status",
		"/api/v1/usage/summary?range=today",
		"/api/v1/usage/daily",
		"/api/v1/settings",
		"/api/v1/settings/network",
	}
	client := &http.Client{Timeout: 15 * time.Second}

	// 预热(消除冷启动一次性偏差;netcache/连接池就绪)。
	for _, ep := range eps {
		resp, err := client.Get(base + ep)
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}
	time.Sleep(300 * time.Millisecond)

	const M = 8 // 每 worker 请求数
	fmt.Printf("%-38s %3s %5s %10s %8s %8s %8s\n", "endpoint", "K", "n", "total_ms", "P50", "P95", "MAX")
	for _, ep := range eps {
		for _, K := range []int{1, 3, 5} {
			var mu sync.Mutex
			var lats []float64
			var wg sync.WaitGroup
			statusOK := 0
			start := time.Now()
			for w := 0; w < K; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					local := make([]float64, 0, M)
					okc := 0
					for i := 0; i < M; i++ {
						t0 := time.Now()
						resp, err := client.Get(base + ep)
						if err == nil {
							io.Copy(io.Discard, resp.Body)
							resp.Body.Close()
							if resp.StatusCode == 200 {
								okc++
							}
						}
						local = append(local, float64(time.Since(t0).Microseconds())/1000.0)
					}
					mu.Lock()
					lats = append(lats, local...)
					statusOK += okc
					mu.Unlock()
				}()
			}
			wg.Wait()
			total := time.Since(start)
			sort.Float64s(lats)
			fmt.Printf("%-38s %3d %5d %10.0f %8.1f %8.1f %8.1f  (200:%d/%d)\n",
				ep, K, len(lats), float64(total.Microseconds())/1000,
				pct(lats, 0.50), pct(lats, 0.95), lats[len(lats)-1], statusOK, len(lats))
		}
	}
}
