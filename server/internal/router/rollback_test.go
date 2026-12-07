package router

import (
	"math/rand/v2"
	"testing"
	"time"

	"canarylab/internal/canary"
)

// Test 22: 5% candidate errors at the 25% step trip the rollback on the first window.
func TestCanaryRollbackEndToEnd(t *testing.T) {
	f := newFixture(t, rand.Float64, 20) // every 20th candidate request fails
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
