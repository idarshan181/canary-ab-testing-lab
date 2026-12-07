package loadgen

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestDrawDeterministicAndFair(t *testing.T) {
	if Draw("exp-1", "u00001") != Draw("exp-1", "u00001") {
		t.Fatal("draw is not deterministic")
	}
	if Draw("exp-1", "u00001") == Draw("exp-2", "u00001") {
		t.Error("draw ignores the experiment")
	}
	below := 0
	for i := 1; i <= 20000; i++ {
		if Draw("exp-1", fmt.Sprintf("u%05d", i)) < 0.10 {
			below++
		}
	}
	if share := float64(below) / 20000; share < 0.095 || share > 0.105 {
		t.Errorf("share below 0.10 = %.4f", share)
	}
}

func TestRateFromInjectedClock(t *testing.T) {
	var visits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		visits.Add(1)
		w.Header().Set("X-Variant", "A")
	}))
	defer srv.Close()
	ticks := make(chan time.Time)
	g := New(Config{BaseURL: srv.URL, Ticks: ticks, Intn: func(int) int { return 0 }, Params: func() Params { return Params{} }})
	g.Set(200, 1000)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { g.Run(ctx); close(done) }()
	// One virtual second in 10 ms steps; the first tick only sets the clock.
	start := time.Unix(0, 0)
	for i := 0; i <= 100; i++ {
		ticks <- start.Add(time.Duration(i) * 10 * time.Millisecond)
	}
	cancel()
	<-done
	g.Wait()
	if n := visits.Load(); n != 200 {
		t.Errorf("visits = %d, want exactly 200", n)
	}
	if s := g.Stats(); s.Sent != 200 || s.RPS != 200 || s.Users != 1000 {
		t.Errorf("stats %+v", s)
	}
}

func TestABBuysWhenDrawBelowRate(t *testing.T) {
	var gets, buys atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Variant", "B")
		if r.Method == "POST" {
			if r.Header.Get("Cookie") == "" {
				t.Error("buy without cookie")
			}
			buys.Add(1)
		} else {
			gets.Add(1)
		}
	}))
	defer srv.Close()
	ticks := make(chan time.Time)
	g := New(Config{BaseURL: srv.URL, Ticks: ticks, Params: func() Params { return Params{Convert: true, ExperimentID: "e", PA: 0, PB: 1} }})
	g.Set(200, 500)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { g.Run(ctx); close(done) }()
	for i := 0; i <= 50; i++ {
		ticks <- time.Unix(0, 0).Add(time.Duration(i) * 10 * time.Millisecond)
	}
	cancel() // stop while visits are in flight: they must still finish their POST /buy
	<-done
	g.Wait()
	if gets.Load() == 0 || gets.Load() != buys.Load() {
		t.Errorf("gets %d buys %d, want equal and non-zero", gets.Load(), buys.Load())
	}
}

func TestDropsAtInflightCap(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-block }))
	defer srv.Close()
	defer close(block) // runs before srv.Close so the blocked handlers can finish
	ticks := make(chan time.Time)
	g := New(Config{BaseURL: srv.URL, MaxInflight: 5, Ticks: ticks, Params: func() Params { return Params{} }})
	g.Set(1000, 100)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { g.Run(ctx); close(done) }()
	ticks <- time.Unix(0, 0)
	ticks <- time.Unix(0, 0).Add(100 * time.Millisecond) // 100 visits due, 5 fit
	cancel()
	<-done
	if s := g.Stats(); s.Sent != 5 || s.Dropped != 95 {
		t.Errorf("stats %+v, want sent 5 and dropped 95", s)
	}
}
