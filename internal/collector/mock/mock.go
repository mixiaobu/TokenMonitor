// Package mock implements the phase-1 demo data source (docs/architecture.md
// §4, docs/api-contract.md §3).
//
// It seeds 30+ days of consistent history into mock.db (daily_usage +
// request_log) and runs a live simulation: a request state machine
// (waiting→prefill→decoding→completed), occasional engine offline windows
// (demo), GPU/CPU/RAM telemetry, per-second throughput points and system
// history rings. All contract §3 consistency invariants hold by construction:
//
//  1. daily_usage rows are built from request_log via the same aggregate.
//  2. usage/summary == trend bucket sums == request_log aggregate (single fn).
//  3. cached ≤ input; total = input + output; prefill derived, never stored.
//  4. overview.today uses the same aggregate function as usage/summary.
//  5. history ≥ 30 days incl. today; today grows with live demo requests.
//  6. no new request records while the engine is "offline"; the engine
//     instance id changes on recovery (restart marker).
package mock

import (
	"context"
	"fmt"
	"log"
	"math"
	"math/rand"
	"sync"
	"time"

	"tokenmonitor/internal/collector"
	"tokenmonitor/internal/model"
	"tokenmonitor/internal/storage"
)

// Compile-time proof that Mock satisfies the collector interfaces, including
// the optional Phase 3 AccountingStatusProvider (freeze doc §6.2).
var (
	_ collector.Collector                = (*Mock)(nil)
	_ collector.AccountingStatusProvider = (*Mock)(nil)
)

// Engine demo constants.
const (
	EngineName       = "Basalt"
	EngineVersion    = "0.10.0"
	MaxContext       = 1048576
	KVCapacityTokens = 131072

	// maxConcurrentSlots is the engine slot capacity: the spec fixes it at 2
	// ("当前并发 r/2", running∈{0,1,2}, occasional 2-concurrent under load).
	// It is reported as-is and used as the dispatch capacity (lead finding B).
	maxConcurrentSlots = 2

	decodeSpeedMin  = 120.0
	decodeSpeedMax  = 190.0
	prefillSpeedMin = 2000.0
	prefillSpeedMax = 5000.0

	// Live demo spawn rates (requests/second). Historical seeding uses the
	// per-day counts instead (dozens-to-hundreds per day, contract §3.5).
	spawnRateBusy = 1.0 / 15.0  // working hours: ~1 request / 15s
	spawnRateIdle = 1.0 / 120.0 // night: ~1 request / 2min

	offlineFirstMin = 2 * time.Minute // first demo outage comes sooner
	offlineGapMin   = 3 * time.Minute // then every 3-6 minutes
	offlineGapMax   = 6 * time.Minute
	offlineDurMin   = 10 * time.Second // engine "offline" for 10-20s
	offlineDurMax   = 20 * time.Second

	throughputRingMax = 3600 // 1h at 1 point/s (contract §1)
	historyRingMax    = 3600
	recentDoneWindow  = 60 * time.Second // GET /engine/requests: completed within 60s

	seedDays = 31 // >30 days incl. today (contract §3.5); matches the 30-day
	// request retention window so seeded history never outruns it on a
	// fresh DB (prune cutoff = today - retentionDays).
)

var demoModels = []string{
	"Qwen4-35B-A3B",
	"Qwen2.5-14B-Instruct-Q4_K_M",
	"Llama-3.1-8B-Instruct-Q4_K_M",
}

// liveReq is one in-flight simulated request.
type liveReq struct {
	id            string
	model         string
	startedAt     time.Time
	phase         model.Phase
	inputTokens   int64
	cachedTokens  int64
	outputTarget  int64
	outputDone    int64 // tokens emitted so far (decoding)
	decodeSpeed   float64
	prefillSpeed  float64
	waitDur       time.Duration
	phaseEntered  time.Time
	prefillTokens int64 // input - cached (derived, contract §3.3)
	lastReason    *string
	finishTime    time.Time
}

// Mock is the phase-1 collector. It implements collector.Collector.
type Mock struct {
	mu  sync.Mutex
	db  *storage.DB
	rnd *rand.Rand

	intervals  collector.Intervals
	engineMS   int
	hardwareMS int

	started bool

	// engine state
	online        bool
	instanceID    string
	onlineSince   time.Time
	offlineSince  time.Time
	lastError     *string
	nextOffline   time.Time
	offlineUntil  time.Time
	currentModel  string
	lastEngineSig string

	// requests
	seq        int
	active     []*liveReq
	pending    []*liveReq
	recent     []*liveReq // completed recently (finished_at within 60s)
	reqChanged bool

	// Deferred request_log writes (contract §3.1 consistency, lead finding A):
	// finalizeLocked queues rows plus the bucket dates (started_at date) they
	// affect; Tick flushes them in ONE transaction (CommitRequests) so the
	// daily_usage summary table can never lag request_log between ticks.
	pendingRows []storage.RequestLogRow
	dirtyDates  map[string]struct{}

	// simulation clock
	lastTick time.Time

	// throughput ring (1 point/s while online; gaps while offline)
	tpRing []model.ThroughputPoint
	lastTP time.Time

	// hardware
	lastHW     time.Time
	gpu0Util   float64
	gpu0Mem    float64
	gpu0Temp   float64
	gpu0Power  float64
	gpu0CClock float64
	gpu0MClock float64
	gpu1Util   float64
	gpu1Mem    float64
	gpu1Temp   float64
	gpu1CClock float64
	cpuPercent float64
	memUsed    float64
	hwTempNull bool // low-probability "field unavailable" demo for GPU0 temp

	// system history rings, keys: gpu_util:0|1, gpu_mem:0|1, cpu, mem
	hist     map[string][]model.HistPoint
	lastHist time.Time

	// today cache (recomputed from DB on demand; §3.4 single source)
	todayDate string
}

