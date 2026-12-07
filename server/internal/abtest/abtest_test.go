package abtest

import (
	"testing"

	"canarylab/internal/stats"
)

type event struct{ id, verdict string }

func mustStart(t *testing.T, tr *Tracker, cfg Config) {
	t.Helper()
	if err := tr.Start(cfg); err != nil {
		t.Fatal(err)
	}
}

func newTracker() (*Tracker, *[]event) {
	var evs []event
	return New(func(id, v string) { evs = append(evs, event{id, v}) }), &evs
}

// feed adds one exposure per variant per step, converting A every 1/rateA steps and B likewise,
// via an accumulator so the rates are exact over time. It stops when the tracker is done.
func feed(t *Tracker, steps int, rateA, rateB float64, accA, accB *float64) {
	for i := 0; i < steps && t.Snapshot().Status == Running; i++ {
		t.AddExposure("A")
		t.AddExposure("B")
		if *accA += rateA; *accA >= 1 {
			*accA--
			t.AddConversion("A")
		}
		if *accB += rateB; *accB >= 1 {
			*accB--
			t.AddConversion("B")
		}
	}
}

// runPeekThenEqual leaves a done experiment: B looks clearly better at the first look, then the arms even out.
func runPeekThenEqual(t *testing.T, tr *Tracker, id string) {
	mustStart(t, tr, Config{ID: id, Weight: 50, PA: 0.10, PB: 0.10, Split: "user"})
	var a, b float64
	// First 100 pairs (first look at 200 exposures): A 5%, B 20%.
	feed(tr, 100, 0.05, 0.20, &a, &b)
	// Then both arms at about 10%, so the final difference is nowhere near significant.
	feed(tr, 10000, 0.10, 0.0987, &a, &b)
}

func TestRequiredNOnStart(t *testing.T) {
	tr, _ := newTracker()
	mustStart(t, tr, Config{ID: "e", Weight: 50, PA: 0.10, PB: 0.12, Split: "user"})
	s := tr.Snapshot()
	if s.RequiredN != 3841 || s.Status != Running || s.Verdict != stats.NotEnoughData || s.ExperimentID != "e" {
		t.Errorf("snapshot %+v", s)
	}
}

func TestLooksNeedBothArmsAndEvery100(t *testing.T) {
	tr, _ := newTracker()
	mustStart(t, tr, Config{ID: "e", Weight: 50, PA: 0.10, PB: 0.12})
	// 300 exposures to A only: 3 multiples of 100, but B has no users, so no look.
	for i := 0; i < 300; i++ {
		tr.AddExposure("A")
	}
	if tr.Snapshot().Looks != 0 {
		t.Fatalf("looks = %d, want 0 while B has no users", tr.Snapshot().Looks)
	}
	for i := 0; i < 99; i++ { // B reaches 99, total 399
		tr.AddExposure("B")
	}
	if tr.Snapshot().Looks != 0 {
		t.Fatalf("looks = %d, want 0 with B at 99", tr.Snapshot().Looks)
	}
	tr.AddExposure("B") // B 100, total 400: a look
	tr.AddExposure("B") // total 401: no look
	if got := tr.Snapshot().Looks; got != 1 {
		t.Errorf("looks = %d, want 1", got)
	}
}

func TestPeekLatchesAndFixedFreezes(t *testing.T) {
	tr, _ := newTracker()
	runPeekThenEqual(t, tr, "aa-1")
	s := tr.Snapshot()
	if s.PeekVerdict != stats.BWins {
		t.Errorf("peek verdict %q, want latched B wins", s.PeekVerdict)
	}
	if s.FixedVerdict != stats.NoDifference || s.Status != Done {
		t.Errorf("fixed %q status %q", s.FixedVerdict, s.Status)
	}
	if s.NA < s.RequiredN || s.NB < s.RequiredN || s.NA > s.RequiredN+100 {
		t.Errorf("stopped at nA=%d nB=%d, requiredN %d", s.NA, s.NB, s.RequiredN)
	}
	// Frozen.
	tr.AddExposure("A")
	tr.AddConversion("B")
	if after := tr.Snapshot(); after != s {
		t.Errorf("snapshot changed after done:\n%+v\n%+v", s, after)
	}
}

func TestDisplayedVerdictFollowsPeeking(t *testing.T) {
	tr, evs := newTracker()
	mustStart(t, tr, Config{ID: "e", Weight: 50, PA: 0.10, PB: 0.10})
	var a, b float64
	feed(tr, 100, 0.05, 0.20, &a, &b) // peek verdict latches, peeking is off
	if tr.Snapshot().Verdict != stats.NotEnoughData || len(*evs) != 0 {
		t.Fatalf("peeking off: verdict %q events %v", tr.Snapshot().Verdict, *evs)
	}
	tr.SetPeeking(true)
	if tr.Snapshot().Verdict != stats.BWins || len(*evs) != 1 || (*evs)[0] != (event{"e", stats.BWins}) {
		t.Fatalf("peeking on: verdict %q events %v", tr.Snapshot().Verdict, *evs)
	}
	tr.SetPeeking(true) // no change, no event
	tr.SetPeeking(false)
	if tr.Snapshot().Verdict != stats.NotEnoughData || len(*evs) != 2 || (*evs)[1].verdict != stats.NotEnoughData {
		t.Fatalf("peeking off again: verdict %q events %v", tr.Snapshot().Verdict, *evs)
	}
	feed(tr, 10000, 0.10, 0.0987, &a, &b) // reaches the fixed verdict
	s := tr.Snapshot()
	if s.Verdict != stats.NoDifference || len(*evs) != 3 || (*evs)[2].verdict != stats.NoDifference {
		t.Errorf("fixed verdict shown: %q events %v", s.Verdict, *evs)
	}
}

