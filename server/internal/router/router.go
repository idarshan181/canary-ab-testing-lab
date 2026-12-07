// Package router is the traffic plane: it picks stable or candidate for each request,
// proxies it, and records window stats, exposures and conversions.
package router

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	"canarylab/internal/abtest"
	"canarylab/internal/bucket"
	"canarylab/internal/store"
	"canarylab/internal/window"
)

// Routing modes.
const (
	ModeBlueGreen = "bluegreen"
	ModeCanary    = "canary"
	ModeAB        = "ab"
)

// storeTimeout bounds one store write; it outlives a client that hangs up.
const storeTimeout = 2 * time.Second

// validUID is what a uid cookie may hold; anything else gets a fresh uid.
var validUID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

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

	storeErrors  atomic.Int64
	lastErrorLog atomic.Int64 // unix nanoseconds of the last logged store error
}

// New builds a Router starting in blue-green mode on stable.
func New(cfg Config) *Router {
	r := &Router{cfg: cfg, table: Table{Mode: ModeBlueGreen, Split: "user"}, proxies: map[string]*httputil.ReverseProxy{}}
	// The default transport keeps 2 idle connections per host; at thousands of requests a second
	// that means a new TCP connection for almost every request.
	// ResponseHeaderTimeout stays above the 5 s maximum fault latency.
	tr := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
		ResponseHeaderTimeout: 10 * time.Second,
		MaxIdleConns:          1024, MaxIdleConnsPerHost: 512, IdleConnTimeout: 90 * time.Second,
	}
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

// StoreErrors is the number of failed store writes so far.
func (r *Router) StoreErrors() int64 { return r.storeErrors.Load() }

// ServeHTTP routes one request: a forced variant records nothing; otherwise it picks stable or
// candidate by the routing table, proxies, feeds the canary window, and in a running A/B
// experiment records the exposure or conversion.
func (r *Router) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if f := req.Header.Get("X-Force-Variant"); f == "A" || f == "B" {
		r.proxies[f].ServeHTTP(w, req) // test traffic: record nothing
		return
	}
	t := r.Table()
	variant, uid := "A", ""
	switch t.Mode {
	case ModeBlueGreen:
		if t.Weight == 100 {
			variant = "B"
		}
	case ModeCanary:
		variant = r.byRequest(t.Weight)
	case ModeAB:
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
	// The id check closes the gap between the table and the tracker moving to a new experiment:
	// a request routed under the old id must not count in the new one.
	if t.Mode == ModeAB && t.ExperimentID != "" && r.cfg.Tracker.RunningID() == t.ExperimentID {
		r.recordAB(req, t.ExperimentID, uid, variant)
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
	if c, err := req.Cookie("uid"); err == nil && validUID.MatchString(c.Value) {
		return c.Value
	}
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		panic(err) // never happens since Go 1.24: crypto/rand.Read crashes the program itself
	}
	uid := "v-" + hex.EncodeToString(b)
	http.SetCookie(w, &http.Cookie{Name: "uid", Value: uid, Path: "/", MaxAge: 31536000, SameSite: http.SameSiteLaxMode})
	return uid
}

// recordAB stores an exposure for GET / and a conversion for POST /buy, counting only new rows.
func (r *Router) recordAB(req *http.Request, expID, uid, variant string) {
	// Detached from the client: a hang-up after the response must not lose the row.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), storeTimeout)
	defer cancel()
	switch {
	case req.Method == http.MethodGet && req.URL.Path == "/":
		ins, err := r.cfg.Store.RecordExposure(ctx, uid, expID, variant)
		if err != nil {
			r.storeFailed(err)
			return
		}
		if ins {
			r.cfg.Tracker.AddExposure(variant)
			if r.cfg.OnExposure != nil {
				r.cfg.OnExposure(uid, variant)
			}
		}
	case req.Method == http.MethodPost && req.URL.Path == "/buy":
		// The exposure row's variant wins: with split=request this request may have gone elsewhere.
		v, ins, err := r.cfg.Store.RecordConversion(ctx, uid, expID)
		if err != nil {
			r.storeFailed(err)
			return
		}
		if ins {
			r.cfg.Tracker.AddConversion(v)
			if r.cfg.OnConversion != nil {
				r.cfg.OnConversion(uid, v)
			}
		}
	}
}

// storeFailed counts a failed write and logs it at most once every 10 s.
func (r *Router) storeFailed(err error) {
	r.storeErrors.Add(1)
	now := time.Now().UnixNano()
	last := r.lastErrorLog.Load()
	if now-last >= int64(10*time.Second) && r.lastErrorLog.CompareAndSwap(last, now) {
		log.Printf("store write failed: %v", err)
	}
}
