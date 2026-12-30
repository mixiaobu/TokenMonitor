package api

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"tokenmonitor/internal/config"
	"tokenmonitor/internal/model"
)

// PHASE3.5 §七/§八/§十 tests: new DTO fields, reconciliation null semantics,
// completeness vocabulary, settings latency decoupling, and the netCache /
// latencyProbe primitives.

// TestOverviewPhase35Fields checks the §九 marker support fields:
// usage_completeness + today_gaps (never null) + usage_started_at.
func TestOverviewPhase35Fields(t *testing.T) {
	env := newTestEnv(t)
	w := env.do(t, http.MethodGet, "/api/v1/overview", "127.0.0.1:1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("overview → %d (%s)", w.Code, w.Body.String())
	}
	m := keysOf(t, w.Body.Bytes())
	hasKeys(t, m, "usage_completeness", "today_gaps", "usage_started_at")
	comp, _ := m["usage_completeness"].(string)
	switch comp {
	case "complete", "partial", "estimated_time", "empty", "unknown":
	default:
		t.Errorf("usage_completeness = %q, want §二 vocabulary member", comp)
	}
	gaps, ok := m["today_gaps"].([]any)
	if !ok {
		t.Fatalf("today_gaps = %T, want array (never null)", m["today_gaps"])
	}
	if m["today_gaps"] == nil {
		t.Errorf("today_gaps = null, want []")
	}
	_ = gaps
	if started, _ := m["usage_started_at"].(float64); started <= 0 {
		t.Errorf("usage_started_at = %v, want > 0 (mock seeds history)", m["usage_started_at"])
	}
}

// TestOverviewMatchesSummary pins I1: overview.today must equal
// usage/summary?range=today — both go through buildSummary, so the values are
// equal by construction (PHASE3.5 §六: 单一事实源).
func TestOverviewMatchesSummary(t *testing.T) {
	env := newTestEnv(t)
	wOv := env.do(t, http.MethodGet, "/api/v1/overview", "127.0.0.1:1", "")
	var ov overviewResponse
	if err := json.Unmarshal(wOv.Body.Bytes(), &ov); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	wSum := env.do(t, http.MethodGet, "/api/v1/usage/summary?range=today", "127.0.0.1:1", "")
	var sum summaryResponse
	if err := json.Unmarshal(wSum.Body.Bytes(), &sum); err != nil {
		t.Fatalf("decode summary: %v", err)
	}
	if ov.Today.TotalTokens != sum.Summary.TotalTokens ||
		ov.Today.InputTokens != sum.Summary.InputTokens ||
		ov.Today.OutputTokens != sum.Summary.OutputTokens ||
		ov.Today.CachedTokens != sum.Summary.CachedTokens ||
		ov.Today.RequestCount != sum.Summary.RequestCount {
		t.Errorf("I1 violated: overview.today=%+v summary=%+v", ov.Today, sum.Summary)
	}
	if ov.UsageCompleteness != sum.Summary.Completeness {
		t.Errorf("overview.usage_completeness=%q != summary.completeness=%q",
			ov.UsageCompleteness, sum.Summary.Completeness)
	}
}