// New creates a mock collector backed by db. seed makes history generation
// deterministic (tests assert on it).
func New(db *storage.DB, seed int64) *Mock {
	return &Mock{
		db:           db,
		rnd:          rand.New(rand.NewSource(seed)),
		online:       true,
		currentModel: demoModels[0],
		engineMS:     1000,
		hardwareMS:   2000,
		hist:         map[string][]model.HistPoint{},
		dirtyDates:   map[string]struct{}{},
		// plausible idle baselines so the first snapshot looks alive
		gpu0Util: 12, gpu0Mem: 21500, gpu0Temp: 64,
		gpu0Power: 120, gpu0CClock: 1350, gpu0MClock: 877,
		gpu1Util: 4, gpu1Mem: 900, gpu1Temp: 42, gpu1CClock: 1150,
		cpuPercent: 8, memUsed: 90000,
	}
}

// Name implements collector.Collector.
func (m *Mock) Name() string { return "mock" }

// SetIntervals implements collector.Collector (hot update).
func (m *Mock) SetIntervals(f collector.Intervals) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.intervals = f
	if f != nil {
		m.engineMS, m.hardwareMS = f()
		if m.engineMS <= 0 {
			m.engineMS = 1000
		}
		if m.hardwareMS <= 0 {
			m.hardwareMS = 2000
		}
	}
}

// Start seeds history (idempotent) and initializes the simulation clock.
func (m *Mock) Start(_ context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.started {
		return
	}
	m.started = true
	now := time.Now()
	m.lastTick = now
	m.lastHW = now
	m.lastTP = now
	m.lastHist = now
	m.instanceID = newInstanceID(m.rnd)
	m.onlineSince = now
	m.online = true
	m.nextOffline = now.Add(offlineFirstMin + time.Duration(m.rnd.Intn(60))*time.Second)
	if m.intervals != nil {
		m.engineMS, m.hardwareMS = m.intervals()
	}
	m.seedHistoryLocked(now)
	// Restart-same-day drift fix (lead finding A): seedDayLocked skips days
	// that already have a daily_usage row, but request_log may have grown past
	// it with live completions from the previous run. Re-sync today's (and
	// yesterday's, for late completions) summary rows from request_log.
	m.todayDate = now.Format("2006-01-02")
	if err := m.db.RefreshDailyUsage([]string{now.AddDate(0, 0, -1).Format("2006-01-02"), m.todayDate}); err != nil {
		log.Printf("mock: refresh daily usage on start: %v", err)
	}
}

// Stop implements collector.Collector (nothing to release; DB closed by app).
func (m *Mock) Stop() {}

func newInstanceID(rnd *rand.Rand) string {
	return fmt.Sprintf("inst-%x-%x", rnd.Uint32(), rnd.Uint32())
}

func round1(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*10) / 10
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func f1(v float64) *float64 { x := round1(v); return &x }

// ---------------------------------------------------------------------------
// History seeding (contract §3.1, §3.5)
// ---------------------------------------------------------------------------

// weekdayHourWeights: busy 9-22, light nights. Weekend: flatter, lighter.
var weekdayHourWeights = [24]float64{
	0.002, 0.001, 0.001, 0.001, 0.001, 0.002, 0.005, 0.015,
	0.04, 0.09, 0.10, 0.08, 0.05, 0.05, 0.09, 0.09,
	0.08, 0.06, 0.05, 0.06, 0.08, 0.06, 0.03, 0.01,
}

var weekendHourWeights = [24]float64{
	0.01, 0.005, 0.005, 0.005, 0.005, 0.005, 0.01, 0.02,
	0.03, 0.04, 0.05, 0.06, 0.06, 0.06, 0.07, 0.07,
	0.07, 0.06, 0.06, 0.06, 0.06, 0.05, 0.04, 0.02,
}

func cumulative(weights [24]float64) [25]float64 {
	var c [25]float64
	var total float64
	for i, w := range weights {
		total += w
		c[i+1] = total
	}
	for i := range c {
		c[i] /= total
	}
	return c
}

var weekdayCDF = cumulative(weekdayHourWeights)
var weekendCDF = cumulative(weekendHourWeights)

// sampleHour picks an hour via the CDF, optionally restricted to hours ≤ maxH
// (used for "today up to now").
func sampleHour(rnd *rand.Rand, cdf [25]float64, maxH int) int {
	target := rnd.Float64() * cdf[maxH+1]
	for h := 0; h <= maxH; h++ {
		if target < cdf[h+1] {
			return h
		}
	}
	return maxH
}

// SeedHistory is the exported idempotent seeder (Start calls it too).
func (m *Mock) SeedHistory(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seedHistoryLocked(now)
}

func (m *Mock) seedHistoryLocked(now time.Time) {
	latest, err := m.db.MaxDailyDate()
	if err != nil || latest == "" {
		// Fresh DB: seed `seedDays` days ending today.
		for d := seedDays - 1; d >= 0; d-- {
			day := startOfDay(now.AddDate(0, 0, -d))
			m.seedDayLocked(day, now)
		}
		return
	}
	// Existing DB: backfill missing days between latest and yesterday, and
	// seed today if it has no rows yet.
	latestDay, lerr := time.ParseInLocation("2006-01-02", latest, time.Local)
	if lerr != nil {
		return
	}
	today := startOfDay(now)
	d := latestDay.AddDate(0, 0, 1)
	guard := 0
	for !d.After(today) && guard < 40 {
		m.seedDayLocked(d, now)
		d = d.AddDate(0, 0, 1)
		guard++
	}
}

func startOfDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local)
}

