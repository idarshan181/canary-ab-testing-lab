package window

import (
	"testing"
	"time"
)

func TestP95NearestRank(t *testing.T) {
	r := New()
	for i := 100; i >= 1; i-- { // reversed: Close must sort
		r.Record("B", time.Duration(i)*time.Millisecond, false)
	}
	w := r.Close(time.Unix(10, 0))
	if w.Candidate.P95Ms != 95 || w.Candidate.Requests != 100 {
		t.Errorf("candidate = %+v, want p95 95 over 100 requests", w.Candidate)
	}
	if !w.At.Equal(time.Unix(10, 0)) {
		t.Errorf("At = %v", w.At)
	}
}

func TestErrorsAndVariants(t *testing.T) {
	r := New()
	r.Record("A", 10*time.Millisecond, false)
	r.Record("A", 10*time.Millisecond, true)
	r.Record("B", 10*time.Millisecond, true)
	w := r.Close(time.Now())
	if w.Stable.Requests != 2 || w.Stable.Errors != 1 || w.Stable.ErrorRate != 0.5 {
		t.Errorf("stable = %+v", w.Stable)
	}
	if w.Candidate.Requests != 1 || w.Candidate.Errors != 1 || w.Candidate.ErrorRate != 1 {
		t.Errorf("candidate = %+v", w.Candidate)
	}
}

func TestCloseResetsAndEmptyVariant(t *testing.T) {
	r := New()
	r.Record("A", 5*time.Millisecond, false)
	r.Close(time.Now())
	w := r.Close(time.Now())
	if w.Stable != (Stats{}) || w.Candidate != (Stats{}) {
		t.Errorf("after reset: %+v", w)
	}
}