// TestSummaryChannelAPrefillAndCacheRate checks the §七 summary additions on
// the seeded mock DB: prefill_tokens is populated (derived input−cached) and
// cache_hit_rate = Σcached/Σinput over the SAME daily rows (integer-ratio
// semantics, §一 — not an average of daily rates).
func TestSummaryChannelAPrefillAndCacheRate(t *testing.T) {
	env := newTestEnv(t)
	now := time.Now()
	from := now.AddDate(0, 0, -6).Format("2006-01-02")
	to := now.Format("2006-01-02")

	w := env.do(t, http.MethodGet, "/api/v1/usage/summary?range=7d&from="+from+"&to="+to, "127.0.0.1:1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("summary → %d (%s)", w.Code, w.Body.String())
	}
	var sum summaryResponse
	if err := json.Unmarshal(w.Body.Bytes(), &sum); err != nil {
		t.Fatalf("decode: %v", err)
	}
	s := sum.Summary
	if s.PrefillTokens == nil {
		t.Fatalf("prefill_tokens = null, want populated (mock derives prefill=input−cached)")
	}
	// Expected ratio from the daily rows themselves (channel-A snapshot).
	paged, err := env.db.DailyPage(from, to, 1, 400, "date", "asc")
	if err != nil {
		t.Fatalf("DailyPage: %v", err)
	}
	var sumIn, sumCached int64
	for _, it := range paged.Items {
		sumIn += it.InputTokens
		sumCached += it.CachedTokens
		if it.PrefillTokens == nil {
			t.Errorf("daily row %s: prefill_tokens = null, want derived value", it.Date)
		} else if got, want := *it.PrefillTokens, it.InputTokens-it.CachedTokens; got != want {
			t.Errorf("daily row %s: prefill_tokens = %d, want %d (input−cached)", it.Date, got, want)
		}
	}
	if sumIn <= 0 {
		t.Fatalf("seeded window has no input tokens — test setup broken")
	}
	wantRate := float64(sumCached) / float64(sumIn)
	if s.CacheHitRate == nil {
		t.Fatalf("cache_hit_rate = null, want %f", wantRate)
	}
	if math.Abs(*s.CacheHitRate-wantRate) > 1e-9 {
		t.Errorf("cache_hit_rate = %f, want %f (Σcached/Σinput over daily rows)", *s.CacheHitRate, wantRate)
	}
	if s.TotalTokens != pagedTotal(paged.Items) {
		t.Errorf("total_tokens = %d, want daily-row sum %d", s.TotalTokens, pagedTotal(paged.Items))
	}
	// Fully seeded mock window → complete.
	if s.Completeness != "complete" {
		t.Errorf("completeness = %q, want complete (all 7 daily rows present, no gaps)", s.Completeness)
	}
}

func pagedTotal(items []model.DailyStat) int64 {
	var sum int64
	for _, it := range items {
		sum += it.TotalTokens
	}
	return sum
}

// TestUsageRequestsRecordedConfirmable checks §七:「已记录 N / 可确认 M」—
// recorded = channel-B window count (unfiltered), confirmable = channel-A
// confirmed requests for the SAME aligned window; null when channel A has no
// rows (never fabricate the denominator).
func TestUsageRequestsRecordedConfirmable(t *testing.T) {
	env := newTestEnv(t)
	now := time.Now()
	today := now.Format("2006-01-02")
	from := now.AddDate(0, 0, -6).Format("2006-01-02")

	t.Run("aligned window → both counts populated", func(t *testing.T) {
		w := env.do(t, http.MethodGet, "/api/v1/usage/requests?from="+from+"&to="+today+"&page_size=1", "127.0.0.1:1", "")
		if w.Code != http.StatusOK {
			t.Fatalf("requests → %d", w.Code)
		}
		var resp requestLogPageResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Recorded == nil {
			t.Fatalf("recorded = null, want window channel-B count")
		}
		if resp.Confirmable == nil {
			t.Fatalf("confirmable = null, want channel-A confirmed count (mock seeds daily rows)")
		}
		if *resp.Confirmable > *resp.Recorded {
			t.Errorf("confirmable (%d) > recorded (%d) — channel A cannot confirm more than stored details on seeded data",
				*resp.Confirmable, *resp.Recorded)
		}
		// Filters must NOT change the window-level counts.
		w2 := env.do(t, http.MethodGet, "/api/v1/usage/requests?from="+from+"&to="+today+"&status=completed&page_size=1", "127.0.0.1:1", "")
		var resp2 requestLogPageResponse
		if err := json.Unmarshal(w2.Body.Bytes(), &resp2); err != nil {
			t.Fatalf("decode filtered: %v", err)
		}
		if resp2.Recorded == nil || *resp2.Recorded != *resp.Recorded {
			t.Errorf("filtered recorded = %v, want same unfiltered window count %v", resp2.Recorded, resp.Recorded)
		}
	})

	t.Run("pre-monitoring window → confirmable null, recorded 0", func(t *testing.T) {
		w := env.do(t, http.MethodGet, "/api/v1/usage/requests?from=2020-01-01&to=2020-01-02", "127.0.0.1:1", "")
		if w.Code != http.StatusOK {
			t.Fatalf("requests → %d", w.Code)
		}
		var resp requestLogPageResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Recorded == nil || *resp.Recorded != 0 {
			t.Errorf("recorded = %v, want pointer to 0", resp.Recorded)
		}
		if resp.Confirmable != nil {
			t.Errorf("confirmable = %v, want null (no channel-A rows for 2020 window)", *resp.Confirmable)
		}
	})
}