// seedDayLocked generates request_log rows + the matching daily_usage row for
// one local day. `upto` caps generation (today: only up to now). daily_usage
// is computed from the inserted rows via storage.DailyAggregate, so contract
// §3.1 holds by construction.
func (m *Mock) seedDayLocked(day, upto time.Time) {
	date := day.Format("2006-01-02")
	isToday := day.Equal(startOfDay(upto))

	// Already seeded?
	if cnt, err := m.db.DailyUsageCount(date); err == nil && cnt > 0 {
		return
	}

	weekend := day.Weekday() == time.Saturday || day.Weekday() == time.Sunday
	var cdf [25]float64
	if weekend {
		cdf = weekendCDF
	} else {
		cdf = weekdayCDF
	}

	n := 0
	if weekend {
		n = 15 + m.rnd.Intn(46) // 15-60
	} else {
		n = 60 + m.rnd.Intn(141) // 60-200
	}
	if isToday {
		elapsed := upto.Sub(day)
		if elapsed <= 0 {
			return
		}
		frac := elapsed.Hours() / 24
		n = int(float64(n) * frac)
		if n < 3 {
			n = 3
		}
	}

	// Occasional burst batch (12% of days): 30-80 requests in a 90min window.
	var burstStart, burstEnd time.Time
	hasBurst := m.rnd.Float64() < 0.12
	if hasBurst {
		bh := 9 + m.rnd.Intn(12) // 9-20
		burstStart = day.Add(time.Duration(bh) * time.Hour)
		burstEnd = burstStart.Add(90 * time.Minute)
		n += 30 + m.rnd.Intn(51)
	}

	maxHour := 23
	if isToday {
		maxHour = upto.Hour()
	}

	var rows []storage.RequestLogRow
	seq := 0
	// A day spans a few simulated engine instances (restarts).
	dayInst := fmt.Sprintf("inst-seed-%s-%d", date, m.rnd.Intn(3))
	for i := 0; i < n; i++ {
		var ts time.Time
		if hasBurst && m.rnd.Float64() < 0.5 {
			ts = burstStart.Add(time.Duration(m.rnd.Int63n(int64(burstEnd.Sub(burstStart)))))
		} else {
			h := sampleHour(m.rnd, cdf, maxHour)
			ts = day.Add(time.Duration(h)*time.Hour + time.Duration(m.rnd.Int63n(3600))*time.Second)
		}
		if isToday && !ts.Before(day) && ts.After(upto) {
			ts = upto.Add(-time.Duration(m.rnd.Intn(300)) * time.Second)
			if ts.Before(day) {
				ts = day.Add(time.Duration(m.rnd.Intn(3600)) * time.Second)
			}
		}
		if ts.After(upto) {
			ts = upto
		}
		row := m.genRequestLocked(ts, fmt.Sprintf("seed-%s-%04d", date, seq), dayInst)
		seq++
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return
	}
	// One transaction: request_log rows + the daily_usage refresh for this
	// date, so §3.1 holds by construction and a concurrent reader never sees
	// a half-seeded day (lead finding A).
	_ = m.db.CommitRequests(rows, []string{date})
}

// genRequestLocked builds one synthetic request_log row honoring contract §3.3
// (cached ≤ input; total = input + output; prefill derived → never stored).
func (m *Mock) genRequestLocked(ts time.Time, id, instanceID string) storage.RequestLogRow {
	modelName := demoModels[m.rnd.Intn(len(demoModels))]

	input := int64(300 + m.rnd.Intn(1200))
	if m.rnd.Float64() < 0.15 { // long-context sessions
		input += int64(m.rnd.Intn(6000))
	}
	cached := int64(0)
	if m.rnd.Float64() < 0.35 {
		cached = int64(float64(input) * (0.3 + 0.4*m.rnd.Float64()))
	}
	if cached > input {
		cached = input
	}
	decodeSpeed := decodeSpeedMin + m.rnd.Float64()*(decodeSpeedMax-decodeSpeedMin)
	prefillSpeed := prefillSpeedMin + m.rnd.Float64()*(prefillSpeedMax-prefillSpeedMin)

	output := int64(80 + m.rnd.Intn(1800))
	if m.rnd.Float64() < 0.05 { // hit max tokens
		output = 4096
	}

	status := "completed"
	reason := "stop"
	if m.rnd.Float64() < 0.05 {
		reason = "length"
	}
	r := m.rnd.Float64()
	if r < 0.01 {
		status = "failed"
		output = int64(m.rnd.Intn(120))
		reason = ""
	} else if r < 0.02 {
		status = "interrupted"
		output = int64(float64(output) * m.rnd.Float64() * 0.6)
		reason = ""
	}

	prefillTokens := input - cached
	decodeMS := float64(output) / decodeSpeed * 1000
	prefillMS := float64(prefillTokens) / prefillSpeed * 1000
	duration := int64(prefillMS + decodeMS + 50 + float64(m.rnd.Intn(250)))
	if status == "failed" {
		duration = int64(500 + m.rnd.Intn(2500))
	}
	if status == "interrupted" {
		duration = int64(float64(duration) * (0.3 + 0.5*m.rnd.Float64()))
	}

	end := ts.Add(time.Duration(duration) * time.Millisecond)
	row := storage.RequestLogRow{
		ID: id, EngineInstanceID: instanceID, Model: modelName,
		StartedAt: ts.UnixMilli(), EndedAt: msPtr(end.UnixMilli()),
		Status:      status,
		InputTokens: input, OutputTokens: output, CachedTokens: cached,
		PrefillTokens: nil, // derived, never persisted (contract §3.3)
		TotalTokens:   input + output,
		DurationMs:    duration,
	}
	if status == "completed" {
		row.DecodeTokS = f1(decodeSpeed)
		row.FinishReason = &reason
	}
	return row
}

func msPtr(v int64) *int64 { return &v }

// ---------------------------------------------------------------------------
// Live simulation
// ---------------------------------------------------------------------------

