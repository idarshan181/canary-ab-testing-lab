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

func TestRateOverOneSecond(t *testing.T) {
	var visits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		visits.Add(1)
		w.Header().Set("X-Variant", "A")
	}))
	defer srv.Close()
	g := New(Config{BaseURL: srv.URL, Params: func() Params { return Params{Mode: "canary"} }})
	g.Set(200, 1000)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { g.Run(ctx); close(done) }()
	time.Sleep(time.Second)
	cancel()
	<-done
	if n := visits.Load(); n < 180 || n > 220 {
		t.Errorf("visits = %d, want 180..220", n)
	}
	if s := g.Stats(); s.Sent < 180 || s.Sent > 220 || s.RPS != 200 || s.Users != 1000 {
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
	g := New(Config{BaseURL: srv.URL, Params: func() Params { return Params{Mode: "ab", ExperimentID: "e", PA: 0, PB: 1} }})
	g.Set(200, 500)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	g.Run(ctx)
	time.Sleep(100 * time.Millisecond) // let in-flight visits finish
	if gets.Load() == 0 || gets.Load() != buys.Load() {
		t.Errorf("gets %d buys %d, want equal and non-zero", gets.Load(), buys.Load())
	}
}

func TestDropsAtInflightCap(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-block }))
	defer srv.Close()
	defer close(block)
	g := New(Config{BaseURL: srv.URL, MaxInflight: 5, Params: func() Params { return Params{Mode: "canary"} }})
	g.Set(1000, 100)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	g.Run(ctx)
	if s := g.Stats(); s.Dropped == 0 || s.Sent > 5 {
		t.Errorf("stats %+v, want sent <= 5 and some dropped", s)
	}
}
