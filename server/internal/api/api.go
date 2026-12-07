// Package api is the control plane: validation, the canary window loop, the A/A runner,
// metrics and SSE. It never blocks the traffic plane.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"canarylab/internal/abtest"
	"canarylab/internal/bucket"
	"canarylab/internal/canary"
	"canarylab/internal/events"
	"canarylab/internal/loadgen"
	"canarylab/internal/router"
	"canarylab/internal/window"
)

const maxWindows = 30

// Config wires a Server. SetFaults and Client are seams: tests record or fail them.
type Config struct {
	Router        *router.Router
	Window        *window.Recorder
	Tracker       *abtest.Tracker
	Load          *loadgen.Gen
	Hub           *events.Hub
	Canary        canary.Config
	WindowSeconds int
	// SetFaults forwards the candidate fault switch to the candidate app.
	SetFaults func(ctx context.Context, errorRate float64, extraLatencyMs int) error
	// TrafficURL is the traffic plane base URL, for /api/bucket visits.
	TrafficURL string
	Client     *http.Client
	Now        func() time.Time
	// AAPoll is how often the A/A runner checks for a finished run (default 50 ms).
	AAPoll time.Duration
}

// Faults is the "faults" block.
type Faults struct {
	CandidateErrorRate      float64 `json:"candidateErrorRate"`
	CandidateExtraLatencyMs int     `json:"candidateExtraLatencyMs"`
}

// WindowEntry is one closed window with the decision taken on it.
type WindowEntry struct {
	window.Window
	Decision string `json:"decision"`
}

// CanaryBlock is the "canary" block of the metrics.
type CanaryBlock struct {
	Status      string        `json:"status"`
	Ladder      []int         `json:"ladder"`
	StepIndex   int           `json:"stepIndex"`
	Held        int           `json:"held"`
	HoldWindows int           `json:"holdWindows"`
	MinRequests int           `json:"minRequests"`
	WindowSecs  int           `json:"windowSeconds"`
	ErrMargin   float64       `json:"errMargin"`
	P95Factor   float64       `json:"p95Factor"`
	Windows     []WindowEntry `json:"windows"`
}

// Metrics is the body of GET /api/metrics and of the SSE metrics event.
type Metrics struct {
	Routing router.Table    `json:"routing"`
	Load    loadgen.Stats   `json:"load"`
	Faults  Faults          `json:"faults"`
	Canary  CanaryBlock     `json:"canary"`
	AB      abtest.Snapshot `json:"ab"`
}

// Server holds the control-plane state. mu guards everything below it and serialises
// every change to the routing table, so read-modify-write on the table is safe.
type Server struct {
	cfg Config

	mu       sync.Mutex
	cst      canary.State
	windows  []WindowEntry
	faults   Faults
	usedIDs  map[string]bool
	aaCancel context.CancelFunc
}

// New returns a Server. Missing Now, Client and AAPoll get defaults.
func New(cfg Config) *Server {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: 5 * time.Second}
	}
	if cfg.AAPoll == 0 {
		cfg.AAPoll = 50 * time.Millisecond
	}
	return &Server{cfg: cfg, cst: canary.State{Status: canary.Idle}, usedIDs: map[string]bool{}}
}

// Handler serves /api/*.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /api/metrics", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.Metrics()) })
	mux.HandleFunc("GET /api/events", s.serveEvents)
	mux.HandleFunc("GET /api/bucket", s.bucket)
	mux.HandleFunc("POST /api/mode", s.mode)
	mux.HandleFunc("POST /api/canary/start", s.canaryStart)
	mux.HandleFunc("POST /api/canary/abort", s.canaryAbort)
	mux.HandleFunc("POST /api/ab/start", s.abStart)
	mux.HandleFunc("POST /api/ab/split", s.abSplit)
	mux.HandleFunc("POST /api/ab/peeking", s.abPeeking)
	mux.HandleFunc("POST /api/ab/aa", s.abAA)
	mux.HandleFunc("POST /api/load", s.load)
	mux.HandleFunc("POST /api/faults", s.setFaults)
	return mux
}

// Run closes a canary window every WindowSeconds and publishes metrics every second, until ctx ends.
func (s *Server) Run(ctx context.Context) {
	win := time.NewTicker(time.Duration(s.cfg.WindowSeconds) * time.Second)
	met := time.NewTicker(time.Second)
	defer win.Stop()
	defer met.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case t := <-win.C:
			s.Tick(t)
		case <-met.C:
			s.cfg.Hub.Publish("metrics", s.Metrics())
		}
	}
}