// Tick implements collector.Collector: advance one engine interval.
func (m *Mock) Tick(now time.Time) []collector.Event {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.intervals != nil {
		m.engineMS, m.hardwareMS = m.intervals()
	}
	if m.lastTick.IsZero() {
		m.lastTick = now
		m.lastHW = now
		m.lastTP = now
	}
	dt := now.Sub(m.lastTick)
	m.lastTick = now
	if dt < 0 {
		dt = 0
	}
	if dt > 10*time.Second { // laptop sleep etc.: don't simulate the gap
		dt = 2 * time.Second
	}

	// Date rollover (lead finding A): ensure today has a daily_usage row and
	// yesterday's row picks up requests that started before midnight but
	// completed after it — so summary/trend/daily agree across the boundary.
	todayKey := now.Format("2006-01-02")
	if m.todayDate != todayKey {
		m.todayDate = todayKey
		if err := m.db.RefreshDailyUsage([]string{now.AddDate(0, 0, -1).Format("2006-01-02"), todayKey}); err != nil {
			log.Printf("mock: refresh daily usage on rollover: %v", err)
		}
	}

	m.reqChanged = false
	var events []collector.Event

	wasOnline := m.online
	m.handleOfflineScheduleLocked(now)
	if m.online != wasOnline {
		events = append(events, collector.Event{Type: "engine", Data: m.engineStatusLocked()})
	}

	if m.online {
		m.advanceRequestsLocked(now, dt)
		// v1.0.3 契约 §2：单帧 = 环点 + sampled_at + live 快照（与 basalt
		// 发射点同形状）；离线不追加点（环自然断）。
		if ev := m.throughputEventLocked(now); ev != nil {
			events = append(events, collector.Event{Type: "throughput", Data: *ev})
		}
	}

	// Hardware runs regardless of engine state (contract §1 /system).
	if m.hardwareMS > 0 && now.Sub(m.lastHW) >= time.Duration(m.hardwareMS)*time.Millisecond {
		m.lastHW = now
		m.updateHardwareLocked(now, dt)
		events = append(events, collector.Event{Type: "system", Data: *m.systemStatusLocked()})
	}

	// System history: ~1 point/s cap regardless of engine interval.
	if now.Sub(m.lastHist) >= time.Second {
		m.lastHist = now
		m.appendHistoryLocked(now)
	}

	if sig := m.engineSigLocked(); sig != m.lastEngineSig {
		m.lastEngineSig = sig
		if m.online == wasOnline { // offline transitions already emitted above
			events = append(events, collector.Event{Type: "engine", Data: m.engineStatusLocked()})
		}
	}
	if m.reqChanged {
		events = append(events, collector.Event{Type: "requests",
			Data: collector.RequestsPayload{Items: m.requestListLocked()}})
	}

	// Flush finalized requests + refresh every affected daily_usage row in one
	// transaction (contract §3.1). After Tick returns, summary?range=X ==
	// daily table row X == trend bucket X == request_log aggregate for every
	// touched date — including the tick a request completed on.
	m.flushLocked()
	return events
}

// flushLocked commits queued request_log rows and refreshes the daily_usage
// rows for all dates they (or late completions) affect, atomically.
func (m *Mock) flushLocked() {
	if len(m.pendingRows) == 0 && len(m.dirtyDates) == 0 {
		return
	}
	dates := make([]string, 0, len(m.dirtyDates))
	for d := range m.dirtyDates {
		dates = append(dates, d)
	}
	rows := m.pendingRows
	m.pendingRows = nil
	m.dirtyDates = map[string]struct{}{}
	if err := m.db.CommitRequests(rows, dates); err != nil {
		log.Printf("mock: commit requests: %v", err)
	}
}

func (m *Mock) handleOfflineScheduleLocked(now time.Time) {
	if m.online {
		if !now.Before(m.nextOffline) {
			m.goOfflineLocked(now)
		}
		return
	}
	if !now.Before(m.offlineUntil) {
		m.goOnlineLocked(now)
	}
}

func (m *Mock) goOfflineLocked(now time.Time) {
	m.online = false
	m.offlineSince = now
	m.nextOffline = now.Add(offlineGapMin + time.Duration(m.rnd.Intn(int((offlineGapMax-offlineGapMin)/time.Second)))*time.Second)
	m.offlineUntil = now.Add(offlineDurMin + time.Duration(m.rnd.Intn(int((offlineDurMax-offlineDurMin)/time.Second)))*time.Second)
	err := "连接被拒绝(演示:引擎模拟重启)"
	m.lastError = &err

	// In-flight requests are interrupted; they ARE recorded (status
	// interrupted) — contract §3.6 forbids NEW records while offline, not
	// closing the ones already running.
	for _, r := range m.active {
		m.finalizeLocked(r, now, "interrupted", nil)
	}
	m.active = nil
	m.pending = nil
	m.reqChanged = true
}

func (m *Mock) goOnlineLocked(now time.Time) {
	m.online = true
	m.instanceID = newInstanceID(m.rnd) // restart marker (contract §3.6)
	m.onlineSince = now
	m.lastError = nil
	m.reqChanged = true
}

