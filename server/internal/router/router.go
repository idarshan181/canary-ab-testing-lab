// Package router is the traffic plane: it picks stable or candidate for each request,
// proxies it, and records window stats, exposures and conversions.
package router

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync"
	"time"

	"canarylab/internal/abtest"
	"canarylab/internal/bucket"
	"canarylab/internal/store"
	"canarylab/internal/window"
)

// Table is the routing table. Mode is "bluegreen", "canary" or "ab"; Split is "user" or "request".
type Table struct {
	Mode         string `json:"mode"`
	Weight       int    `json:"weight"`
	ExperimentID string `json:"experimentId"`
	Split        string `json:"split"`
}

// Config wires a Router. Rand and the stores are seams; OnRouted may be nil.
type Config struct {
	Stable, Candidate *url.URL
	Store             store.Store
	Window            *window.Recorder
	Tracker           *abtest.Tracker
	Rand              func() float64
	// OnRouted is called after every non-forced request (the caller samples it).
	OnRouted func(variant string, status int, latency time.Duration)
	// OnExposure and OnConversion are called for each new row (may be nil).
	OnExposure, OnConversion func(uid, variant string)
}

// Router is an http.Handler for the traffic plane.
type Router struct {
	cfg     Config
	proxies map[string]*httputil.ReverseProxy
	mu      sync.RWMutex
	table   Table
}

// New builds a Router starting in blue-green mode on stable.
func New(cfg Config) *Router {
	r := &Router{cfg: cfg, table: Table{Mode: "bluegreen", Split: "user"}, proxies: map[string]*httputil.ReverseProxy{}}
	// The default transport keeps 2 idle connections per host; at thousands of requests a second
	// that means a new TCP connection for almost every request.
	tr := &http.Transport{MaxIdleConns: 1024, MaxIdleConnsPerHost: 512, IdleConnTimeout: 90 * time.Second}
	for v, u := range map[string]*url.URL{"A": cfg.Stable, "B": cfg.Candidate} {
		p := httputil.NewSingleHostReverseProxy(u)
		p.Transport = tr
		// Set (not Add) so the app's own X-Variant header is replaced, not doubled.
		p.ModifyResponse = func(resp *http.Response) error { resp.Header.Set("X-Variant", v); return nil }
		p.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, _ error) {
			w.Header().Set("X-Variant", v)
			w.WriteHeader(http.StatusBadGateway)
		}
		r.proxies[v] = p
	}
	return r
}

// Table returns the current routing table.
func (r *Router) Table() Table {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.table
}

// SetTable replaces the routing table.
func (r *Router) SetTable(t Table) {
	r.mu.Lock()
	r.table = t
	r.mu.Unlock()
}

// statusWriter remembers the status code the proxy wrote.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *Router) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if f := req.Header.Get("X-Force-Variant"); f == "A" || f == "B" {
		r.proxies[f].ServeHTTP(w, req) // test traffic: record nothing
		return
	}
	t := r.Table()
	variant, uid := "A", ""
	switch t.Mode {
	case "bluegreen":
		if t.Weight == 100 {
			variant = "B"
		}
	case "canary":
		variant = r.byRequest(t.Weight)
	case "ab":
		uid = r.uid(w, req)
		if t.Split == "request" {
			variant = r.byRequest(t.Weight)
		} else {
			variant, _, _ = bucket.Assign(t.ExperimentID, uid, t.Weight)
		}
	}

	start := time.Now()
	sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
	r.proxies[variant].ServeHTTP(sw, req)
	latency := time.Since(start)

	r.cfg.Window.Record(variant, latency, sw.status >= 500)
	if r.cfg.OnRouted != nil {
		r.cfg.OnRouted(variant, sw.status, latency)
	}
	if t.Mode == "ab" && r.cfg.Tracker.Status() == abtest.Running {
		r.recordAB(req.Context(), req, t.ExperimentID, uid, variant)
	}
}

func (r *Router) byRequest(weight int) string {
	if r.cfg.Rand() < float64(weight)/100 {
		return "B"
	}
	return "A"
}

// uid reads the uid cookie, or makes one and sets it on the response.
func (r *Router) uid(w http.ResponseWriter, req *http.Request) string {
	if c, err := req.Cookie("uid"); err == nil && c.Value != "" {
		return c.Value
	}
	b := make([]byte, 6)
	rand.Read(b)
	uid := "v-" + hex.EncodeToString(b)
	http.SetCookie(w, &http.Cookie{Name: "uid", Value: uid, Path: "/", MaxAge: 31536000, SameSite: http.SameSiteLaxMode})
	return uid
}

// recordAB stores an exposure for GET / and a conversion for POST /buy, counting only new rows.
func (r *Router) recordAB(ctx context.Context, req *http.Request, expID, uid, variant string) {
	switch {
	case req.Method == http.MethodGet && req.URL.Path == "/":
		if ins, err := r.cfg.Store.RecordExposure(ctx, uid, expID, variant); err == nil && ins {
			r.cfg.Tracker.AddExposure(variant)
			if r.cfg.OnExposure != nil {
				r.cfg.OnExposure(uid, variant)
			}
		}
	case req.Method == http.MethodPost && req.URL.Path == "/buy":
		// The exposure row's variant wins: with split=request this request may have gone elsewhere.
		if v, ins, err := r.cfg.Store.RecordConversion(ctx, uid, expID); err == nil && ins {
			r.cfg.Tracker.AddConversion(v)
			if r.cfg.OnConversion != nil {
				r.cfg.OnConversion(uid, v)
			}
		}
	}
}
