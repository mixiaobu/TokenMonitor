package metrics

import "testing"

func TestCounterFieldTable(t *testing.T) {
	type step struct {
		name      string
		value     float64
		ok        bool // field present in JSON
		wantDelta float64
		wantReset bool
		wantKnown bool
		wantBase  float64
	}
	cases := []struct {
		name  string
		steps []step
	}{
		{
			name: "first observation establishes baseline, zero delta",
			steps: []step{
				{"first", 1000, true, 0, false, true, 1000},
			},
		},
		{
			name: "monotonic growth (baseline tracks the last accepted value)",
			steps: []step{
				{"seed", 100, true, 0, false, true, 100},
				{"grow", 250, true, 150, false, true, 250},
				{"grow again", 300, true, 50, false, true, 300},
			},
		},
		{
			name: "decrease is a reset, not negative delta (totals-reset / archive restore)",
			steps: []step{
				{"seed", 100, true, 0, false, true, 100},
				{"reset", 20, true, 0, true, true, 20},
				{"grow after reset", 45, true, 25, false, true, 45},
			},
		},
		{
			name: "missing field is null semantics, never 0 and never a delta",
			steps: []step{
				{"seed", 500, true, 0, false, true, 500},
				{"missing", 0, false, 0, false, true, 500},
				{"reappears higher", 700, true, 200, false, true, 700},
			},
		},
		{
			name: "never-seen field stays unknown on missing input",
			steps: []step{
				{"missing first", 0, false, 0, false, false, 0},
			},
		},
		{
			name: "same value yields zero delta, no reset",
			steps: []step{
				{"seed", 77, true, 0, false, true, 77},
				{"same", 77, true, 0, false, true, 77},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var f counterField
			for _, s := range tc.steps {
				delta, reset := f.update(s.value, s.ok)
				if delta != s.wantDelta {
					t.Fatalf("step %s: delta=%v want %v", s.name, delta, s.wantDelta)
				}
				if reset != s.wantReset {
					t.Fatalf("step %s: reset=%v want %v", s.name, reset, s.wantReset)
				}
				if f.known != s.wantKnown {
					t.Fatalf("step %s: known=%v want %v", s.name, f.known, s.wantKnown)
				}
				if f.baseline != s.wantBase {
					t.Fatalf("step %s: baseline=%v want %v", s.name, f.baseline, s.wantBase)
				}
			}
		})
	}
}

func TestCounterSetNilTotals(t *testing.T) {
	var cs counterSet
	d := cs.update(nil)
	if d != (counterDeltas{}) {
		t.Fatalf("nil totals must yield zero deltas, got %+v", d)
	}
	if cs.requests.known || cs.prompt.known {
		t.Fatal("nil totals must not make any field known")
	}
}

func TestCounterSetMissingFields(t *testing.T) {
	// totals present but every field absent → all deltas zero, nothing known.
	cs := counterSet{}
	d := cs.update(&totalsSection{})
	if d != (counterDeltas{}) {
		t.Fatalf("all-missing totals must yield zero deltas, got %+v", d)
	}
	if d.RequestsSet {
		t.Fatal("RequestsSet must be false when totals.requests is absent")
	}
}

func TestCounterSetPartialFields(t *testing.T) {
	// §3-17 style: some fields absent (unsupported engine) — absent fields
	// must never contribute deltas.
	cs := counterSet{}
	p, r := 42.0, 7.0
	d := cs.update(&totalsSection{
		Requests: &p,
		Prompt:   &r,
		// reused/written/prompt_ms/decode_ms absent
	})
	if d.Requests != 0 || d.Prompt != 0 {
		t.Fatalf("first observation must yield zero deltas, got %+v", d)
	}
	if !d.RequestsSet {
		t.Fatal("RequestsSet must be true when totals.requests is reported")
	}
	p2 := 60.0
	d = cs.update(&totalsSection{
		Requests: &p2,
		// prompt absent this time
	})
	if d.Requests != 18 {
		t.Fatalf("requests delta = %v want 18", d.Requests)
	}
	if d.Prompt != 0 || d.PromptMS != 0 {
		t.Fatalf("absent prompt must yield zero delta, got %+v", d)
	}
}

func TestCounterSetResetDetection(t *testing.T) {
	// /api/totals-reset: every counter drops → AnyReset, zero deltas.
	cs := counterSet{}
	p := 1000.0
	cs.update(&totalsSection{Requests: &p, Prompt: &p, Written: &p})
	p2 := 5.0
	d := cs.update(&totalsSection{Requests: &p2, Prompt: &p2, Written: &p2})
	if !d.AnyReset {
		t.Fatal("counter drop must be reported as a reset")
	}
	if d.Requests != 0 || d.Prompt != 0 || d.Written != 0 {
		t.Fatalf("reset must yield zero deltas, got %+v", d)
	}
	// growth after the reset diffs against the NEW baseline.
	p3 := 30.0
	d = cs.update(&totalsSection{Requests: &p3})
	if d.Requests != 25 || d.AnyReset {
		t.Fatalf("post-reset delta = %+v, want Requests=25 AnyReset=false", d)
	}
}