// advanceRequestsLocked spawns, drains and progresses requests.
func (m *Mock) advanceRequestsLocked(now time.Time, dt time.Duration) {
	// 1. spawn by time-of-day rate
	rate := spawnRateIdle
	h := now.Hour()
	weekend := now.Weekday() == time.Saturday || now.Weekday() == time.Sunday
	if (weekend && h >= 10 && h < 23) || (!weekend && h >= 9 && h < 22) {
		rate = spawnRateBusy
	}
	if m.rnd.Float64() < rate*dt.Seconds() && len(m.active)+len(m.pending) < 8 {
		m.spawnLocked(now)
	}

	// 2. dispatch: engine slot capacity is always maxConcurrentSlots (2);
	// occasional 2-concurrent arises naturally when work is queued (lead
	// finding B — slots must never drift to 1).
	for len(m.active) < maxConcurrentSlots && len(m.pending) > 0 {
		m.active = append(m.active, m.pending[0])
		m.pending = m.pending[1:]
		m.reqChanged = true
	}

	// 3. progress each active request
	var kept []*liveReq
	for _, r := range m.active {
		done := m.progressRequestLocked(r, now)
		if !done {
			kept = append(kept, r)
		}
	}
	m.active = kept

	// 4. prune the recent-completed list (60s window)
	var keptRecent []*liveReq
	for _, r := range m.recent {
		if !r.finishTime.IsZero() && now.Sub(r.finishTime) < recentDoneWindow {
			keptRecent = append(keptRecent, r)
		}
	}
	m.recent = keptRecent
}

// progressRequestLocked advances one request; returns true when it completed.
func (m *Mock) progressRequestLocked(r *liveReq, now time.Time) bool {
	switch r.phase {
	case model.PhaseWaiting:
		if now.Sub(r.phaseEntered) >= r.waitDur {
			r.phase = model.PhasePrefill
			r.phaseEntered = now
			m.reqChanged = true
		}
	case model.PhasePrefill:
		elapsed := now.Sub(r.phaseEntered).Seconds()
		if elapsed*r.prefillSpeed >= float64(r.prefillTokens) {
			r.phase = model.PhaseDecoding
			r.phaseEntered = now
			m.reqChanged = true
		}
	case model.PhaseDecoding:
		elapsed := now.Sub(r.phaseEntered).Seconds()
		generated := int64(elapsed * r.decodeSpeed)
		if generated >= r.outputTarget {
			r.outputDone = r.outputTarget
			reason := "stop"
			if r.outputTarget >= 4096 {
				reason = "length"
			}
			m.finalizeLocked(r, now, "completed", &reason)
			return true
		}
		r.outputDone = generated
		m.reqChanged = true
	}
	return false
}

// finalizeLocked closes a request: appends to request_log (single batch per
// tick would be nicer; demo volume makes per-request inserts fine) and moves
// it to the recent list.
func (m *Mock) finalizeLocked(r *liveReq, now time.Time, status string, reason *string) {
	end := now
	row := storage.RequestLogRow{
		ID: r.id, EngineInstanceID: m.instanceID, Model: r.model,
		StartedAt: r.startedAt.UnixMilli(), EndedAt: msPtr(end.UnixMilli()),
		Status:      status,
		InputTokens: r.inputTokens, OutputTokens: r.outputDone, CachedTokens: r.cachedTokens,
		PrefillTokens: nil,
		TotalTokens:   r.inputTokens + r.outputDone,
		DurationMs:    end.Sub(r.startedAt).Milliseconds(),
	}
	if status == "completed" {
		row.DecodeTokS = f1(r.decodeSpeed)
	}
	row.FinishReason = reason
	// Queue for the atomic end-of-tick commit (lead finding A): the row and
	// the daily_usage refresh for its bucket date land in ONE transaction.
	m.pendingRows = append(m.pendingRows, row)
	m.dirtyDates[r.startedAt.Format("2006-01-02")] = struct{}{}

	r.phase = model.PhaseCompleted
	r.finishTime = end
	r.lastReason = reason
	m.recent = append(m.recent, r)
	m.reqChanged = true
}

func (m *Mock) spawnLocked(now time.Time) {
	m.seq++
	input := int64(300 + m.rnd.Intn(1200))
	if m.rnd.Float64() < 0.15 {
		input += int64(m.rnd.Intn(6000))
	}
	cached := int64(0)
	if m.rnd.Float64() < 0.35 {
		cached = int64(float64(input) * (0.3 + 0.4*m.rnd.Float64()))
	}
	if cached > input {
		cached = input
	}
	output := int64(80 + m.rnd.Intn(1800))
	if m.rnd.Float64() < 0.05 {
		output = 4096
	}
	r := &liveReq{
		id:            fmt.Sprintf("r_%04d", m.seq),
		model:         demoModels[m.rnd.Intn(len(demoModels))],
		startedAt:     now,
		phase:         model.PhaseWaiting,
		inputTokens:   input,
		cachedTokens:  cached,
		outputTarget:  output,
		decodeSpeed:   decodeSpeedMin + m.rnd.Float64()*(decodeSpeedMax-decodeSpeedMin),
		prefillSpeed:  prefillSpeedMin + m.rnd.Float64()*(prefillSpeedMax-prefillSpeedMin),
		waitDur:       time.Duration(300+m.rnd.Intn(1200)) * time.Millisecond,
		phaseEntered:  now,
		prefillTokens: input - cached,
	}
	m.currentModel = r.model
	if len(m.active) < maxConcurrentSlots {
		m.active = append(m.active, r)
	} else {
		// Queue it; the second slot picks it up on the next tick
		// (occasional 2-concurrent demo).
		m.pending = append(m.pending, r)
	}
	m.reqChanged = true
}

