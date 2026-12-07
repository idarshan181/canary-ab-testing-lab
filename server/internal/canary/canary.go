// Package canary is the promotion rule as a pure function of the config, state and a closed window.
package canary

import (
	"fmt"

	"canarylab/internal/window"
)

// Status values.
const (
	Idle       = "idle"
	Running    = "running"
	Complete   = "complete"
	RolledBack = "rolled_back"
	Aborted    = "aborted"
)

// Action values.
const (
	None     = "none"
	Wait     = "wait"
	Hold     = "hold"
	Promote  = "promote"
	Rollback = "rollback"
)

// Config is the rule's tunables.
type Config struct {
	Ladder      []int
	HoldWindows int
	MinRequests int
	ErrMargin   float64 // candidate error rate may exceed stable by this much (0.01 = 1 pp)
	P95Factor   float64 // candidate p95 may be this many times stable p95
}

// DefaultConfig is the ladder 1, 5, 25, 50, 100 with 3 windows per step.
func DefaultConfig() Config {
	return Config{Ladder: []int{1, 5, 25, 50, 100}, HoldWindows: 3, MinRequests: 200, ErrMargin: 0.01, P95Factor: 1.5}
}

// State is the canary's progress.
type State struct {
	Status    string `json:"status"`
	StepIndex int    `json:"stepIndex"`
	Held      int    `json:"held"`
}

// Decision is what Evaluate did with a window and the candidate weight that results.
type Decision struct {
	Action  string
	Weight  int
	Message string
}

// weight is the candidate weight a state implies.
func weight(cfg Config, st State) int {
	switch st.Status {
	case Running:
		return cfg.Ladder[st.StepIndex]
	case Complete:
		return 100
	}
	return 0
}

// Start returns the running state at the first ladder step.
func Start(cfg Config) (State, Decision) {
	st := State{Status: Running}
	w := weight(cfg, st)
	return st, Decision{Action: Promote, Weight: w, Message: fmt.Sprintf("Canary started at %d%%", w)}
}

// Abort stops the canary and sends all traffic to stable.
func Abort(st State) (State, Decision) {
	st.Status = Aborted
	return st, Decision{Action: None, Weight: 0, Message: "Canary aborted"}
}

// epsilon absorbs float error so a gap of exactly ErrMargin is not a rollback (rates like 0.004+0.01).
const epsilon = 1e-9

// Evaluate applies one closed window. Only a running canary acts; other states return None.
func Evaluate(cfg Config, st State, w window.Window) (State, Decision) {
	if st.Status != Running {
		return st, Decision{Action: None, Weight: weight(cfg, st)}
	}
	cur := weight(cfg, st)
	c, s := w.Candidate, w.Stable
	// Too little candidate traffic to judge: neither count the window nor roll back.
	if c.Requests < cfg.MinRequests {
		return st, Decision{Action: Wait, Weight: cur}
	}
	if c.ErrorRate > s.ErrorRate+cfg.ErrMargin+epsilon {
		st.Status = RolledBack
		return st, Decision{Action: Rollback, Message: fmt.Sprintf("Rolled back: error rate %.1f%% vs %.1f%%", c.ErrorRate*100, s.ErrorRate*100)}
	}
	if s.Requests > 0 && c.P95Ms > cfg.P95Factor*s.P95Ms {
		st.Status = RolledBack
		return st, Decision{Action: Rollback, Message: fmt.Sprintf("Rolled back: p95 %.0f ms vs %.0f ms", c.P95Ms, s.P95Ms)}
	}
	st.Held++
	if st.Held < cfg.HoldWindows {
		return st, Decision{Action: Hold, Weight: cur}
	}
	st.Held = 0
	st.StepIndex++
	if st.StepIndex == len(cfg.Ladder)-1 {
		st.Status = Complete
	}
	next := cfg.Ladder[st.StepIndex]
	msg := fmt.Sprintf("Promoted to %d%%", next)
	if st.Status == Complete {
		msg += ": canary complete"
	}
	return st, Decision{Action: Promote, Weight: next, Message: msg}
}
