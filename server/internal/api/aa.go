package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"canarylab/internal/abtest"
	"canarylab/internal/router"
)

func (s *Server) abAA(w http.ResponseWriter, r *http.Request) {
	p := newParser(r)
	runs := p.integer("runs", 1, 100, 20)
	rate := p.prob("p", 0.98, 0.10)
	weight := p.integer("weight", 1, 99, 50)
	if p.done(w) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopAALocked()
	s.stopCanaryLocked()
	ctx, cancel := context.WithCancel(context.Background())
	s.aaCancel = cancel
	s.cfg.Tracker.StartAA(runs)
	s.aaWG.Add(1)
	go func() {
		defer s.aaWG.Done()
		s.runAA(ctx, runs, rate, weight)
	}()
	s.log("A/A: %d runs at p %g, weight %d%%", runs, rate, weight)
	writeJSON(w, http.StatusOK, s.abSnapshot())
}

// runAA runs experiments back to back with pA = pB. Each one needs load to reach its sample size.
func (s *Server) runAA(ctx context.Context, runs int, rate float64, weight int) {
	stamp := s.cfg.Now().UnixMilli()
	for k := 1; k <= runs; k++ {
		s.mu.Lock()
		if ctx.Err() != nil { // cancelled while waiting for the lock
			s.mu.Unlock()
			return
		}
		id := fmt.Sprintf("aa-%d-%d", stamp, k)
		for s.usedIDs[id] { // a second A/A started in the same millisecond must not reuse ids
			stamp++
			id = fmt.Sprintf("aa-%d-%d", stamp, k)
		}
		s.usedIDs[id] = true
		// Table first, tracker second: see abStart.
		s.cfg.Router.SetTable(router.Table{Mode: router.ModeAB, Weight: weight, ExperimentID: id, Split: "user"})
		if err := s.cfg.Tracker.Start(abtest.Config{ID: id, Weight: weight, PA: rate, PB: rate, Split: "user"}); err != nil {
			s.mu.Unlock()
			s.log("A/A stopped: %v", err)
			return
		}
		s.mu.Unlock()

		for s.cfg.Tracker.Status() != abtest.Done {
			select {
			case <-ctx.Done():
				return
			case <-time.After(s.cfg.AAPoll):
			}
		}
		snap := s.cfg.Tracker.Snapshot()
		s.mu.Lock()
		if ctx.Err() != nil {
			s.mu.Unlock()
			return
		}
		s.cfg.Tracker.FinishRun()
		s.mu.Unlock()
		s.log("A/A run %d of %d: peek %s, fixed %s", k, runs, orNone(snap.PeekVerdict), snap.FixedVerdict)
	}
	aa := s.cfg.Tracker.Snapshot().AA
	s.log("A/A done: peeking %d of %d false winners, fixed N %d of %d", aa.PeekFalseWinners, aa.RunsDone, aa.FixedFalseWinners, aa.RunsDone)
}

func orNone(v string) string {
	if v == "" {
		return "none"
	}
	return v
}
