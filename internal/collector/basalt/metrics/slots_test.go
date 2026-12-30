package metrics

import (
	"testing"
	"time"

	"tokenmonitor/internal/model"
)

func TestBuildActiveRequestsGating(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 10, 0, time.UTC)

	idle := slotEntry{
		ID: iptr(0), IsProcessing: model.B(false), State: sptr("idle"),
		// Residual values from the PREVIOUS request (§2 ⚠️): idle slots keep
		// ctx_used / drafts_* / generated — they must never surface.
		Generated: i64(999), CtxUsed: i64(4096),
		DraftsOffered: i64(100), DraftsAccepted: i64(50),
		TokS: f64(120), PromptTokens: i64(5000),
	}
	missingFlag := slotEntry{ID: iptr(1), State: sptr("decoding")} // is_processing absent
	active := slotEntry{
		ID: iptr(2), IsProcessing: model.B(true), State: sptr("decoding"),
		Generated: i64(77), PromptTokens: i64(300), Reused: i64(100),
		TokS: f64(66.5), TtftS: f64(0.25), Started: f64(1767268805), // 5s before testNow (1767268810)
		Model: sptr("test-model"),
	}

	got := buildActiveRequests([]slotEntry{idle, missingFlag, active}, now)
	if len(got) != 1 {
		t.Fatalf("only is_processing=true slots may be active, got %d", len(got))
	}
	ri := got[0]
	if ri.SlotID == nil || *ri.SlotID != 2 {
		t.Fatalf("SlotID = %v", ri.SlotID)
	}
	if ri.Phase != model.PhaseDecoding {
		t.Fatalf("Phase = %q, want decoding", ri.Phase)
	}
	if ri.Model != "test-model" {
		t.Fatalf("Model = %q", ri.Model)
	}
	if ri.InputTokens != 300 || ri.CachedTokens != 100 || ri.OutputTokens != 77 {
		t.Fatalf("token fields = %+v", ri)
	}
	if ri.DecodeTokS == nil || *ri.DecodeTokS != 66.5 {
		t.Fatalf("DecodeTokS = %v", ri.DecodeTokS)
	}
	if ri.FirstTokenMs == nil || *ri.FirstTokenMs != 250 {
		t.Fatalf("FirstTokenMs = %v, want ttft_s×1000 = 250", ri.FirstTokenMs)
	}
	if ri.StartedAt != 1767268805000 {
		t.Fatalf("StartedAt = %d", ri.StartedAt)
	}
	if ri.ElapsedMs != 5000 {
		t.Fatalf("ElapsedMs = %d, want 5000 (now−started)", ri.ElapsedMs)
	}
	if ri.ID != "slot-2:1767268805" {
		t.Fatalf("ID = %q", ri.ID)
	}
	// Draft counters absent (console_stats off) → nil, never 0 (§3-17).
	if ri.DraftOffered != nil || ri.DraftAccepted != nil {
		t.Fatal("absent draft counters must stay nil")
	}
}

func TestBuildActiveRequestsPhaseTable(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		state string
		want  model.Phase
	}{
		{"prefill", model.PhasePrefill},
		{"decoding", model.PhaseDecoding},
		// preempted = KV spilled to RAM: the request exists but cannot be
		// reliably attributed to a slot-run → unavailable, never force-merged.
		{"preempted", model.PhaseUnavailable},
		// processing with state still "idle" = queued-for-slot edge.
		{"idle", model.PhaseWaiting},
		{"something-new", model.PhaseUnavailable},
		{"", model.PhaseUnavailable},
	}
	for _, tc := range cases {
		t.Run("state="+tc.state, func(t *testing.T) {
			s := []slotEntry{{ID: iptr(0), IsProcessing: model.B(true), State: sptr(tc.state)}}
			got := buildActiveRequests(s, now)
			if len(got) != 1 {
				t.Fatalf("len = %d", len(got))
			}
			if got[0].Phase != tc.want {
				t.Fatalf("phase = %q, want %q", got[0].Phase, tc.want)
			}
		})
	}
}

func TestBuildActiveRequestsNilSemantics(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	// A processing slot with no ttft / no model / no started: nils stay nil.
	s := []slotEntry{{ID: iptr(0), IsProcessing: model.B(true), State: sptr("decoding")}}
	got := buildActiveRequests(s, now)
	if len(got) != 1 {
		t.Fatalf("len = %d", len(got))
	}
	ri := got[0]
	if ri.FirstTokenMs != nil || ri.PrefillMs != nil || ri.DecodeTokS != nil {
		t.Fatalf("absent float fields must stay nil: %+v", ri)
	}
	if ri.StartedAt != 0 || ri.ElapsedMs != 0 {
		t.Fatalf("absent started must not fabricate timestamps: %+v", ri)
	}
	if ri.ID != "slot-0:0" {
		t.Fatalf("ID = %q", ri.ID)
	}
}

func TestBuildActiveRequestsOrderPreserved(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	s := []slotEntry{
		{ID: iptr(0), IsProcessing: model.B(true), State: sptr("decoding")},
		{ID: iptr(1), IsProcessing: model.B(false), State: sptr("idle")},
		{ID: iptr(2), IsProcessing: model.B(true), State: sptr("prefill")},
	}
	got := buildActiveRequests(s, now)
	if len(got) != 2 || *got[0].SlotID != 0 || *got[1].SlotID != 2 {
		t.Fatalf("slot order must be preserved: %+v", got)
	}
}

func TestBuildActiveRequestsEmpty(t *testing.T) {
	now := time.Now()
	if got := buildActiveRequests(nil, now); len(got) != 0 {
		t.Fatalf("empty input = %+v", got)
	}
}
