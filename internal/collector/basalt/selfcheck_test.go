// Self-checks for the fake engine + harness helpers. These run TODAY (no
// Agent C dependency) and prove the test infrastructure itself is sound:
// fixture shapes, injection lanes, privacy log, ring/counter bookkeeping.

package basalt

import (
	"strings"
	"testing"
	"time"
)

func TestFakeEngine_ServesDefaultIdleMetrics(t *testing.T) {
	fe := newFakeEngine(t)
	code, body := getJSON(t, fe.URL()+"/metrics")
	if code != 200 {
		t.Fatalf("/metrics status = %d, want 200", code)
	}
	doc := parseObject(t, body)
	engine := doc["engine"].(map[string]any)
	if engine["model"] != fixtureModel {
		t.Errorf("engine.model = %v, want %q", engine["model"], fixtureModel)
	}
	if toInt64(engine["started"]) != fixtureEpoch {
		t.Errorf("engine.started = %v, want fixtureEpoch %d", engine["started"], fixtureEpoch)
	}
	live := doc["live"].(map[string]any)
	if live["state"] != "idle" {
		t.Errorf("live.state = %v, want idle", live["state"])
	}
	// §3.10: idle → per-request fields are null, NOT zero.
	if live["prompt_tokens"] != nil || live["generated"] != nil || live["tok_s"] != nil {
		t.Errorf("idle live fields must be null (§3.10), got %v/%v/%v",
			live["prompt_tokens"], live["generated"], live["tok_s"])
	}
	totals := doc["totals"].(map[string]any)
	if toInt64(totals["since"]) != fixtureEpoch {
		t.Errorf("totals.since = %v, want fixtureEpoch (three-way anchor, §2)", totals["since"])
	}
	// Contract §2: ~23 top-level keys; HTTP /metrics carries no slots key.
	if len(doc) < 20 {
		t.Errorf("top-level key count = %d, want ≥20 (§2: 23-ish)", len(doc))
	}
	if _, ok := doc["slots"]; ok {
		t.Errorf("HTTP /metrics must not carry a slots key (§2)")
	}
}

func TestFakeEngine_ServesAuxEndpoints(t *testing.T) {
	fe := newFakeEngine(t)

	code, body := getJSON(t, fe.URL()+"/slots")
	if code != 200 {
		t.Fatalf("/slots status = %d", code)
	}
	if !strings.Contains(body, `"is_processing"`) || strings.Count(body, `"state"`) < 3 {
		t.Errorf("/slots must serve 3 slot rows with measured fields, got %s", trunc(body))
	}

	code, body = getJSON(t, fe.URL()+"/v1/models")
	if code != 200 || !strings.Contains(body, fixtureModel) {
		t.Errorf("/v1/models = %d %s", code, trunc(body))
	}

	code, body = getJSON(t, fe.URL()+"/props")
	if code != 200 || !strings.Contains(body, `"basalt"`) || !strings.Contains(body, fixtureVersion) {
		t.Errorf("/props = %d %s", code, trunc(body))
	}

	code, body = getJSON(t, fe.URL()+"/health")
	if code != 200 || !strings.Contains(body, `"status":"ok"`) {
		t.Errorf("/health = %d %s", code, trunc(body))
	}

	code, body = getJSON(t, fe.URL()+"/v1/status")
	if code != 200 || !strings.Contains(body, `"uptime_s"`) {
		t.Errorf("/v1/status = %d %s (uptime_s lives only here, §2)", code, trunc(body))
	}
}

func TestFakeEngine_ForcedStatusAndRawBody(t *testing.T) {
	fe := newFakeEngine(t)

	fe.ForceStatus("/metrics", 500)
	code, _ := getJSON(t, fe.URL()+"/metrics")
	if code != 500 {
		t.Errorf("forced 500: got %d", code)
	}
	fe.ForceStatus("/metrics", 0) // clear
	code, _ = getJSON(t, fe.URL()+"/metrics")
	if code != 200 {
		t.Errorf("after clearing force: got %d", code)
	}

	fe.SetRawMetrics([]byte("<html><body>not json at all</body></html>"), "text/html")
	code, body := getJSON(t, fe.URL()+"/metrics")
	if code != 200 || !strings.HasPrefix(body, "<html>") {
		t.Errorf("raw HTML body: %d %s", code, trunc(body))
	}
	fe.ClearRawMetrics()
	code, _ = getJSON(t, fe.URL()+"/metrics")
	if code != 200 {
		t.Errorf("after ClearRawMetrics: got %d", code)
	}
}

