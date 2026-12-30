package metrics

// requests.go — requests[] ring-window diff (contract §4 请求识别与短请求,
// §2 /metrics 关键节, §9.2 requests 节).
//
// Engine facts:
//   - requests[] is a ring buffer of the MOST RECENT 12 completed requests,
//     newest first, ids "r_NNNN" monotonically increasing per server process.
//   - LIMITATION (must stay documented, contract §4): when more than 12
//     requests complete within one collection interval, the older ones are
//     evicted from the engine ring before we can observe them and are
//     permanently lost. Do NOT assume per-second polling captures every
//     historical request. The engine-side totals.requests delta is used only
//     to DETECT such loss (Engine.LostRequests), never to fabricate rows.
//   - Slot reuse: a slot serves many requests over time; a request is
//     identified by (id, slot, started-time) — the id is the primary key,
//     the instance prefix keeps ids unique across restarts (r_0001 recurs).

import (
	"strconv"
	"strings"
	"time"

	"tokenmonitor/internal/storage"
)

// requestEntry is one completed-request record of requests[] (§2 实测结构).
// Every field is a pointer: missing → null semantics, never 0.
type requestEntry struct {
	ID             string   `json:"id"`
	Slot           *int     `json:"slot"`
	Time           *float64 `json:"time"` // start epoch seconds (fractional)
	DurationS      *float64 `json:"duration_s"`
	Finish         *string  `json:"finish"` // e.g. "stop"
	PromptTokens   *int64   `json:"prompt_tokens"`
	Reused         *int64   `json:"reused"`
	OutputTokens   *int64   `json:"output_tokens"`
	PromptMS       *float64 `json:"prompt_ms"` // ms, NEW-read tokens only (§3-9)
	DecodeTokS     *float64 `json:"decode_tok_s"`
	TtftS          *float64 `json:"ttft_s"`
	DraftsOffered  *int64   `json:"drafts_offered"`
	DraftsAccepted *int64   `json:"drafts_accepted"`
	DraftLen       *float64 `json:"draft_len"`
}

// requestTracker diffs the requests[] ring across ticks.
type requestTracker struct {
	// seen holds request ids already emitted for the CURRENT id-space.
	// The id-space restarts at r_0001 on a server-process restart and on a
	// new instance anchor, so the set is dropped then (contract §4 ①③).
	seen map[string]struct{}

	// lastSeq is the numeric sequence of the newest request id observed in
	// the current id-space (r_NNNN → NNNN; 0 when none). The collector's
	// checkpoint persists it as the request_log cursor.
	lastSeq int64
}

// LastSeq returns the newest observed request sequence (0 when none).
func (t *requestTracker) LastSeq() int64 { return t.lastSeq }

// update emits rows for every not-yet-seen request id. entries arrive
// newest-first (engine order); rows are returned in that same order.
//
// resetIDSpace drops the seen-set: the engine restarted (server restart via
// `started`, or a new totals.since anchor) and ids will recur from r_0001.
// Without this, post-restart r_0001..r_0012 would be silently ignored.
func (t *requestTracker) update(entries []requestEntry, instanceID, modelName string, resetIDSpace bool) []storage.RequestLogRow {
	if resetIDSpace {
		// Server restart / new instance anchor: ids recur from r_0001, the
		// old seen-set must not swallow them. (An empty requests[] alone is
		// NOT a reset — it just means no completions were observed.)
		t.seen = nil
		t.lastSeq = 0
	}
	if len(entries) == 0 {
		return nil
	}
	// Entries arrive newest-first: the first id-bearing entry carries the
	// newest sequence of this tick.
	for i := range entries {
		if entries[i].ID != "" {
			t.lastSeq = parseReqSeq(entries[i].ID)
			break
		}
	}
	var rows []storage.RequestLogRow
	for i := range entries {
		e := entries[i]
		if e.ID == "" {
			continue
		}
		if _, dup := t.seen[e.ID]; dup {
			continue // already committed in an earlier tick
		}
		if t.seen == nil {
			t.seen = map[string]struct{}{}
		}
		t.seen[e.ID] = struct{}{}
		rows = append(rows, buildRequestRow(e, instanceID, modelName))
	}
	return rows
}

