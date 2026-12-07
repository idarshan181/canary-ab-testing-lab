// Package window records per-variant request stats over one canary window.
package window

import (
	"math"
	"slices"
	"sync"
	"time"
)

// Stats is one variant's numbers for a closed window.
type Stats struct {
	Requests  int     `json:"requests"`
	Errors    int     `json:"errors"`
	ErrorRate float64 `json:"errorRate"`
	P95Ms     float64 `json:"p95Ms"`
}

// Window is a closed window: variant A is stable, B is candidate.
type Window struct {
	At        time.Time `json:"at"`
	Stable    Stats     `json:"stable"`
	Candidate Stats     `json:"candidate"`
}

// Recorder collects samples until Close. Safe for concurrent use.
type Recorder struct {
	mu      sync.Mutex
	samples [2][]float64 // latency in ms, index 0 = A, 1 = B
	errors  [2]int
}

// New returns an empty Recorder.
func New() *Recorder { return &Recorder{} }

// Record adds one request for variant "A" or "B".
func (r *Recorder) Record(variant string, latency time.Duration, isErr bool) {
	i := 0
	if variant == "B" {
		i = 1
	}
	r.mu.Lock()
	r.samples[i] = append(r.samples[i], float64(latency)/float64(time.Millisecond))
	if isErr {
		r.errors[i]++
	}
	r.mu.Unlock()
}

// Close returns the window's stats stamped with at, and starts a fresh window.
func (r *Recorder) Close(at time.Time) Window {
	r.mu.Lock()
	samples, errs := r.samples, r.errors
	r.samples, r.errors = [2][]float64{}, [2]int{}
	r.mu.Unlock()
	return Window{At: at, Stable: summarize(samples[0], errs[0]), Candidate: summarize(samples[1], errs[1])}
}

func summarize(ms []float64, errs int) Stats {
	n := len(ms)
	if n == 0 {
		return Stats{}
	}
	slices.Sort(ms)
	// Nearest rank: the smallest value with at least 95% of samples at or below it.
	rank := int(math.Ceil(0.95*float64(n))) - 1
	return Stats{Requests: n, Errors: errs, ErrorRate: float64(errs) / float64(n), P95Ms: ms[rank]}
}