func TestFakeEngine_DownResetsConnections(t *testing.T) {
	fe := newFakeEngine(t)
	fe.SetDown(true)
	resp, err := httpGetNoFail(fe.URL() + "/metrics")
	if err == nil {
		resp.Body.Close()
		t.Errorf("down engine should reset the connection, got status %d", resp.StatusCode)
	}
	fe.SetDown(false)
	code, _ := getJSON(t, fe.URL()+"/metrics")
	if code != 200 {
		t.Errorf("after SetDown(false): got %d", code)
	}
}

func TestFakeEngine_AuthEnforcement(t *testing.T) {
	fe := newFakeEngine(t)
	fe.SetAuthKey(fixtureTestKey)

	// No key → 401 authentication_error (§2/§3.18 error shape).
	code, body := getJSON(t, fe.URL()+"/metrics")
	if code != 401 || !strings.Contains(body, "authentication_error") {
		t.Errorf("unauthenticated /metrics = %d %s", code, trunc(body))
	}
	// /health stays open (§3.18: the one unauthenticated endpoint).
	code, _ = getJSON(t, fe.URL()+"/health")
	if code != 200 {
		t.Errorf("/health must stay open under auth, got %d", code)
	}
	// Bearer key → 200.
	req, err := httpNewRequest("GET", fe.URL()+"/metrics")
	if err != nil {
		t.Fatal(err)
	}
	reqSetHeader(req, "Authorization", "Bearer "+fixtureTestKey)
	resp, err := httpDo(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("Bearer auth: got %d", resp.StatusCode)
	}
	// x-api-key → 200.
	req2, _ := httpNewRequest("GET", fe.URL()+"/v1/models")
	reqSetHeader(req2, "x-api-key", fixtureTestKey)
	resp2, err := httpDo(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != 200 {
		t.Errorf("x-api-key auth: got %d", resp2.StatusCode)
	}
	// Wrong key → 401.
	req3, _ := httpNewRequest("GET", fe.URL()+"/metrics")
	reqSetHeader(req3, "Authorization", "Bearer "+fixtureWrongKey)
	resp3, err := httpDo(req3)
	if err != nil {
		t.Fatal(err)
	}
	resp3.Body.Close()
	if resp3.StatusCode != 401 {
		t.Errorf("wrong key: got %d, want 401", resp3.StatusCode)
	}
}

func TestFakeEngine_RequestLogAndPrivacy(t *testing.T) {
	fe := newFakeEngine(t)
	// A well-behaved collector only hits the allowed endpoints.
	getJSON(t, fe.URL()+"/metrics")
	getJSON(t, fe.URL()+"/slots")
	getJSON(t, fe.URL()+"/health")
	assertNoPrivacyViolations(t, fe) // must not fail

	// Forbidden endpoints serve 404 (no data) but are logged, so any collector
	// request to them fails assertNoPrivacyViolations.
	code, _ := getJSON(t, fe.URL()+"/status")
	if code != 404 {
		t.Errorf("/status must 404 on the fake (§2 privacy), got %d", code)
	}
	paths := fe.RequestPaths()
	found := false
	for _, p := range paths {
		if p == "/status" {
			found = true
		}
	}
	if !found {
		t.Errorf("request log missed /status: %v", paths)
	}
}

func TestFakeEngine_CompletedRequestStepsTotals(t *testing.T) {
	fe := newFakeEngine(t)
	// §2: totals only step on completion; requests[] is newest-first, ring 12.
	entry := metricsRequestEntry("r_0001", 0, float64(fixtureEpoch)+0.5, 1.5, "stop",
		120, 30, 150, 800.0, 100.0, 0.4)
	fe.AddCompletedRequest(entry)
	doc := fe.GetMetrics()
	totals := doc["totals"].(map[string]any)
	if totals["requests"] != int64(1) && totals["requests"] != 1 {
		t.Errorf("totals.requests = %v, want 1", totals["requests"])
	}
	if toInt64(totals["prompt"]) != 120 || toInt64(totals["written"]) != 150 || toInt64(totals["reused"]) != 30 {
		t.Errorf("totals not stepped: %v", totals)
	}
	reqs := doc["requests"].([]any)
	if len(reqs) != 1 {
		t.Fatalf("requests ring len = %d", len(reqs))
	}
	// Ring cap 12 (§2).
	for i := 0; i < 15; i++ {
		fe.AddCompletedRequest(metricsRequestEntry("r_x", 0, 0, 1, "stop", 1, 0, 1, 0, 1, 0))
	}
	doc = fe.GetMetrics()
	if got := len(doc["requests"].([]any)); got != 12 {
		t.Errorf("requests ring cap = %d, want 12 (§2)", got)
	}
}

func TestFakeEngine_RestartKeepsCumulative(t *testing.T) {
	fe := newFakeEngine(t)
	fe.AddCompletedRequest(metricsRequestEntry("r_0001", 0, 0, 1, "stop", 100, 0, 50, 0, 50, 0))
	newSince := fixtureEpoch + 3600
	fe.Restart(newSince)
	doc := fe.GetMetrics()
	totals := doc["totals"].(map[string]any)
	if totals["since"] != newSince {
		t.Errorf("totals.since after restart = %v, want %d", totals["since"], newSince)
	}
	if totals["requests"] != int64(0) && totals["requests"] != 0 {
		t.Errorf("requests_done must reset on restart (§3.8), got %v", totals["requests"])
	}
	// prompt/reused/written persist via the archive (§3.8).
	if toInt64(totals["prompt"]) != 100 || toInt64(totals["written"]) != 50 {
		t.Errorf("cumulative token counters must persist restart, got %v", totals)
	}
	if len(doc["requests"].([]any)) != 0 {
		t.Errorf("requests[] must clear on restart (§2: ids restart at r_0001)")
	}
}

func TestFakeEngine_CorruptFieldAndResetTotals(t *testing.T) {
	fe := newFakeEngine(t)
	fe.CorruptMetricsField("totals.requests", "boom")
	doc := fe.GetMetrics()
	if doc["totals"].(map[string]any)["requests"] != "boom" {
		t.Errorf("corruption not applied")
	}
	fe.ResetTotals(3, 10, 2)
	doc = fe.GetMetrics()
	totals := doc["totals"].(map[string]any)
	if toInt64(totals["written"]) != 3 || toInt64(totals["prompt"]) != 10 || toInt64(totals["reused"]) != 2 {
		t.Errorf("ResetTotals not applied: %v", totals)
	}
}

func TestClockHelpers(t *testing.T) {
	c := newClock()
	// newClock anchors at the REAL wall clock (harness_test.go), not fixtureEpoch,
	// so channel-A sample-day attribution agrees with aggregateToday/TodayBounds/
	// recentEpoch (all wall-clock based) and with the collector's freshness loop.
	// Assert the base is "now" within a generous margin — the point is that it is
	// NOT the fixed fixture epoch (which drifted months behind the wall clock).
	if drift := time.Since(c.Now()); drift < -10*time.Second || drift > 10*time.Second {
		t.Fatalf("clock base wrong: %v (drift from wall clock: %v)", c.Now(), drift)
	}
	next := c.Advance(90 * 1e9)
	if !next.Equal(c.Now()) || next.Sub(c.Now()) != 0 {
		t.Fatalf("advance broken")
	}
	back := c.Now().Add(-10 * time.Second)
	c.Set(back)
	if !c.Now().Equal(back) {
		t.Fatalf("set broken")
	}
}

func TestReqIDFormat(t *testing.T) {
	// Contract §4: ID=`<instance>:r_NNNN`, instance=`<since>-<commit>-<started>`
	// (lead ruling: the started segment is REQUIRED — a server restart keeps
	// totals.since at the earliest archived value, so since+commit alone
	// would collide and replace previous-instance history rows).
	got := reqID(fixtureEpoch, fixtureCommit, fixtureEpoch, 7)
	want := "1790000000-0000000000-1790000000:r_0007"
	if got != want {
		t.Errorf("reqID = %q, want %q", got, want)
	}
}

func trunc(s string) string {
	if len(s) > 160 {
		return s[:160] + "…"
	}
	return s
}