// buildRequestRow maps one completed request onto storage.RequestLogRow
// (contract §4 持久化 mapping, field-for-field).
//
// Id uniqueness (lead ruling): the instance anchor is
// "<since>-<commit>-<started>". Per §3-8 a SERVER restart keeps totals.since
// at the earliest archived value with the same commit, but moves the top-level
// `started` — so the anchor moves and post-restart r_0001 gets a fresh,
// collision-free row id. An ENGINE-process restart (gaps.engine_start change)
// does not reset the requests[] id space at all (§3-8 / Agent A source
// analysis), so the anchor correctly stays put there. The tracker's
// resetIDSpace re-emission on server restart is then idempotent-safe.
func buildRequestRow(e requestEntry, instanceID, modelName string) storage.RequestLogRow {
	row := storage.RequestLogRow{
		ID:               instanceID + ":" + e.ID, // instance-prefixed: r_0001 recurs across restarts
		EngineInstanceID: instanceID,
		Model:            modelName,
	}
	// StartedAt = time × 1000 (epoch s → ms, fractional seconds kept).
	if e.Time != nil {
		row.StartedAt = int64(*e.Time * 1000)
	}
	if e.DurationS != nil {
		row.DurationMs = int64(*e.DurationS * 1000)
		if e.Time != nil {
			ended := row.StartedAt + int64(*e.DurationS*1000)
			row.EndedAt = &ended
		}
	}
	row.Status = mapFinish(e.Finish)
	if e.PromptTokens != nil {
		row.InputTokens = *e.PromptTokens
	}
	if e.OutputTokens != nil {
		row.OutputTokens = *e.OutputTokens
	}
	if e.Reused != nil {
		row.CachedTokens = *e.Reused
	}
	// PrefillTokens = prompt − reused (DERIVED, contract §3.3: not truth).
	// Only when both operands are reported; clamped at 0 against engine
	// oddities (reused > prompt would mean a negative prefill).
	if e.PromptTokens != nil && e.Reused != nil {
		p := *e.PromptTokens - *e.Reused
		if p < 0 {
			p = 0
		}
		row.PrefillTokens = &p
	}
	row.TotalTokens = row.InputTokens + row.OutputTokens
	row.DecodeTokS = e.DecodeTokS
	if e.Finish != nil {
		f := *e.Finish
		row.FinishReason = &f
	}
	return row
}

// mapFinish maps the engine finish reason onto the storage status vocabulary
// (contract §4: completed / interrupted / failed). Unknown or missing finish
// → completed (the request DID complete — it sits in the completed ring);
// the raw reason is preserved in FinishReason for audit.
//
// Lead rulings (audit-phase3-basalt.md L1/L6): "disconnect" (client walked
// away) maps to interrupted — the request did not complete successfully;
// "room" (batch full, engine-side rejection) maps to failed. Engine finish
// vocabulary: {stop, length, cancel, error, room} + disconnect (service
// layer); length stays completed (max-tokens completion).
func mapFinish(f *string) string {
	if f == nil {
		return "completed"
	}
	switch strings.ToLower(*f) {
	case "stop":
		return "completed"
	case "cancel", "cancelled", "canceled", "aborted", "interrupted", "disconnect":
		return "interrupted"
	case "error", "failed", "failure", "room":
		return "failed"
	default:
		return "completed"
	}
}

// parseReqSeq extracts the numeric sequence from a request id ("r_NNNN" →
// NNNN; audit §3.2 id-space). Returns 0 when the id carries no digits.
func parseReqSeq(id string) int64 {
	i := len(id)
	for i > 0 && id[i-1] >= '0' && id[i-1] <= '9' {
		i--
	}
	if i == len(id) {
		return 0
	}
	n, err := strconv.ParseInt(id[i:], 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// ---------------------------------------------------------------------------
// Active-request building from /slots lives in slots.go; the helpers below
// are shared timestamp/id utilities.
// ---------------------------------------------------------------------------

// slotRequestID builds a provisional id for an in-flight request: slots do
// not carry the engine request id (r_NNNN) until completion, so the active
// view keys on (slot, started). The id is display-only — completion rows use
// the engine id with the instance prefix.
func slotRequestID(slotID int, started *float64) string {
	s := "0"
	if started != nil {
		s = strconv.FormatInt(int64(*started), 10)
	}
	return "slot-" + strconv.Itoa(slotID) + ":" + s
}

// startedMS converts an engine epoch-seconds timestamp to unix ms.
func startedMS(t *float64) int64 {
	if t == nil {
		return 0
	}
	return int64(*t * 1000)
}

// elapsedMS computes (now − started) in ms, clamped at 0 against clock skew.
func elapsedMS(now time.Time, started *float64) int64 {
	if started == nil {
		return 0
	}
	ms := now.UnixMilli() - int64(*started*1000)
	if ms < 0 {
		return 0
	}
	return ms
}
