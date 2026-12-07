package canary

import (
	"fmt"
	"testing"

	"canarylab/internal/window"
)

func healthy(candReq int) window.Window {
	return window.Window{
		Stable:    window.Stats{Requests: 1000, P95Ms: 29},
		Candidate: window.Stats{Requests: candReq, P95Ms: 29},
	}
}

func TestHealthyLadder(t *testing.T) {
	cfg := DefaultConfig()
	st, d := Start(cfg)
	if st.Status != Running || d.Weight != 1 || d.Message != "Canary started at 1%" {
		t.Fatalf("start = %+v %+v", st, d)
	}
	wantMsgs := map[int]string{
		3: "Promoted to 5%", 6: "Promoted to 25%", 9: "Promoted to 50%", 12: "Promoted to 100%: canary complete",
	}
	wantWeight := map[int]int{3: 5, 6: 25, 9: 50, 12: 100}
	for i := 1; i <= 12; i++ {
		st, d = Evaluate(cfg, st, healthy(300))
		if msg, ok := wantMsgs[i]; ok {
			if d.Action != Promote || d.Message != msg || d.Weight != wantWeight[i] {
				t.Errorf("window %d: %+v, want promote %q to %d", i, d, msg, wantWeight[i])
			}
		} else if d.Action != Hold {
			t.Errorf("window %d: action %s, want hold", i, d.Action)
		}
	}
	if st.Status != Complete {
		t.Errorf("status %s, want complete", st.Status)
	}
	if _, d = Evaluate(cfg, st, healthy(300)); d.Action != None || d.Weight != 100 {
		t.Errorf("after complete: %+v", d)
	}
}

func TestWaitBelowMinRequests(t *testing.T) {
	cfg := DefaultConfig()
	st, _ := Start(cfg)
	w := healthy(199)
	w.Candidate.ErrorRate = 0.5
	w.Candidate.Errors = 99
	got, d := Evaluate(cfg, st, w)
	if d.Action != Wait || got != st || d.Weight != 1 {
		t.Errorf("got %+v %+v, want wait with unchanged state", got, d)
	}
}

func atStep(cfg Config, step int) State { return State{Status: Running, StepIndex: step} }

func TestErrorRateRule(t *testing.T) {
	cfg := DefaultConfig()
	tests := []struct {
		name         string
		stable, cand float64
		want         string
		msg          string
	}{
		{"6.1 vs 0.4", 0.004, 0.061, Rollback, "Rolled back: error rate 6.1% vs 0.4%"},
		{"exactly +1pp", 0.004, 0.014, Hold, ""},
		{"just over", 0.004, 0.0141, Rollback, "Rolled back: error rate 1.4% vs 0.4%"},
	}
	for _, tc := range tests {
		w := healthy(500)
		w.Stable.ErrorRate, w.Candidate.ErrorRate = tc.stable, tc.cand
		st, d := Evaluate(cfg, atStep(cfg, 2), w)
		if d.Action != tc.want || d.Message != tc.msg {
			t.Errorf("%s: %+v", tc.name, d)
		}
		if tc.want == Rollback && (d.Weight != 0 || st.Status != RolledBack) {
			t.Errorf("%s: weight %d status %s", tc.name, d.Weight, st.Status)
		}
	}
}

func TestP95Rule(t *testing.T) {
	cfg := DefaultConfig()
	tests := []struct {
		cand float64
		want string
		msg  string
	}{
		{160, Rollback, "Rolled back: p95 160 ms vs 29 ms"},
		{43, Hold, ""},
		{43.5, Hold, ""}, // exactly 1.5x is not above
	}
	for _, tc := range tests {
		w := healthy(500)
		w.Candidate.P95Ms = tc.cand
		_, d := Evaluate(cfg, atStep(cfg, 2), w)
		if d.Action != tc.want || d.Message != tc.msg {
			t.Errorf("p95 %v: %+v", tc.cand, d)
		}
	}
	// No stable traffic: nothing to compare against.
	w := healthy(500)
	w.Stable = window.Stats{}
	w.Candidate.P95Ms = 500
	if _, d := Evaluate(cfg, atStep(cfg, 2), w); d.Action != Hold {
		t.Errorf("no stable requests: %+v", d)
	}
}

func TestTerminalStatesIgnoreWindows(t *testing.T) {
	cfg := DefaultConfig()
	bad := healthy(500)
	bad.Candidate.ErrorRate = 0.5
	rolled, _ := Evaluate(cfg, atStep(cfg, 1), bad)
	aborted, d := Abort(atStep(cfg, 1))
	if aborted.Status != Aborted || d.Weight != 0 || d.Action != None {
		t.Errorf("abort = %+v %+v", aborted, d)
	}
	for i, st := range []State{rolled, aborted, {Status: Idle}} {
		got, d := Evaluate(cfg, st, bad)
		if d.Action != None || d.Weight != 0 || got != st {
			t.Errorf("case %d: %+v %+v", i, got, d)
		}
	}
}

func TestEvaluateTable(t *testing.T) { // guards message formatting at other steps
	cfg := DefaultConfig()
	for step, want := range []string{"5%", "25%", "50%", "100%: canary complete"} {
		st := State{Status: Running, StepIndex: step, Held: cfg.HoldWindows - 1}
		_, d := Evaluate(cfg, st, healthy(300))
		if d.Message != fmt.Sprintf("Promoted to %s", want) {
			t.Errorf("step %d: %q", step, d.Message)
		}
	}
}
