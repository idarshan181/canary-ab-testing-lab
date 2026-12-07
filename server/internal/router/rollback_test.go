package router

import (
	"testing"
	"time"

	"canarylab/internal/canary"
)

// Test 22: 5% candidate errors at the 25% step trip the rollback on the first window.
func TestCanaryRollbackEndToEnd(t *testing.T) {
	// Scripted: every 4th request goes to B (0.1 < 0.25), so B gets 1,000 of 4,000.
	i := 0
	pattern := []float64{0.1, 0.5, 0.6, 0.9}
	f := newFixture(t, func() float64 { i++; return pattern[i%4] }, 20) // every 20th candidate request fails
	f.r.SetTable(Table{Mode: "canary", Weight: 25})
	cfg := canary.DefaultConfig()
	st := canary.State{Status: canary.Running, StepIndex: 2}
	for i := 0; i < 4000; i++ {
		f.do("GET", "/", nil)
	}
	w := f.win.Close(time.Now())
	if w.Candidate.Requests < cfg.MinRequests {
		t.Fatalf("candidate requests %d", w.Candidate.Requests)
	}
	st, d := canary.Evaluate(cfg, st, w)
	if d.Action != canary.Rollback || d.Weight != 0 || st.Status != canary.RolledBack {
		t.Errorf("decision %+v state %+v (candidate %+v)", d, st, w.Candidate)
	}
}