// TestUsageStatusPhase35 checks §七 status additions: channel_a/channel_b
// blocks always present, completeness vocabulary, reconciliation for the
// monitored span (aligned seeded data → coverage ≈ 1.0, never fabricated).
func TestUsageStatusPhase35(t *testing.T) {
	env := newTestEnv(t)
	w := env.do(t, http.MethodGet, "/api/v1/usage/status", "127.0.0.1:1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status → %d (%s)", w.Code, w.Body.String())
	}
	m := keysOf(t, w.Body.Bytes())
	hasKeys(t, m, "channel_a", "channel_b", "completeness", "reconciliation")
	comp, _ := m["completeness"].(string)
	switch comp {
	case "complete", "partial", "estimated_time", "empty", "unknown":
	default:
		t.Errorf("completeness = %q, want §二 vocabulary member", comp)
	}
	rec, ok := m["reconciliation"].(map[string]any)
	if !ok {
		t.Fatalf("reconciliation = %T, want object (seeded mock has first_recorded_at)", m["reconciliation"])
	}
	hasKeys(t, rec, "aligned", "channel_a_requests", "channel_b_requests", "requests_coverage")
	aligned, _ := rec["aligned"].(bool)
	if !aligned {
		t.Errorf("aligned = false, want true (seeded mock covers every day of the span)")
	}
	if cov, ok := rec["requests_coverage"].(float64); !ok || math.Abs(cov-1.0) > 1e-9 {
		t.Errorf("requests_coverage = %v, want ≈1.0 (mock daily rows derive from the same request_log rows)", rec["requests_coverage"])
	}
	// channel blocks: struct values, always serialized.
	for _, k := range []string{"channel_a", "channel_b"} {
		blk, ok := m[k].(map[string]any)
		if !ok {
			t.Fatalf("%s = %T, want object", k, m[k])
		}
		if _, ok := blk["enabled"].(bool); !ok {
			t.Errorf("%s.enabled missing/non-bool: %v", k, blk["enabled"])
		}
	}
}