func (s *Server) log(format string, args ...any) {
	msg := fmt.Sprintf("[%s] ", s.cfg.Now().Format("15:04:05")) + fmt.Sprintf(format, args...)
	s.cfg.Hub.Publish("log", map[string]string{"message": msg})
}

// Tick closes the window, runs the canary rule on it and acts on the decision.
// Windows close in every mode so the charts show traffic; only a running canary acts.
func (s *Server) Tick(at time.Time) {
	w := s.cfg.Window.Close(at.UTC())
	s.mu.Lock()
	st, d := canary.Evaluate(s.cfg.Canary, s.cst, w)
	s.cst = st
	// Only a promotion or rollback moves the weight. A finished canary also returns a
	// weight (100), and applying it would undo a later mode change.
	if d.Action == canary.Promote || d.Action == canary.Rollback {
		t := s.cfg.Router.Table()
		t.Weight = d.Weight
		s.cfg.Router.SetTable(t)
	}
	entry := WindowEntry{Window: w, Decision: d.Action}
	s.windows = append(s.windows, entry)
	if len(s.windows) > maxWindows {
		s.windows = s.windows[len(s.windows)-maxWindows:]
	}
	s.mu.Unlock()

	s.cfg.Hub.Publish("window", entry)
	switch d.Action {
	case canary.Promote:
		s.cfg.Hub.Publish("promoted", map[string]any{"weight": d.Weight, "message": d.Message})
	case canary.Rollback:
		s.cfg.Hub.Publish("rolled_back", map[string]any{"weight": d.Weight, "message": d.Message})
	}
}

// Metrics returns the current snapshot of everything.
func (s *Server) Metrics() Metrics {
	s.mu.Lock()
	cb := CanaryBlock{
		Status: s.cst.Status, Ladder: s.cfg.Canary.Ladder, StepIndex: s.cst.StepIndex, Held: s.cst.Held,
		HoldWindows: s.cfg.Canary.HoldWindows, MinRequests: s.cfg.Canary.MinRequests, WindowSecs: s.cfg.WindowSeconds,
		ErrMargin: s.cfg.Canary.ErrMargin, P95Factor: s.cfg.Canary.P95Factor,
		Windows: append([]WindowEntry{}, s.windows...),
	}
	faults := s.faults
	s.mu.Unlock()
	return Metrics{Routing: s.cfg.Router.Table(), Load: s.cfg.Load.Stats(), Faults: faults, Canary: cb, AB: s.abSnapshot()}
}

// abSnapshot fills in the defaults and the live split for an experiment that was never started.
func (s *Server) abSnapshot() abtest.Snapshot {
	snap := s.cfg.Tracker.Snapshot()
	t := s.cfg.Router.Table()
	snap.Split = t.Split
	if snap.ExperimentID == "" {
		snap.Weight, snap.PA, snap.PB = 50, 0.10, 0.12
	}
	return snap
}

func (s *Server) serveEvents(w http.ResponseWriter, r *http.Request) {
	b, _ := json.Marshal(s.Metrics())
	s.cfg.Hub.ServeSSE(w, r, events.Event{Type: "metrics", Data: b})
}

// stopCanaryLocked aborts a running canary, or resets any other canary state to idle so the ladder display clears.
func (s *Server) stopCanaryLocked() {
	if s.cst.Status == canary.Running {
		s.cst, _ = canary.Abort(s.cst)
		s.log("Canary aborted")
		return
	}
	s.cst = canary.State{Status: canary.Idle}
}

// stopAALocked cancels the A/A runner goroutine and clears its running flag.
func (s *Server) stopAALocked() {
	if s.aaCancel != nil {
		s.aaCancel()
		s.aaCancel = nil
	}
	s.cfg.Tracker.StopAA()
}

func (s *Server) mode(w http.ResponseWriter, r *http.Request) {
	p := newParser(r)
	mode := p.str("mode", "", "bluegreen", "canary")
	if !p.has("mode") {
		p.fail("mode", "mode is required")
	}
	weight := p.integer("weight", 0, 100, 0)
	if !p.has("weight") {
		p.fail("weight", "weight is required")
	}
	if p.err == nil && mode == "bluegreen" && weight != 0 && weight != 100 {
		p.fail("weight", "bluegreen takes weight 0 or 100")
	}
	if p.done(w) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopCanaryLocked()
	s.cfg.Tracker.Stop()
	s.stopAALocked()
	t := s.cfg.Router.Table()
	t.Mode, t.Weight = mode, weight
	s.cfg.Router.SetTable(t)
	s.log("Mode %s, weight %d%%", mode, weight)
	writeJSON(w, 200, t)
}