// throughputEventLocked emits one event per second while online
// (v1.0.3 契约 §2 形状：环点 + sampled_at + live 快照). Gap rule (契约 §2,
// 用户实机反馈): 有活动解码槽位 → decode = 最新真实采样; 无解码槽位
// (空闲或仅预填充) → decode = nil (gap, 图表断线), 不画 0; prefill 有值
// 才填 prefill; 离线 → 不追加点 (环自然断). sampled_at = 本 tick 采样完成
// 时刻 (unix ms), 与环点 TS 同源.
func (m *Mock) throughputEventLocked(now time.Time) *model.ThroughputEvent {
	if now.Sub(m.lastTP) < time.Second {
		return nil
	}
	m.lastTP = now
	var decodeSum, prefillSum float64
	for _, r := range m.active {
		switch r.phase {
		case model.PhaseDecoding:
			decodeSum += r.decodeSpeed * (0.95 + 0.1*m.rnd.Float64())
		case model.PhasePrefill:
			prefillSum += r.prefillSpeed
		}
	}
	var decode, prefill *float64
	// gap 规则：仅当存在解码槽位时填 decode（无 → nil，环断线）。
	if decodeSum > 0 {
		decode = f1(decodeSum)
	} else {
		decode = nil
	}
	if prefillSum > 0 {
		prefill = f1(prefillSum)
	}
	ts := now.UnixMilli()
	pt := model.ThroughputPoint{TS: ts, DecodeTokS: decode, PrefillTokS: prefill}
	m.tpRing = append(m.tpRing, pt)
	if len(m.tpRing) > throughputRingMax {
		m.tpRing = m.tpRing[len(m.tpRing)-throughputRingMax:]
	}
	return &model.ThroughputEvent{
		TS:          ts,
		DecodeTokS:  decode,
		PrefillTokS: prefill,
		SampledAt:   ts,
		Live:        m.liveSnapshotLocked(),
	}
}

// ---------------------------------------------------------------------------
// Hardware simulation
// ---------------------------------------------------------------------------

func (m *Mock) updateHardwareLocked(now time.Time, _ time.Duration) {
	load := 0.0
	for _, r := range m.active {
		if r.phase == model.PhaseDecoding {
			load += 0.5
		} else if r.phase == model.PhasePrefill {
			load += 0.8
		}
	}
	load = clamp(load, 0, 1)

	// GPU0 Tesla V100-PCIE-32GB: util follows load, VRAM wobbles, 62-78°C.
	target := 8 + load*78
	m.gpu0Util = clamp(m.gpu0Util+(target-m.gpu0Util)*0.35+(m.rnd.Float64()*6-3), 1, 99)
	ctxTokens := int64(0)
	for _, r := range m.active {
		ctxTokens += r.inputTokens + r.outputDone
	}
	m.gpu0Mem = clamp(21000+float64(ctxTokens)*0.002+(m.rnd.Float64()*160-80), 18000, 32000)
	m.gpu0Temp = clamp(55+m.gpu0Util*0.28+(m.rnd.Float64()*2-1), 55, 82)
	m.gpu0Power = clamp(90+m.gpu0Util*1.6+(m.rnd.Float64()*10-5), 80, 260)
	m.gpu0CClock = clamp(1250+m.gpu0Util*0.35+(m.rnd.Float64()*40-20), 1100, 1600)
	m.gpu0MClock = clamp(877+(m.rnd.Float64()*6-3), 860, 900)
	// Low-probability "field unavailable" demo (contract §1 /system).
	m.hwTempNull = m.rnd.Float64() < 0.02

	// GPU1 NVIDIA T400 4GB: low util, fan/power permanently null.
	m.gpu1Util = clamp(m.gpu1Util+(3+load*10-m.gpu1Util)*0.3+(m.rnd.Float64()*3-1.5), 0.5, 25)
	m.gpu1Mem = clamp(m.gpu1Mem+(900+load*500-m.gpu1Mem)*0.2+(m.rnd.Float64()*80-40), 400, 3000)
	m.gpu1Temp = clamp(m.gpu1Temp+(42+m.gpu1Util*0.4-m.gpu1Temp)*0.3+(m.rnd.Float64()*1.5-0.75), 35, 60)
	m.gpu1CClock = clamp(1100+m.gpu1Util*0.5+(m.rnd.Float64()*30-15), 900, 1400)

	// CPU: usage follows load.
	cpuTarget := 6 + load*55
	m.cpuPercent = clamp(m.cpuPercent+(cpuTarget-m.cpuPercent)*0.3+(m.rnd.Float64()*5-2.5), 1, 100)

	// RAM: 256GB total, ~90GB wobbling.
	memTarget := 88000 + load*9000
	m.memUsed = clamp(m.memUsed+(memTarget-m.memUsed)*0.15+(m.rnd.Float64()*1600-800), 78000, 130000)
}

func (m *Mock) appendHistoryLocked(now time.Time) {
	sys := m.systemStatusLocked()
	if sys == nil {
		return
	}
	push := func(key string, v *float64) {
		hp := model.HistPoint{TS: now.UnixMilli(), Value: v}
		m.hist[key] = append(m.hist[key], hp)
		if len(m.hist[key]) > historyRingMax {
			m.hist[key] = m.hist[key][len(m.hist[key])-historyRingMax:]
		}
	}
	for _, g := range sys.GPUs {
		switch g.Index {
		case 0:
			push("gpu_util:0", g.Util)
			push("gpu_mem:0", g.MemUsedMB)
		case 1:
			push("gpu_util:1", g.Util)
			push("gpu_mem:1", g.MemUsedMB)
		}
	}
	push("cpu", sys.CPU.Percent)
	push("mem", sys.Mem.Percent)
}

