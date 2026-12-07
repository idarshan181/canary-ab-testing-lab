// Package abtest tracks one A/B experiment: counters, periodic looks, the peek and fixed verdicts,
// and the A/A false-winner tally.
package abtest

import (
	"errors"
	"sync"

	"canarylab/internal/stats"
)

// Status values.
const (
	Idle    = "idle"
	Running = "running"
	Done    = "done"
)

const (
	lookEvery = 100  // total exposures between looks
	minArm    = 100  // users each variant needs before the first look
	mde       = 0.02 // absolute lift the experiment is sized to detect
	power     = 0.8
)

// Config starts an experiment.
type Config struct {
	ID     string
	Weight int
	PA, PB float64 // true conversion rates the load generator uses; PA also sizes the test
	Split  string
}

// AATally is the A/A runner's bookkeeping, nested in Snapshot as the "aa" block.
type AATally struct {
	Running           bool `json:"running"`
	RunsWanted        int  `json:"runsWanted"`
	RunsDone          int  `json:"runsDone"`
	PeekFalseWinners  int  `json:"peekFalseWinners"`
	FixedFalseWinners int  `json:"fixedFalseWinners"`
}

// Snapshot is the "ab" block of GET /api/metrics.
type Snapshot struct {
	ExperimentID string  `json:"experimentId"`
	Status       string  `json:"status"`
	Weight       int     `json:"weight"`
	Split        string  `json:"split"`
	PA           float64 `json:"pA"`
	PB           float64 `json:"pB"`
	Peeking      bool    `json:"peeking"`
	NA           int     `json:"nA"`
	XA           int     `json:"xA"`
	NB           int     `json:"nB"`
	XB           int     `json:"xB"`
	RateA        float64 `json:"rateA"`
	RateB        float64 `json:"rateB"`
	Lift         float64 `json:"lift"`
	Z            float64 `json:"z"`
	P            float64 `json:"p"`
	CILow        float64 `json:"ciLow"`
	CIHigh       float64 `json:"ciHigh"`
	RequiredN    int     `json:"requiredN"`
	Verdict      string  `json:"verdict"`
	PeekVerdict  string  `json:"peekVerdict"`
	FixedVerdict string  `json:"fixedVerdict"`
	AA           AATally `json:"aa"`
	Looks        int     `json:"-"` // looks taken so far; for tests and the log
}

// Tracker is the experiment state. Safe for concurrent use.
type Tracker struct {
	mu        sync.Mutex
	onVerdict func(experimentID, verdict string)

	cfg            Config
	status         string
	peeking        bool
	nA, xA, nB, xB int
	requiredN      int
	looks          int
	peekVerdict    string
	fixedVerdict   string
	shown          string // last displayed verdict, to publish only changes
	recorded       bool   // this run is already in the A/A tally
	aa             AATally
}

// New returns an idle Tracker. onVerdict (may be nil) is called each time the displayed verdict changes.
// It runs while the tracker's lock is held, so events keep their order: it must not block
// (events.Hub.Publish never does, it drops for a full subscriber) and must not call the Tracker.
func New(onVerdict func(experimentID, verdict string)) *Tracker {
	return &Tracker{onVerdict: onVerdict, status: Idle, shown: stats.NotEnoughData, requiredN: stats.RequiredN(0.10, mde, stats.Alpha, power)}
}

// do runs f under the lock, then publishes a verdict change if the displayed verdict moved.
func (t *Tracker) do(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	f()
	if v := t.displayed(); v != t.shown {
		t.shown = v
		if t.onVerdict != nil {
			t.onVerdict(t.cfg.ID, v)
		}
	}
}

func (t *Tracker) displayed() string {
	switch {
	case t.peeking && t.peekVerdict != "":
		return t.peekVerdict
	case t.fixedVerdict != "":
		return t.fixedVerdict
	}
	return stats.NotEnoughData
}

// Start resets the counters for a new experiment and sets it running. Peeking and the A/A tally are kept.
// It returns an error, changing nothing, for weight outside 1..99, PA outside (0, 0.98] or PB outside (0, 1).
func (t *Tracker) Start(cfg Config) error {
	switch {
	case cfg.Weight < 1 || cfg.Weight > 99:
		return errors.New("weight must be between 1 and 99")
	case cfg.PA <= 0 || cfg.PA > 0.98:
		return errors.New("pA must be above 0 and at most 0.98")
	case cfg.PB < 0 || cfg.PB > 1:
		return errors.New("pB must be between 0 and 1")
	}
	t.do(func() {
		t.cfg = cfg
		t.status = Running
		t.nA, t.xA, t.nB, t.xB, t.looks = 0, 0, 0, 0, 0
		t.peekVerdict, t.fixedVerdict = "", ""
		t.recorded = false
		t.requiredN = stats.RequiredN(cfg.PA, mde, stats.Alpha, power)
	})
	return nil
}

