// Package loadgen simulates users visiting the shop through the real traffic listener.
package loadgen

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// Params is what the generator needs to know about the current experiment, read on every visit.
type Params struct {
	Convert      bool // visits convert (POST /buy) only while an A/B experiment is routing
	ExperimentID string
	PA, PB       float64
}

// Config sets up a Gen. Everything but BaseURL and Params has a default; Ticks and Intn are test seams.
type Config struct {
	BaseURL     string
	Client      *http.Client
	Params      func() Params
	Tick        time.Duration
	MaxInflight int
	// Ticks replaces the real ticker; the time sent on it is the clock Run measures the rate by.
	Ticks <-chan time.Time
	// Intn picks a user index in [0, n); default math/rand/v2.
	Intn func(n int) int
}

// Stats is the "load" block of GET /api/metrics.
type Stats struct {
	RPS     int   `json:"rps"`
	Users   int   `json:"users"`
	Sent    int64 `json:"sent"`
	Dropped int64 `json:"dropped"`
}

// Gen is the load generator.
type Gen struct {
	cfg      Config
	mu       sync.Mutex
	rps      int
	users    int
	sent     atomic.Int64
	dropped  atomic.Int64
	inflight atomic.Int64
	visits   sync.WaitGroup
}

// New returns a stopped Gen with 20,000 users.
func New(cfg Config) *Gen {
	if cfg.Tick == 0 {
		cfg.Tick = 10 * time.Millisecond
	}
	if cfg.MaxInflight == 0 {
		cfg.MaxInflight = 1000
	}
	if cfg.Intn == nil {
		cfg.Intn = rand.IntN
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{
			Timeout:   10 * time.Second,
			Transport: &http.Transport{MaxIdleConnsPerHost: cfg.MaxInflight, MaxIdleConns: cfg.MaxInflight},
		}
	}
	return &Gen{cfg: cfg, users: 20000}
}

// Set changes the visit rate (0 stops) and the user pool size.
func (g *Gen) Set(rps, users int) {
	g.mu.Lock()
	g.rps, g.users = rps, users
	g.mu.Unlock()
}

// Stats returns the current settings and counters.
func (g *Gen) Stats() Stats {
	g.mu.Lock()
	defer g.mu.Unlock()
	return Stats{RPS: g.rps, Users: g.users, Sent: g.sent.Load(), Dropped: g.dropped.Load()}
}

// Wait blocks until every started visit has finished. Run does not wait: stopping must be quick.
func (g *Gen) Wait() { g.visits.Wait() }

// Run starts visits until ctx ends.
func (g *Gen) Run(ctx context.Context) {
	ticks := g.cfg.Ticks
	if ticks == nil {
		ticker := time.NewTicker(g.cfg.Tick)
		defer ticker.Stop()
		ticks = ticker.C
	}
	var last time.Time
	carry := 0.0
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticks:
			if last.IsZero() { // the first tick only sets the clock
				last = now
				continue
			}
			// Count elapsed time, not ticks, so a late tick does not lower the rate.
			g.mu.Lock()
			rps, users := g.rps, g.users
			g.mu.Unlock()
			carry += float64(rps) * now.Sub(last).Seconds()
			last = now
			n := int(carry)
			carry -= float64(n)
			for ; n > 0; n-- {
				if g.inflight.Load() >= int64(g.cfg.MaxInflight) {
					g.dropped.Add(1)
					continue
				}
				g.inflight.Add(1)
				g.sent.Add(1)
				g.visits.Add(1)
				// A visit outlives Run: stopping the load must not cancel a POST /buy half way.
				go g.visit(context.WithoutCancel(ctx), fmt.Sprintf("u%05d", g.cfg.Intn(users)+1))
			}
		}
	}
}

func (g *Gen) visit(ctx context.Context, uid string) {
	defer g.visits.Done()
	defer g.inflight.Add(-1)
	resp, err := g.do(ctx, http.MethodGet, "/", uid)
	if err != nil {
		return
	}
	variant := resp.Header.Get("X-Variant")
	p := g.cfg.Params()
	if !p.Convert || (variant != "A" && variant != "B") {
		return
	}
	rate := p.PA
	if variant == "B" {
		rate = p.PB
	}
	if Draw(p.ExperimentID, uid) < rate {
		g.do(ctx, http.MethodPost, "/buy", uid)
	}
}

func (g *Gen) do(ctx context.Context, method, path, uid string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, g.cfg.BaseURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Cookie", "uid="+uid)
	resp, err := g.cfg.Client.Do(req)
	if err != nil {
		return nil, err
	}
	io.Copy(io.Discard, resp.Body) // drain so the connection is reused
	resp.Body.Close()
	return resp, nil
}

// Draw is a deterministic number in [0, 1) per (experiment, user): a returning user
// always makes the same choice, and it is independent of the FNV bucket.
func Draw(experimentID, uid string) float64 {
	sum := sha256.Sum256([]byte("convert:" + experimentID + ":" + uid))
	return float64(binary.BigEndian.Uint64(sum[:8])>>11) / (1 << 53)
}