// TestSettingsNetworkEndpoint checks §八: GET /api/v1/settings/network serves
// the async NIC block; the first call may return fetched_at=0 (background
// refresh in flight) but must settle; ?refresh=1 forces a bounded synchronous
// wait.
func TestSettingsNetworkEndpoint(t *testing.T) {
	env := newTestEnv(t)
	w := env.do(t, http.MethodGet, "/api/v1/settings/network", "127.0.0.1:1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("settings/network → %d (%s)", w.Code, w.Body.String())
	}
	m := keysOf(t, w.Body.Bytes())
	hasKeys(t, m, "demo_mode", "network", "fetched_at", "refreshing", "net_latency")
	// net_latency key is always present (null until the first probe lands;
	// the test env has no ProbeURL → probe disabled → stays null).
	if v, exists := m["net_latency"]; !exists || v != nil {
		t.Errorf("net_latency = %v (exists=%v), want null (probe disabled in tests)", v, exists)
	}
	// The background refresh must settle within a couple of seconds.
	deadline := time.Now().Add(3 * time.Second)
	var fetched float64
	for time.Now().Before(deadline) {
		w2 := env.do(t, http.MethodGet, "/api/v1/settings/network", "127.0.0.1:1", "")
		m2 := keysOf(t, w2.Body.Bytes())
		fetched, _ = m2["fetched_at"].(float64)
		if fetched > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if fetched <= 0 {
		t.Errorf("fetched_at stayed 0 after 3s — background enumeration never completed")
	}
}

// TestSettingsLatencyDecoupling checks §八 on GET /api/v1/settings itself:
// ordinary config is served immediately with NIC fields overlaid from the
// cache (or the Load-time snapshot), net_latency present-or-absent by probe
// state, and the endpoint never blocks on OS enumeration (the test env's
// first GET must already carry interfaces — they came from Load, not a
// request-path enumeration).
func TestSettingsLatencyDecoupling(t *testing.T) {
	env := newTestEnv(t)
	w := env.do(t, http.MethodGet, "/api/v1/settings", "127.0.0.1:1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("settings → %d (%s)", w.Code, w.Body.String())
	}
	var resp settingsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	s := resp.Settings
	if len(s.Network.Interfaces) == 0 {
		t.Errorf("settings.network.interfaces empty — Load-time snapshot should provide them without request-path enumeration")
	}
	// Probe disabled (no ProbeURL) → net_latency nil → key omitted.
	raw := keysOf(t, w.Body.Bytes())["settings"].(map[string]any)
	netBlock := raw["network"].(map[string]any)
	if _, ok := netBlock["interfaces"]; !ok {
		t.Errorf("settings.network.interfaces key missing")
	}
	if _, ok := raw["net_latency"]; ok {
		t.Errorf("net_latency key present with probe disabled, want omitted (omitempty)")
	}
}

// TestSettingsPutSeedsNetCache checks that PUT /settings with a network patch
// seeds the NIC cache synchronously from ApplyPatch's fresh enumeration (no
// second enumeration, no stale overwrite): the very next GET
// /settings/network already reports fetched_at>0 and the patched port.
func TestSettingsPutSeedsNetCache(t *testing.T) {
	env := newTestEnv(t)
	port := 17687
	w := env.do(t, http.MethodPut, "/api/v1/settings", "127.0.0.1:1",
		`{"network":{"port":17687}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT settings → %d (%s)", w.Code, w.Body.String())
	}
	var put settingsPutResponse
	if err := json.Unmarshal(w.Body.Bytes(), &put); err != nil {
		t.Fatalf("decode PUT: %v", err)
	}
	if !put.RestartRequired {
		t.Errorf("restart_required = false, want true for a port change")
	}
	if put.Settings.Network.Port != port {
		t.Errorf("settings.network.port = %d, want %d", put.Settings.Network.Port, port)
	}
	// Seeded synchronously → no waiting.
	w2 := env.do(t, http.MethodGet, "/api/v1/settings/network", "127.0.0.1:1", "")
	if w2.Code != http.StatusOK {
		t.Fatalf("settings/network → %d", w2.Code)
	}
	m := keysOf(t, w2.Body.Bytes())
	fetched, _ := m["fetched_at"].(float64)
	if fetched <= 0 {
		t.Errorf("fetched_at = %v, want > 0 (PUT seeded the cache synchronously)", m["fetched_at"])
	}
	netBlk, _ := m["network"].(map[string]any)
	if p, _ := netBlk["port"].(float64); p != float64(port) {
		t.Errorf("settings/network port = %v, want %d (seed reflects the patched config)", netBlk["port"], port)
	}
	// GET /settings must show the same seeded block.
	w3 := env.do(t, http.MethodGet, "/api/v1/settings", "127.0.0.1:1", "")
	var gs settingsResponse
	if err := json.Unmarshal(w3.Body.Bytes(), &gs); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	if gs.Settings.Network.Port != port {
		t.Errorf("GET settings port = %d, want %d", gs.Settings.Network.Port, port)
	}
}

// TestNetCacheUnit exercises the netCache primitives directly (seed →
// snapshot fresh; overlay wins over the stale in-memory block; refreshNow on
// an empty cache completes).
func TestNetCacheUnit(t *testing.T) {
	cfg := config.NewStore(t.TempDir())
	if _, err := cfg.Load(); err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	c := newNetCache(cfg)

	// Empty cache: not fresh, no snapshot.
	if snap, fresh := c.snapshot(); snap != nil || fresh {
		t.Errorf("empty cache: snap=%v fresh=%v, want nil/false", snap, fresh)
	}
	// Seed installs a fresh snapshot.
	c.seed(model.NetworkConfig{Port: 4321, Addresses: []model.NetAddress{{Kind: "lan_ipv4", Address: "9.9.9.9"}}})
	snap, fresh := c.snapshot()
	if snap == nil || !fresh {
		t.Fatalf("after seed: snap=%v fresh=%v, want non-nil/true", snap, fresh)
	}
	if snap.net.Port != 4321 {
		t.Errorf("seeded port = %d, want 4321", snap.net.Port)
	}
	// Overlay: cached computed fields win over the store's stale block.
	s := cfg.Get()
	s.Network.Addresses = []model.NetAddress{{Kind: "lan_ipv4", Address: "stale"}}
	over := c.overlay(s)
	if len(over.Network.Addresses) != 1 || over.Network.Addresses[0].Address != "9.9.9.9" {
		t.Errorf("overlay addresses = %v, want [9.9.9.9] (cache wins)", over.Network.Addresses)
	}
	// refreshNow on a fresh cache returns immediately.
	snap2, fresh2, timedOut := c.refreshNow(cfg, 2*time.Second)
	if snap2 == nil || !fresh2 || timedOut {
		t.Errorf("refreshNow(fresh) = snap=%v fresh=%v timeout=%v, want snap/fresh/no-timeout", snap2, fresh2, timedOut)
	}
	// refreshNow on a cold cache completes within the bound.
	c2 := newNetCache(cfg)
	snap3, fresh3, timedOut3 := c2.refreshNow(cfg, 5*time.Second)
	if snap3 == nil || timedOut3 || !fresh3 {
		t.Errorf("refreshNow(cold) = snap==nil:%v fresh=%v timeout=%v, want completed fresh snapshot", snap3 == nil, fresh3, timedOut3)
	}
}

// TestLatencyProbeUnit runs the probe against a live httptest server: the
// first result lands with the full sample count, P50 ≤ P95, and RefreshNow +
// WaitFreshResult observe a NEW measurement.
func TestLatencyProbeUnit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer srv.Close()

	p := newLatencyProbe(srv.URL, 30*time.Second)
	p.start()
	defer p.Stop()
	// Idempotent start.
	p.start()

	r := p.WaitResult(3 * time.Second)
	if r == nil {
		t.Fatalf("no probe result within 3s")
	}
	if r.Samples != latencyProbeSamples {
		t.Errorf("samples = %d, want %d", r.Samples, latencyProbeSamples)
	}
	if r.P50Ms < 0 || r.P95Ms < r.P50Ms {
		t.Errorf("P50=%v P95=%v, want P50≥0 and P95≥P50", r.P50Ms, r.P95Ms)
	}
	if r.MeasuredAt <= 0 {
		t.Errorf("measured_at = %d, want > 0", r.MeasuredAt)
	}
	// Manual refresh → a NEW measurement (different MeasuredAt).
	p.RefreshNow()
	r2 := p.WaitFreshResult(r.MeasuredAt, 3*time.Second)
	if r2 == nil {
		t.Fatalf("no fresh result after RefreshNow")
	}
	if r2.MeasuredAt == r.MeasuredAt {
		t.Errorf("WaitFreshResult returned the same measurement (measured_at=%d)", r2.MeasuredAt)
	}
}

// TestNearestRank pins the percentile helper (nearest-rank method).
func TestNearestRank(t *testing.T) {
	sorted := []float64{1, 2, 3, 4, 5}
	if got := nearestRank(sorted, 0.50); got != 3 {
		t.Errorf("nearestRank(0.50) = %v, want 3", got)
	}
	if got := nearestRank(sorted, 0.95); got != 5 {
		t.Errorf("nearestRank(0.95) = %v, want 5", got)
	}
	if got := nearestRank(nil, 0.5); got != 0 {
		t.Errorf("nearestRank(empty) = %v, want 0", got)
	}
}