func (s *Server) canaryStart(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, d := canary.Start(s.cfg.Canary)
	s.cst = st
	s.cfg.Tracker.Stop()
	s.stopAALocked()
	t := s.cfg.Router.Table()
	t.Mode, t.Weight = "canary", d.Weight
	s.cfg.Router.SetTable(t)
	s.log("%s", d.Message)
	writeJSON(w, 200, t)
}

func (s *Server) canaryAbort(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cst, _ = canary.Abort(s.cst)
	t := s.cfg.Router.Table()
	if t.Mode == "canary" {
		t.Weight = 0
		s.cfg.Router.SetTable(t)
	}
	s.log("Canary aborted")
	writeJSON(w, 200, t)
}

func (s *Server) abStart(w http.ResponseWriter, r *http.Request) {
	p := newParser(r)
	id := p.str("experimentId", "exp-"+strconv.FormatInt(s.cfg.Now().UnixMilli(), 10))
	weight := p.integer("weight", 1, 99, 50)
	pA := p.prob("pA", 0.98, 0.10)
	pB := p.prob("pB", 0.999999, 0.12)
	split := p.str("split", "user", "user", "request")
	peeking := p.boolean("peeking", false)
	if p.done(w) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.usedIDs[id] {
		writeErr(w, 400, "experimentId", "experimentId was already used in this process")
		return
	}
	// Field checks above match Start's own, so this only fires if they drift apart.
	if err := s.cfg.Tracker.Start(abtest.Config{ID: id, Weight: weight, PA: pA, PB: pB, Split: split}); err != nil {
		writeErr(w, http.StatusBadRequest, "", err.Error())
		return
	}
	s.usedIDs[id] = true
	s.stopAALocked()
	s.stopCanaryLocked()
	if p.has("peeking") {
		s.cfg.Tracker.SetPeeking(peeking)
	}
	s.cfg.Router.SetTable(router.Table{Mode: "ab", Weight: weight, ExperimentID: id, Split: split})
	s.log("A/B test %s started: weight %d%%, pA %g, pB %g, split %s", id, weight, pA, pB, split)
	writeJSON(w, 200, s.abSnapshot())
}

func (s *Server) abSplit(w http.ResponseWriter, r *http.Request) {
	p := newParser(r)
	split := p.str("split", "", "user", "request")
	if !p.has("split") {
		p.fail("split", "split is required")
	}
	if p.done(w) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.cfg.Router.Table()
	t.Split = split
	s.cfg.Router.SetTable(t)
	s.log("Split by %s", split)
	writeJSON(w, 200, t)
}

func (s *Server) abPeeking(w http.ResponseWriter, r *http.Request) {
	p := newParser(r)
	on := p.boolean("on", false)
	if !p.has("on") {
		p.fail("on", "on is required")
	}
	if p.done(w) {
		return
	}
	s.cfg.Tracker.SetPeeking(on)
	writeJSON(w, 200, s.abSnapshot())
}

func (s *Server) abAA(w http.ResponseWriter, r *http.Request) {
	p := newParser(r)
	runs := p.integer("runs", 1, 100, 20)
	rate := p.prob("p", 0.98, 0.10)
	weight := p.integer("weight", 1, 99, 50)
	if p.done(w) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopAALocked()
	s.stopCanaryLocked()
	ctx, cancel := context.WithCancel(context.Background())
	s.aaCancel = cancel
	s.cfg.Tracker.StartAA(runs)
	go s.runAA(ctx, runs, rate, weight)
	s.log("A/A: %d runs at p %g, weight %d%%", runs, rate, weight)
	writeJSON(w, 200, s.abSnapshot())
}