// Stop ends a running experiment without a verdict; counts stay for display.
func (t *Tracker) Stop() {
	t.mu.Lock()
	if t.status == Running {
		t.status = Idle
	}
	t.mu.Unlock()
}

// SetPeeking chooses whether the displayed verdict follows the first significant look.
func (t *Tracker) SetPeeking(on bool) { t.do(func() { t.peeking = on }) }

// AddExposure counts a new user in variant "A" or "B". Ignored unless running.
func (t *Tracker) AddExposure(variant string) {
	t.do(func() {
		if t.status != Running {
			return
		}
		if variant == "B" {
			t.nB++
		} else {
			t.nA++
		}
		if total := t.nA + t.nB; total%lookEvery == 0 && t.nA >= minArm && t.nB >= minArm {
			t.look()
		}
	})
}

// AddConversion counts a converted user in variant "A" or "B". Ignored unless running.
func (t *Tracker) AddConversion(variant string) {
	t.do(func() {
		if t.status != Running {
			return
		}
		if variant == "B" {
			t.xB++
		} else {
			t.xA++
		}
	})
}

// look is one peek at the data. Caller holds the lock.
func (t *Tracker) look() {
	t.looks++
	r := stats.ZTest(t.nA, t.xA, t.nB, t.xB)
	// Latch the first significant look: what someone who stops there would report.
	if t.peekVerdict == "" && r.P < stats.Alpha {
		t.peekVerdict = stats.AWins
		if r.Z > 0 {
			t.peekVerdict = stats.BWins
		}
	}
	if t.nA >= t.requiredN && t.nB >= t.requiredN {
		t.fixedVerdict = stats.Verdict(r, t.requiredN)
		t.status = Done
	}
}

// StartAA resets the A/A tally for runs experiments and marks the runner running.
func (t *Tracker) StartAA(runs int) {
	t.mu.Lock()
	t.aa = AATally{Running: true, RunsWanted: runs}
	t.recorded = true // a run already done before this tally started must not count
	t.mu.Unlock()
}

// StopAA marks the A/A runner stopped; the tally stays.
func (t *Tracker) StopAA() {
	t.mu.Lock()
	t.aa.Running = false
	t.mu.Unlock()
}

// FinishRun adds the current experiment to the A/A tally if it is done and not yet counted.
// A run is a peek false winner if it latched a peek verdict, a fixed false winner if its fixed
// verdict is a win. It reports whether it counted. The tally stops running after the last run.
func (t *Tracker) FinishRun() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.aa.Running || t.status != Done || t.recorded {
		return false
	}
	t.recorded = true
	t.aa.RunsDone++
	if t.peekVerdict != "" {
		t.aa.PeekFalseWinners++
	}
	if t.fixedVerdict == stats.AWins || t.fixedVerdict == stats.BWins {
		t.aa.FixedFalseWinners++
	}
	if t.aa.RunsDone >= t.aa.RunsWanted {
		t.aa.Running = false
	}
	return true
}

// RunningID returns the id of the experiment if it is running, else "". The router compares it with
// the routing table's id so a request routed for an old experiment records nothing in a new one.
func (t *Tracker) RunningID() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.status != Running {
		return ""
	}
	return t.cfg.ID
}

// Config returns the running or last experiment's config; the load generator reads it per visit.
func (t *Tracker) Config() Config {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cfg
}

// Status returns Idle, Running or Done without computing statistics; the router calls it per request.
func (t *Tracker) Status() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status
}

// Snapshot returns the current numbers, with a z-test on the counts as they stand now.
func (t *Tracker) Snapshot() Snapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	r := stats.ZTest(t.nA, t.xA, t.nB, t.xB)
	return Snapshot{
		ExperimentID: t.cfg.ID, Status: t.status, Weight: t.cfg.Weight, Split: t.cfg.Split,
		PA: t.cfg.PA, PB: t.cfg.PB, Peeking: t.peeking,
		NA: t.nA, XA: t.xA, NB: t.nB, XB: t.xB,
		RateA: r.RateA, RateB: r.RateB, Lift: r.Lift, Z: r.Z, P: r.P, CILow: r.CILow, CIHigh: r.CIHigh,
		RequiredN: t.requiredN, Verdict: t.displayed(),
		PeekVerdict: t.peekVerdict, FixedVerdict: t.fixedVerdict, AA: t.aa, Looks: t.looks,
	}
}
