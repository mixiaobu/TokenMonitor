package metrics

// slots.go — /slots → active-request aggregation (contract §4 槽位复用,
// §2 /slots 实测结构, §9.3 槽位生命周期).
//
// Engine facts:
//   - state ∈ idle | prefill | decoding | preempted (§9.3). Only
//     is_processing=true slots are active; an idle slot keeps residual
//     ctx_used / drafts_* / generated values from its PREVIOUS request —
//     those are meaningless and must never surface (§2 ⚠️).
//   - slot.generated and requests[].output_tokens are the same quantity at
//     different moments (§3-14): slot.generated is the live mirror, the
//     requests[] value is the authoritative completion total.
//   - Slot reuse cannot be reliably attributed to a specific engine request
//     while the request is in flight (slots carry no request id): such rows
//     are marked phase=unavailable rather than force-merged (§4).
//   - accept_pos / accept_hist / hit are null unless console_stats is
//     enabled (§3-17): null → "unsupported" (field omitted), never 0.

import (
	"encoding/json"
	"time"

	"tokenmonitor/internal/model"
)

// slotEntry is one /slots row (§2: 22 fields; only what we need is typed).
type slotEntry struct {
	ID             *int            `json:"id"`
	NCtx           *int64          `json:"n_ctx"`
	IsProcessing   *bool           `json:"is_processing"`
	State          *string         `json:"state"` // idle|prefill|decoding|preempted
	API            *string         `json:"api"`
	Model          *string         `json:"model"`
	TokS           *float64        `json:"tok_s"`
	Generated      *int64          `json:"generated"`
	MaxTokens      *int64          `json:"max_tokens"`
	PromptTokens   *int64          `json:"prompt_tokens"`
	PrefillDone    *int64          `json:"prefill_done"`
	Reused         *int64          `json:"reused"`
	TtftS          *float64        `json:"ttft_s"`
	DraftLen       *float64        `json:"draft_len"`
	CtxUsed        *int64          `json:"ctx_used"` // residual when idle — ignored
	DraftsOffered  *int64          `json:"drafts_offered"`
	DraftsAccepted *int64          `json:"drafts_accepted"`
	Started        *float64        `json:"started"` // epoch seconds of the current request
	Path           *string         `json:"path"`
	PromptMS       *float64        `json:"prompt_ms"`
	AcceptPos      json.RawMessage `json:"accept_pos"` // null → unsupported (§3-17)
	AcceptHist     json.RawMessage `json:"accept_hist"`
	Hit            json.RawMessage `json:"hit"`
}

// buildActiveRequests maps /slots rows onto the active-request view.
//
// Rules:
//   - is_processing=true gates activity; idle slots are dropped entirely
//     (their residual values never leak into the view).
//   - state prefill → PhasePrefill, decoding → PhaseDecoding.
//   - state preempted (KV spilled to RAM) or any other unexpected state on
//     a processing slot → PhaseUnavailable: slot reuse makes reliable
//     request attribution impossible, and §4 forbids force-merging.
//   - is_processing=true with state "idle" is treated as PhaseWaiting
//     (queued-for-slot edge; the engine normally flips state first).
func buildActiveRequests(slots []slotEntry, now time.Time) []model.RequestInfo {
	var out []model.RequestInfo
	for i := range slots {
		s := &slots[i]
		if s.IsProcessing == nil || !*s.IsProcessing {
			continue // inactive: residual values are meaningless (§2 ⚠️)
		}
		ri := model.RequestInfo{
			ID:           slotRequestID(derefInt(s.ID), s.Started),
			Model:        derefString(s.Model),
			StartedAt:    startedMS(s.Started),
			ElapsedMs:    elapsedMS(now, s.Started),
			SlotID:       s.ID,
			DecodeTokS:   s.TokS,
			FirstTokenMs: ttftMs(s.TtftS),
			PrefillMs:    s.PromptMS,
		}
		if s.PromptTokens != nil {
			ri.InputTokens = *s.PromptTokens
		}
		if s.Reused != nil {
			ri.CachedTokens = *s.Reused
		}
		if s.Generated != nil {
			ri.OutputTokens = *s.Generated
		}
		// Draft counters: null when console_stats is off (§3-17) — stay nil,
		// never 0.
		ri.DraftOffered = s.DraftsOffered
		ri.DraftAccepted = s.DraftsAccepted

		switch {
		case s.State != nil && *s.State == "prefill":
			ri.Phase = model.PhasePrefill
		case s.State != nil && *s.State == "decoding":
			ri.Phase = model.PhaseDecoding
		case s.State != nil && *s.State == "preempted":
			// KV evicted to RAM: the request exists but cannot be reliably
			// attributed to a slot-run → mark unavailable, do not merge (§4).
			ri.Phase = model.PhaseUnavailable
		case s.State != nil && *s.State == "idle":
			ri.Phase = model.PhaseWaiting
		default:
			ri.Phase = model.PhaseUnavailable
		}
		out = append(out, ri)
	}
	return out
}

// ttftMs converts ttft_s (seconds) to ms; nil stays nil (no first token yet
// / not reported — never 0).
func ttftMs(s *float64) *float64 {
	if s == nil {
		return nil
	}
	v := *s * 1000
	return &v
}

func derefInt(v *int) int {
	if v == nil {
		return -1
	}
	return *v
}

func derefString(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}