// runAA runs experiments back to back with pA = pB. Each one needs load to reach its sample size.
func (s *Server) runAA(ctx context.Context, runs int, rate float64, weight int) {
	stamp := s.cfg.Now().Unix()
	for k := 1; k <= runs; k++ {
		id := fmt.Sprintf("aa-%d-%d", stamp, k)
		s.mu.Lock()
		if ctx.Err() != nil { // cancelled while waiting for the lock
			s.mu.Unlock()
			return
		}
		s.usedIDs[id] = true
		if err := s.cfg.Tracker.Start(abtest.Config{ID: id, Weight: weight, PA: rate, PB: rate, Split: "user"}); err != nil {
			s.mu.Unlock()
			s.log("A/A stopped: %v", err)
			return
		}
		s.cfg.Router.SetTable(router.Table{Mode: "ab", Weight: weight, ExperimentID: id, Split: "user"})
		s.mu.Unlock()

		for s.cfg.Tracker.Status() != abtest.Done {
			select {
			case <-ctx.Done():
				return
			case <-time.After(s.cfg.AAPoll):
			}
		}
		snap := s.cfg.Tracker.Snapshot()
		s.mu.Lock()
		if ctx.Err() != nil {
			s.mu.Unlock()
			return
		}
		s.cfg.Tracker.FinishRun()
		s.mu.Unlock()
		s.log("A/A run %d of %d: peek %s, fixed %s", k, runs, orNone(snap.PeekVerdict), snap.FixedVerdict)
	}
	aa := s.cfg.Tracker.Snapshot().AA
	s.log("A/A done: peeking %d of %d false winners, fixed N %d of %d", aa.PeekFalseWinners, aa.RunsDone, aa.FixedFalseWinners, aa.RunsDone)
}

func orNone(v string) string {
	if v == "" {
		return "none"
	}
	return v
}

func (s *Server) load(w http.ResponseWriter, r *http.Request) {
	p := newParser(r)
	cur := s.cfg.Load.Stats()
	rps := p.integer("rps", 0, 5000, cur.RPS)
	users := p.integer("users", 100, 99999, cur.Users)
	if p.done(w) {
		return
	}
	s.cfg.Load.Set(rps, users)
	if rps != cur.RPS {
		s.log("Load %d rps, %d users", rps, users)
	}
	writeJSON(w, 200, s.cfg.Load.Stats())
}

func (s *Server) setFaults(w http.ResponseWriter, r *http.Request) {
	p := newParser(r)
	s.mu.Lock()
	cur := s.faults
	s.mu.Unlock()
	rate := p.float("candidateErrorRate", 0, 1, cur.CandidateErrorRate)
	extra := p.integer("candidateExtraLatencyMs", 0, 5000, cur.CandidateExtraLatencyMs)
	if p.done(w) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.cfg.SetFaults(ctx, rate, extra); err != nil {
		writeErr(w, http.StatusBadGateway, "", errUnreachable.Error())
		return
	}
	s.mu.Lock()
	s.faults = Faults{rate, extra}
	s.mu.Unlock()
	s.log("Candidate faults: %g%% errors, +%d ms", rate*100, extra)
	writeJSON(w, 200, Faults{rate, extra})
}

type bucketResp struct {
	UID          string   `json:"uid"`
	ExperimentID string   `json:"experimentId"`
	Hash         uint32   `json:"hash"`
	Bucket       int      `json:"bucket"`
	Weight       int      `json:"weight"`
	Variant      string   `json:"variant"`
	Split        string   `json:"split"`
	Visits       []string `json:"visits"`
}

func (s *Server) bucket(w http.ResponseWriter, r *http.Request) {
	uid := r.URL.Query().Get("uid")
	if uid == "" {
		writeErr(w, 400, "uid", "uid is required")
		return
	}
	visits := 0
	if v := r.URL.Query().Get("visits"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 20 {
			writeErr(w, 400, "visits", "visits must be an integer between 0 and 20")
			return
		}
		visits = n
	}
	t := s.cfg.Router.Table()
	resp := bucketResp{UID: uid, Weight: 50, Split: t.Split, Visits: []string{}}
	if t.Mode == "ab" {
		resp.ExperimentID, resp.Weight = t.ExperimentID, t.Weight
	}
	resp.Variant, resp.Hash, resp.Bucket = bucket.Assign(resp.ExperimentID, uid, resp.Weight)
	for i := 0; i < visits; i++ {
		v, err := s.visit(r.Context(), uid)
		if err != nil {
			writeErr(w, http.StatusBadGateway, "", "traffic plane unreachable")
			return
		}
		resp.Visits = append(resp.Visits, v)
	}
	writeJSON(w, 200, resp)
}

// visit makes one real GET / through the traffic plane with the uid cookie and returns X-Variant.
func (s *Server) visit(ctx context.Context, uid string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.cfg.TrafficURL+"/", bytes.NewReader(nil))
	if err != nil {
		return "", err
	}
	req.Header.Set("Cookie", "uid="+uid)
	resp, err := s.cfg.Client.Do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	return resp.Header.Get("X-Variant"), nil
}