// systemStatusLocked builds the current SystemStatus (contract §0).
func (m *Mock) systemStatusLocked() *model.SystemStatus {
	now := time.Now()
	var temp0 *float64
	if !m.hwTempNull {
		temp0 = f1(m.gpu0Temp)
	}
	gpu0 := model.GPUStatus{
		Index: 0, Name: strPtr("Tesla V100-PCIE-32GB"),
		Util: f1(m.gpu0Util), MemUsedMB: f1(m.gpu0Mem), MemTotalMB: f1(32768),
		TempC: temp0, CoreClockMHZ: f1(m.gpu0CClock), MemClockMHZ: f1(m.gpu0MClock),
		FanPercent: nil, // V100 fan not simulated (Phase 1.5 §7: permanently nil, same as GPU1)
		PowerW:     f1(m.gpu0Power),
	}
	gpu1 := model.GPUStatus{
		Index: 1, Name: strPtr("NVIDIA T400"),
		Util: f1(m.gpu1Util), MemUsedMB: f1(m.gpu1Mem), MemTotalMB: f1(4096),
		TempC: f1(m.gpu1Temp), CoreClockMHZ: f1(m.gpu1CClock), MemClockMHZ: nil,
		FanPercent: nil, // permanently unavailable (contract §1 /system)
		PowerW:     nil, // permanently unavailable
	}
	totalMB := 262144.0 // 256GB
	used := round1(m.memUsed)
	return &model.SystemStatus{
		GPUs: []model.GPUStatus{gpu0, gpu1},
		CPU: model.CPUStatus{
			Name:  strPtr("12th Gen Intel(R) Core(TM) i9-12900K"),
			Cores: intPtr(16), Threads: intPtr(24), Percent: f1(m.cpuPercent),
		},
		Mem: model.MemStatus{
			TotalMB: f1(totalMB), UsedMB: &used,
			AvailableMB: f1(totalMB - m.memUsed),
			Percent:     f1(m.memUsed / totalMB * 100),
		},
		CollectedAt: now.UnixMilli(),
	}
}

func strPtr(s string) *string { return &s }
func intPtr(v int) *int       { return &v }

// ---------------------------------------------------------------------------
// Accessors (collector.Collector + REST state)
// ---------------------------------------------------------------------------

func (m *Mock) EngineStatus() model.EngineStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.engineStatusLocked()
}

// AccountingStatus implements collector.AccountingStatusProvider for demo mode
// (freeze doc §6.2). The mock has no real engine: Connected mirrors the
// simulated online/offline schedule, LastPollAt/LastMetricsAt are the last
// simulation tick, LastError the simulated engine error. EngineURL stays ""
// (no engine is configured in demo mode). The handler overrides Mode with the
// user-facing "demo" vocabulary.
func (m *Mock) AccountingStatus() model.CollectorStatusInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	var lastPoll int64
	if !m.lastTick.IsZero() {
		lastPoll = m.lastTick.UnixMilli()
	}
	return model.CollectorStatusInfo{
		Mode:          m.Name(),
		EngineURL:     "",
		Connected:     m.online,
		LastPollAt:    lastPoll,
		LastMetricsAt: lastPoll,
		LastError:     m.lastError,
	}
}

func (m *Mock) engineStatusLocked() model.EngineStatus {
	st := model.EngineStatus{
		Online: m.online, Name: EngineName,
		Model: strPtr(m.currentModel), Version: strPtr(EngineVersion),
		MaxContext: int64Ptr(MaxContext),
	}
	if m.online {
		st.UptimeS = f1(time.Since(m.onlineSince).Seconds())
		st.StartedAt = int64Ptr(m.onlineSince.UnixMilli())
		running := len(m.active)
		// Slots always report the engine capacity (lead finding B).
		st.Concurrency = &model.Concurrency{Running: running, Slots: maxConcurrentSlots, Queued: len(m.pending)}
		var used int64
		for _, r := range m.active {
			used += r.inputTokens + r.outputDone
		}
		st.KV = &model.KVStatus{Used: used, Capacity: int64Ptr(KVCapacityTokens)}
	} else {
		st.OfflineSince = int64Ptr(m.offlineSince.UnixMilli())
		st.LastError = m.lastError
	}
	return st
}

// engineSigLocked renders the observable engine state that triggers an engine
// event when it changes (contract: 在线/并发/模型变化; uptime is NOT part of
// the signature so it does not fire every second).
func (m *Mock) engineSigLocked() string {
	if !m.online {
		return "off"
	}
	var kvUsed int64
	for _, r := range m.active {
		kvUsed += r.inputTokens + r.outputDone
	}
	return fmt.Sprintf("on|%s|r%d|q%d|kv%d", m.currentModel, len(m.active), len(m.pending), kvUsed/1024)
}

func (m *Mock) RequestList() []model.RequestInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.requestListLocked()
}

// requestListLocked: active + completed within the last 60s (contract §1
// GET /engine/requests). Idle → empty slice.
func (m *Mock) requestListLocked() []model.RequestInfo {
	out := make([]model.RequestInfo, 0, len(m.active)+len(m.recent))
	now := time.Now()
	for _, r := range m.active {
		out = append(out, m.requestInfoLocked(r, now))
	}
	for _, r := range m.recent {
		out = append(out, m.requestInfoLocked(r, now))
	}
	return out
}

func (m *Mock) requestInfoLocked(r *liveReq, now time.Time) model.RequestInfo {
	info := model.RequestInfo{
		ID: r.id, Phase: r.phase, Model: r.model,
		InputTokens: r.inputTokens, CachedTokens: r.cachedTokens,
		StartedAt: r.startedAt.UnixMilli(),
	}
	switch r.phase {
	case model.PhaseWaiting, model.PhasePrefill:
		info.OutputTokens = 0
		info.DecodeTokS = nil
		info.ElapsedMs = now.Sub(r.startedAt).Milliseconds()
	case model.PhaseDecoding:
		info.OutputTokens = r.outputDone
		info.DecodeTokS = f1(r.decodeSpeed * (0.97 + 0.06*m.rnd.Float64()))
		info.ElapsedMs = now.Sub(r.startedAt).Milliseconds()
	case model.PhaseCompleted:
		info.OutputTokens = r.outputDone
		if r.lastReason != nil {
			info.DecodeTokS = f1(r.decodeSpeed)
		}
		info.FinishedAt = int64Ptr(r.finishTime.UnixMilli())
		info.ElapsedMs = r.finishTime.Sub(r.startedAt).Milliseconds()
		info.FinishReason = r.lastReason
	}
	return info
}

func (m *Mock) SystemStatus() *model.SystemStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.systemStatusLocked()
}