func TestAATally(t *testing.T) {
	tr, _ := newTracker()
	tr.StartAA(2)
	if aa := tr.Snapshot().AA; !aa.Running || aa.RunsWanted != 2 || aa.RunsDone != 0 {
		t.Fatalf("aa after start: %+v", aa)
	}
	if tr.FinishRun() {
		t.Error("FinishRun before any run is done must return false")
	}
	runPeekThenEqual(t, tr, "aa-1")
	if !tr.FinishRun() {
		t.Fatal("FinishRun on a done run returned false")
	}
	if tr.FinishRun() {
		t.Error("FinishRun twice for one run must not double count")
	}
	aa := tr.Snapshot().AA
	if aa.RunsDone != 1 || aa.PeekFalseWinners != 1 || aa.FixedFalseWinners != 0 || !aa.Running {
		t.Errorf("aa after run 1: %+v", aa)
	}
	runPeekThenEqual(t, tr, "aa-2")
	tr.FinishRun()
	aa = tr.Snapshot().AA
	if aa.RunsDone != 2 || aa.PeekFalseWinners != 2 || aa.Running {
		t.Errorf("aa after run 2: %+v", aa)
	}
}

func TestStopKeepsCounts(t *testing.T) {
	tr, _ := newTracker()
	mustStart(t, tr, Config{ID: "e", Weight: 50, PA: 0.10, PB: 0.12})
	tr.AddExposure("A")
	tr.Stop()
	tr.AddExposure("A")
	if s := tr.Snapshot(); s.Status != Idle || s.NA != 1 {
		t.Errorf("after stop: %+v", s)
	}
}

func TestStartValidates(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
	}{
		{"weight 0", Config{ID: "e", Weight: 0, PA: 0.1, PB: 0.12}},
		{"weight 100", Config{ID: "e", Weight: 100, PA: 0.1, PB: 0.12}},
		{"pA 0", Config{ID: "e", Weight: 50, PA: 0, PB: 0.12}},
		{"pA 0.99", Config{ID: "e", Weight: 50, PA: 0.99, PB: 0.12}},
		{"pB 1.5", Config{ID: "e", Weight: 50, PA: 0.1, PB: 1.5}},
		{"pB negative", Config{ID: "e", Weight: 50, PA: 0.1, PB: -0.1}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tr, _ := newTracker()
			if tr.Start(tc.cfg) == nil {
				t.Error("want an error")
			}
			if tr.Status() != Idle {
				t.Errorf("status %s after a rejected Start", tr.Status())
			}
		})
	}
}

func TestPeekVerdictSurvivesLaterNonSignificantLook(t *testing.T) {
	tr, _ := newTracker()
	mustStart(t, tr, Config{ID: "e", Weight: 50, PA: 0.10, PB: 0.10})
	var a, b float64
	feed(tr, 100, 0.05, 0.20, &a, &b) // look at 200: significant
	if tr.Snapshot().PeekVerdict != stats.BWins {
		t.Fatalf("not latched: %+v", tr.Snapshot())
	}
	feed(tr, 150, 0.30, 0.10, &a, &b) // looks at 300, 400, 500: the gap closes
	s := tr.Snapshot()
	if s.Looks != 4 || s.P <= 0.05 || s.Status != Running {
		t.Fatalf("setup: looks %d p %.3f status %s", s.Looks, s.P, s.Status)
	}
	if s.PeekVerdict != stats.BWins {
		t.Errorf("peek verdict %q after p rose to %.3f, want it kept", s.PeekVerdict, s.P)
	}
}

func TestStartPublishesResetVerdict(t *testing.T) {
	tr, evs := newTracker()
	mustStart(t, tr, Config{ID: "e1", Weight: 50, PA: 0.10, PB: 0.10})
	tr.SetPeeking(true)
	var a, b float64
	feed(tr, 100, 0.05, 0.20, &a, &b)
	*evs = nil
	mustStart(t, tr, Config{ID: "e2", Weight: 50, PA: 0.10, PB: 0.10})
	if len(*evs) != 1 || (*evs)[0] != (event{"e2", stats.NotEnoughData}) {
		t.Errorf("events %v, want one reset event for e2", *evs)
	}
}

func TestStartAAIgnoresAlreadyFinishedRun(t *testing.T) {
	tr, _ := newTracker()
	runPeekThenEqual(t, tr, "old")
	tr.StartAA(1)
	if tr.FinishRun() {
		t.Error("a run finished before StartAA was counted")
	}
}
