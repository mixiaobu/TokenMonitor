// v102_server_today_test.go — server_today（v1.0.2 契约 §4）端点测试。
// server_today = 主机本地时区 YYYY-MM-DD，统计日唯一权威；与 server_time
// 取自同一个 time.Now()。全部 t.TempDir() 临时库。
package api

import (
	"encoding/json"
	"net/http"
	"regexp"
	"testing"
	"time"
)

const serverTodayLayout = "2006-01-02"

var datePattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

type healthPayload struct {
	Status      string `json:"status"`
	ServerTime  int64  `json:"server_time"`
	ServerToday string `json:"server_today"`
}

func getHealth(t *testing.T, env *testEnv) healthPayload {
	t.Helper()
	w := env.do(t, http.MethodGet, "/api/v1/health", "127.0.0.1:1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("health → %d: %s", w.Code, w.Body.String())
	}
	var p healthPayload
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		t.Fatalf("解析 health: %v", err)
	}
	return p
}

// TestHealthServerTodayFormatAndHostTimezone 验证 server_today：
//   - 存在且为 YYYY-MM-DD 格式；
//   - 与 time.Now().Format("2006-01-02")（主机本地时区）一致——请求前后
//     各取一次本地日期作 bracket，容忍恰好跨午夜的极端情形；
//   - 主机时区语义：当本地日期与 UTC 日期不同（如 UTC+8 的 00:00–08:00）
//     时，server_today 必须取本地日期而非 UTC 日期。
func TestHealthServerTodayFormatAndHostTimezone(t *testing.T) {
	env := newTestEnv(t)
	before := time.Now().Format(serverTodayLayout)
	p := getHealth(t, env)
	after := time.Now().Format(serverTodayLayout)

	if !datePattern.MatchString(p.ServerToday) {
		t.Fatalf("server_today 格式错误: %q", p.ServerToday)
	}
	if p.ServerToday != before && p.ServerToday != after {
		t.Errorf("server_today = %q, 期望主机本地日期 %q（bracket [%q,%q]）",
			p.ServerToday, before, before, after)
	}
	// server_time 与 server_today 同源：server_time 按主机本地时区渲染
	// 必须等于 server_today（同一 now 的两个视图，永不矛盾）。
	if got := time.UnixMilli(p.ServerTime).In(time.Local).Format(serverTodayLayout); got != p.ServerToday {
		t.Errorf("server_time 本地渲染 %q != server_today %q（二者必须同源）", got, p.ServerToday)
	}
	// 时区语义：若实现误用 UTC 日期，在本地/UTC 日期分歧窗口（如 UTC+8 的
	// 00:00–08:00）内 server_today 会落在 bracket 之外，被上面的等值检查捕获；
	// 此处仅在分歧窗口内输出诊断信息。
	utcToday := time.Now().UTC().Format(serverTodayLayout)
	if before != utcToday {
		t.Logf("本地/UTC 日期分歧窗口: local=%s utc=%s server_today=%s", before, utcToday, p.ServerToday)
	}
}

// TestServerTodayIsStatsDayAuthority 验证「统计日唯一权威」跨端点一致：
// health.server_today == usage/summary?range=today 的 from/to ==
// usage/hourly 缺省 date。前后两次 health 作 bracket，容忍跨午夜。
func TestServerTodayIsStatsDayAuthority(t *testing.T) {
	env := newTestEnv(t)
	h1 := getHealth(t, env)

	w := env.do(t, http.MethodGet, "/api/v1/usage/summary?range=today", "127.0.0.1:1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("summary → %d", w.Code)
	}
	var sum struct {
		Summary struct {
			From string `json:"from"`
			To   string `json:"to"`
		} `json:"summary"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &sum); err != nil {
		t.Fatalf("解析 summary: %v", err)
	}
	if sum.Summary.From != sum.Summary.To {
		t.Errorf("range=today 的 from/to 应相同: %q/%q", sum.Summary.From, sum.Summary.To)
	}

	w = env.do(t, http.MethodGet, "/api/v1/usage/hourly", "127.0.0.1:1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("hourly → %d", w.Code)
	}
	var hourly struct {
		Date string `json:"date"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &hourly); err != nil {
		t.Fatalf("解析 hourly: %v", err)
	}

	h2 := getHealth(t, env)
	valid := func(d string) bool { return d == h1.ServerToday || d == h2.ServerToday }
	if !valid(sum.Summary.From) {
		t.Errorf("summary.from = %q, 不在 health.server_today bracket [%q,%q] 内",
			sum.Summary.From, h1.ServerToday, h2.ServerToday)
	}
	if !valid(hourly.Date) {
		t.Errorf("hourly 缺省 date = %q, 不在 health.server_today bracket [%q,%q] 内",
			hourly.Date, h1.ServerToday, h2.ServerToday)
	}
}