func (m *Mock) LiveState() model.LiveState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.liveStateLocked()
}

// liveStateLocked builds the live view (v1.0.3 §5 状态语义):
//   - 离线 → unavailable（—，绝不伪装空闲）;
//   - 在线确认空闲 → decode=0（标签 空闲）;
//   - 仅预填充 → decode=0 + state=prefill（标签 预填充）+ prefill 实际值;
//   - 生成中 → decode = 解码槽位速度之和（并发聚合）。
func (m *Mock) liveStateLocked() model.LiveState {
	if !m.online {
		return model.LiveState{State: model.PhaseUnavailable}
	}
	st := model.LiveState{State: model.PhaseCompleted} // idle-but-online
	// 在线确认有数据：decode 缺省 0（rule G），不是 nil。
	st.DecodeTokS = f1(0)
	if len(m.pending) > 0 {
		st.Queued = intPtr(len(m.pending))
	}
	var decode, prefill float64
	anyDecode, anyPrefill, anyWait := false, false, false
	for _, r := range m.active {
		switch r.phase {
		case model.PhaseDecoding:
			anyDecode = true
			decode += r.decodeSpeed
		case model.PhasePrefill:
			anyPrefill = true
			prefill += r.prefillSpeed
		case model.PhaseWaiting:
			anyWait = true
		}
	}
	switch {
	case anyDecode:
		st.State = model.PhaseDecoding
		st.DecodeTokS = f1(decode)
		if anyPrefill {
			st.PrefillTokS = f1(prefill)
		}
	case anyPrefill:
		st.State = model.PhasePrefill
		st.PrefillTokS = f1(prefill)
	case anyWait:
		st.State = model.PhaseWaiting
	}
	return st
}

// liveSnapshotLocked builds the live block of a throughput event
// (v1.0.3 契约 §2, 与 basalt liveSnapshotLocked 同语义): 修正后的 live
// 快照 + 并发锚（running/queued；未报告 → null）。Caller holds m.mu.
func (m *Mock) liveSnapshotLocked() model.LiveSnapshot {
	live := m.liveStateLocked()
	snap := model.LiveSnapshot{
		State:       live.State,
		DecodeTokS:  live.DecodeTokS,
		PrefillTokS: live.PrefillTokS,
		Queued:      live.Queued,
	}
	if st := m.engineStatusLocked(); st.Concurrency != nil {
		r := st.Concurrency.Running
		snap.Running = &r
	}
	return snap
}

// Today computes today's stats: token fields from the request_log aggregate
// (contract §3.4), average decode speed from the persistent aggregation —
// the SAME sources as the real stack's aggregateToday / REST buildSummary
// (v1.0.5 契约 §7.3 来源统一).
func (m *Mock) Today() model.TodayStats {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.todayLocked()
}

func (m *Mock) todayLocked() model.TodayStats {
	now := time.Now()
	from, to := storage.TodayBounds(now)
	agg, err := m.db.Aggregate(from, to)
	if err != nil {
		return model.TodayStats{}
	}
	stats := model.TodayStats{
		TotalTokens: agg.TotalTokens, InputTokens: agg.InputTokens,
		OutputTokens: agg.OutputTokens, CachedTokens: agg.CachedTokens,
		RequestCount: agg.RequestCount,
	}
	// 平均生成速度与正式栈同口径：持久聚合（usage_hourly Σoutput/Σdecode_ms）。
	// demo 栈 usage_hourly 由 refreshHourlyTx 从同源 request_log 派生，两口径
	// 数值等价（逐桶 int64 截断），统一后消除 demo/正式栈 ≤0.1 的 Round1
	// 边界差。查询失败 → nil（暂不可用，绝不 0 填充）。
	today := now.Format("2006-01-02")
	if hAgg, herr := m.db.UsageHourlyAgg(today, today); herr == nil {
		stats.AvgDecodeTokS = hAgg.WeightedAvgDecodeTokS()
	}
	return stats
}

func (m *Mock) ThroughputWindow(window time.Duration) []model.ThroughputPoint {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.throughputWindowLocked(window)
}

// throughputWindowLocked is ThroughputWindow without the lock (caller holds
// m.mu). Snapshot calls it while holding the lock — sync.Mutex is not
// reentrant, so calling the public method there would self-deadlock.
func (m *Mock) throughputWindowLocked(window time.Duration) []model.ThroughputPoint {
	cutoff := time.Now().Add(-window).UnixMilli()
	var out []model.ThroughputPoint
	for _, p := range m.tpRing {
		if p.TS >= cutoff {
			out = append(out, p)
		}
	}
	if out == nil {
		out = []model.ThroughputPoint{}
	}
	return out
}

func (m *Mock) SystemHistory(metric string, window time.Duration, gpu int) []model.HistPoint {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := metric
	if metric == "gpu_util" || metric == "gpu_mem" {
		key = fmt.Sprintf("%s:%d", metric, gpu)
	}
	cutoff := time.Now().Add(-window).UnixMilli()
	var out []model.HistPoint
	for _, p := range m.hist[key] {
		if p.TS >= cutoff {
			out = append(out, p)
		}
	}
	if out == nil {
		out = []model.HistPoint{}
	}
	return out
}

// Snapshot implements collector.Collector.
func (m *Mock) Snapshot() collector.Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	snap := collector.Snapshot{
		Engine:     m.engineStatusLocked(),
		Requests:   m.requestListLocked(),
		System:     m.systemStatusLocked(),
		Today:      m.todayLocked(),
		Live:       m.liveStateLocked(),
		Throughput: m.throughputWindowLocked(time.Hour),
	}
	if snap.Requests == nil {
		snap.Requests = []model.RequestInfo{}
	}
	return snap
}

func int64Ptr(v int64) *int64 { return &v }
