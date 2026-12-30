package metrics

import (
	"fmt"
	"testing"
)

// reqEntry helpers — sanitized fixtures (test-model / fictional values only).
func f64(v float64) *float64 { return &v }
func i64(v int64) *int64     { return &v }
func iptr(v int) *int        { return &v }
func sptr(v string) *string  { return &v }

func fullEntry(id string, slot int, timeS float64) requestEntry {
	return requestEntry{
		ID:             id,
		Slot:           iptr(slot),
		Time:           f64(timeS),
		DurationS:      f64(2.5),
		Finish:         sptr("stop"),
		PromptTokens:   i64(1000),
		Reused:         i64(400),
		OutputTokens:   i64(120),
		PromptMS:       f64(500),
		DecodeTokS:     f64(48),
		TtftS:          f64(0.25),
		DraftsOffered:  i64(300),
		DraftsAccepted: i64(210),
		DraftLen:       f64(5),
	}
}

func TestBuildRequestRowMapping(t *testing.T) {
	e := fullEntry("r_0007", 2, 1798427900.123)
	row := buildRequestRow(e, "1000-abc123", "test-model")

	if row.ID != "1000-abc123:r_0007" {
		t.Fatalf("ID = %q, want instance-prefixed engine id", row.ID)
	}
	if row.EngineInstanceID != "1000-abc123" {
		t.Fatalf("EngineInstanceID = %q", row.EngineInstanceID)
	}
	if row.Model != "test-model" {
		t.Fatalf("Model = %q", row.Model)
	}
	if row.StartedAt != 1798427900123 {
		t.Fatalf("StartedAt = %d, want time×1000", row.StartedAt)
	}
	if row.DurationMs != 2500 {
		t.Fatalf("DurationMs = %d", row.DurationMs)
	}
	if row.EndedAt == nil || *row.EndedAt != row.StartedAt+2500 {
		t.Fatalf("EndedAt = %v, want StartedAt+duration", row.EndedAt)
	}
	if row.Status != "completed" {
		t.Fatalf("Status = %q", row.Status)
	}
	if row.InputTokens != 1000 || row.OutputTokens != 120 || row.CachedTokens != 400 {
		t.Fatalf("token fields = %+v", row)
	}
	if row.PrefillTokens == nil || *row.PrefillTokens != 600 {
		t.Fatalf("PrefillTokens = %v, want prompt−reused = 600", row.PrefillTokens)
	}
	if row.TotalTokens != 1120 {
		t.Fatalf("TotalTokens = %d", row.TotalTokens)
	}
	if row.DecodeTokS == nil || *row.DecodeTokS != 48 {
		t.Fatalf("DecodeTokS = %v", row.DecodeTokS)
	}
	if row.FinishReason == nil || *row.FinishReason != "stop" {
		t.Fatalf("FinishReason = %v", row.FinishReason)
	}
}

func TestMapFinishTable(t *testing.T) {
	cases := []struct {
		in   *string
		want string
	}{
		{nil, "completed"}, // missing → completed (it IS in the completed ring)
		{sptr("stop"), "completed"},
		{sptr("length"), "completed"},       // max-tokens: a completed request
		{sptr("disconnect"), "interrupted"}, // lead ruling L1: client walked away
		{sptr("room"), "failed"},            // lead ruling L1/L6: engine-side rejection
		{sptr("cancel"), "interrupted"},
		{sptr("cancelled"), "interrupted"},
		{sptr("canceled"), "interrupted"},
		{sptr("aborted"), "interrupted"},
		{sptr("interrupted"), "interrupted"},
		{sptr("error"), "failed"},
		{sptr("failed"), "failed"},
		{sptr("failure"), "failed"},
		{sptr("STOP"), "completed"},         // case-insensitive
		{sptr("weird-reason"), "completed"}, // unknown → completed, raw kept
	}
	for _, tc := range cases {
		got := mapFinish(tc.in)
		if got != tc.want {
			t.Fatalf("mapFinish(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestBuildRequestRowMissingFields(t *testing.T) {
	// Every field absent → null semantics: no fabricated numbers.
	row := buildRequestRow(requestEntry{ID: "r_0001"}, "1000-x", "test-model")
	if row.StartedAt != 0 {
		t.Fatalf("missing time must not fabricate StartedAt, got %d", row.StartedAt)
	}
	if row.EndedAt != nil {
		t.Fatalf("missing time/duration must leave EndedAt nil")
	}
	if row.PrefillTokens != nil {
		t.Fatal("missing prompt/reused must leave PrefillTokens nil, never 0")
	}
	if row.TotalTokens != 0 || row.InputTokens != 0 || row.OutputTokens != 0 {
		t.Fatal("missing token fields must stay zero-valued ints (no fabrication)")
	}
	if row.DecodeTokS != nil || row.FinishReason != nil {
		t.Fatal("missing decode/finish must stay nil")
	}
	if row.Status != "completed" {
		t.Fatalf("Status = %q", row.Status)
	}
}

func TestBuildRequestRowReusedGreaterThanPrompt(t *testing.T) {
	// Engine oddity guard: prefill clamps at 0, never negative.
	e := requestEntry{ID: "r_0002", PromptTokens: i64(10), Reused: i64(50)}
	row := buildRequestRow(e, "1-x", "test-model")
	if row.PrefillTokens == nil || *row.PrefillTokens != 0 {
		t.Fatalf("PrefillTokens = %v, want clamped 0", row.PrefillTokens)
	}
}

func TestRequestTrackerDedup(t *testing.T) {
	var tr requestTracker
	e1 := fullEntry("r_0001", 0, 100.0)
	e2 := fullEntry("r_0002", 0, 200.0)

	rows := tr.update([]requestEntry{e2, e1}, "1-x", "test-model", false)
	if len(rows) != 2 {
		t.Fatalf("first tick rows = %d, want 2", len(rows))
	}
	// Same ring again → nothing new (dedup by id).
	rows = tr.update([]requestEntry{e2, e1}, "1-x", "test-model", false)
	if len(rows) != 0 {
		t.Fatalf("duplicate tick must emit nothing, got %d rows", len(rows))
	}
	// One new completion appended (newest-first ring).
	e3 := fullEntry("r_0003", 0, 300.0)
	rows = tr.update([]requestEntry{e3, e2, e1}, "1-x", "test-model", false)
	if len(rows) != 1 || rows[0].ID != "1-x:r_0003" {
		t.Fatalf("expected only r_0003, got %+v", rows)
	}
}

func TestRequestTrackerIDSpaceReset(t *testing.T) {
	// Server restart: ids recur from r_0001. Without resetIDSpace the
	// post-restart r_0001 would be silently swallowed by the old seen-set.
	var tr requestTracker
	tr.update([]requestEntry{fullEntry("r_0001", 0, 100.0)}, "1-x", "test-model", false)
	rows := tr.update([]requestEntry{fullEntry("r_0001", 0, 900.0)}, "1-x", "test-model", false)
	if len(rows) != 0 {
		t.Fatal("precondition: same id without reset must be deduped")
	}
	rows = tr.update([]requestEntry{fullEntry("r_0001", 0, 900.0)}, "2-x", "test-model", true)
	if len(rows) != 1 || rows[0].ID != "2-x:r_0001" {
		t.Fatalf("resetIDSpace must re-emit recurring ids, got %+v", rows)
	}
	// After the reset tick, dedup applies again.
	rows = tr.update([]requestEntry{fullEntry("r_0001", 0, 900.0)}, "2-x", "test-model", false)
	if len(rows) != 0 {
		t.Fatal("post-reset dedup must apply")
	}
}

func TestRequestTrackerEmptyRingDoesNotResetSeen(t *testing.T) {
	// An empty requests[] tick means "no completions observed", NOT a reset.
	var tr requestTracker
	tr.update([]requestEntry{fullEntry("r_0001", 0, 100.0)}, "1-x", "test-model", false)
	if rows := tr.update(nil, "1-x", "test-model", false); len(rows) != 0 {
		t.Fatal("empty tick must emit nothing")
	}
	if rows := tr.update([]requestEntry{fullEntry("r_0001", 0, 100.0)}, "1-x", "test-model", false); len(rows) != 0 {
		t.Fatal("seen-set must survive an empty tick")
	}
}

func TestRequestTrackerSlotReuse(t *testing.T) {
	// One slot serves many requests: identified by (id, slot, started) —
	// the id is the primary key, so same-slot different-id rows all emit.
	var tr requestTracker
	entries := []requestEntry{
		fullEntry("r_0003", 1, 300.0),
		fullEntry("r_0002", 1, 200.0), // SAME slot as r_0003
		fullEntry("r_0001", 1, 100.0), // SAME slot again
	}
	rows := tr.update(entries, "1-x", "test-model", false)
	if len(rows) != 3 {
		t.Fatalf("slot reuse must not merge requests, got %d rows", len(rows))
	}
	if rows[0].ID != "1-x:r_0003" || rows[1].ID != "1-x:r_0002" || rows[2].ID != "1-x:r_0001" {
		t.Fatalf("order must follow engine newest-first: %+v", rows)
	}
}

func TestRequestTrackerShortRequestLossLimitation(t *testing.T) {
	// LIMITATION (contract §4): the engine ring keeps only the most recent
	// 12 entries. If 15 requests complete within one collection interval,
	// only 12 are observable — the tracker emits exactly what it sees and
	// the engine-side totals delta is used ONLY to detect the loss
	// (Engine.LostRequests), never to fabricate rows. Verified at the
	// engine level in engine_test.go (TestLostRequestsDetection).
	var tr requestTracker
	var entries []requestEntry
	for i := 15; i >= 1; i-- { // newest-first
		entries = append(entries, fullEntry(entryID(i), 0, float64(1000+i)))
	}
	rows := tr.update(entries, "1-x", "test-model", false)
	if len(rows) != 15 {
		t.Fatalf("tracker must emit every observed id, got %d", len(rows))
	}
}

func entryID(n int) string {
	return fmt.Sprintf("r_%04d", n)
}

func TestRequestTrackerEmptyIDSkipped(t *testing.T) {
	var tr requestTracker
	rows := tr.update([]requestEntry{{ID: ""}, fullEntry("r_0001", 0, 1.0)}, "1-x", "test-model", false)
	if len(rows) != 1 {
		t.Fatalf("empty-id entries must be skipped, got %d rows", len(rows))
	}
}

func TestParseReqSeq(t *testing.T) {
	cases := []struct {
		in   string
		want int64
	}{
		{"r_0001", 1},
		{"r_0916", 916},
		{"r_12", 12},
		{"r_123456", 123456},
		{"", 0},
		{"r_", 0},
		{"r_abc", 0},
		{"1000-abc-123:r_0007", 7}, // full row id: seq is the last r_NNNN tail
		{"x_0001", 1},              // trailing digits, whatever the prefix
	}
	for _, tc := range cases {
		if got := parseReqSeq(tc.in); got != tc.want {
			t.Fatalf("parseReqSeq(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestRequestTrackerLastSeq(t *testing.T) {
	var tr requestTracker
	if tr.LastSeq() != 0 {
		t.Fatalf("fresh tracker LastSeq = %d, want 0", tr.LastSeq())
	}
	// Entries arrive newest-first: lastSeq must track the NEWEST id, not the
	// last-iterated one (checkpoint cursor semantics).
	rows := tr.update([]requestEntry{fullEntry("r_0012", 0, 1.0), fullEntry("r_0011", 0, 1.0)}, "1-x", "m", false)
	if len(rows) != 2 || tr.LastSeq() != 12 {
		t.Fatalf("LastSeq = %d after r_0012/r_0011, want 12 (rows=%d)", tr.LastSeq(), len(rows))
	}
	// Id-space reset (server restart) clears the cursor.
	tr.update([]requestEntry{fullEntry("r_0001", 0, 2.0)}, "1-x", "m", true)
	if tr.LastSeq() != 1 {
		t.Fatalf("LastSeq = %d after id-space reset + r_0001, want 1", tr.LastSeq())
	}
}
