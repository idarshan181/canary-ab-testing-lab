// Package appserver is the shop app behind the router: two page variants, a buy endpoint,
// simulated latency and a fault switch.
package appserver

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// Config sets up a Server. Sleep and Rand are seams so tests run without waiting.
type Config struct {
	Variant     string // "A" or "B"
	BaseLatency time.Duration
	Jitter      time.Duration // uniform +/- on BaseLatency
	Sleep       func(time.Duration)
	Rand        func() float64
}

type faults struct {
	ErrorRate      float64 `json:"errorRate"`
	ExtraLatencyMs int     `json:"extraLatencyMs"`
}

type server struct {
	cfg    Config
	faults atomic.Pointer[faults] // one pointer swap stores both fields together
	setMu  sync.Mutex             // serialises read-modify-write in setFaults so no update is lost
}

// New returns the app handler. It fills in Sleep and Rand defaults.
func New(cfg Config) http.Handler {
	if cfg.Sleep == nil {
		cfg.Sleep = time.Sleep
	}
	if cfg.Rand == nil {
		cfg.Rand = rand.Float64
	}
	s := &server{cfg: cfg}
	s.faults.Store(&faults{})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.work(s.page))
	mux.HandleFunc("POST /buy", s.work(s.buy))
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /admin/faults", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, s.faults.Load()) })
	mux.HandleFunc("POST /admin/faults", s.setFaults)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Variant", cfg.Variant)
		mux.ServeHTTP(w, r)
	})
}

// work wraps a handler with the base latency (with jitter) and the fault switch.
func (s *server) work(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f := s.faults.Load()
		jitter := time.Duration((s.cfg.Rand()*2 - 1) * float64(s.cfg.Jitter))
		s.cfg.Sleep(s.cfg.BaseLatency + jitter + time.Duration(f.ExtraLatencyMs)*time.Millisecond)
		if f.ErrorRate > 0 && s.cfg.Rand() < f.ErrorRate {
			http.Error(w, "injected fault", http.StatusInternalServerError)
			return
		}
		next(w, r)
	}
}

func (s *server) page(w http.ResponseWriter, r *http.Request) {
	label, colour := "Buy now", "#1a6fe0"
	if s.cfg.Variant == "B" {
		label, colour = "Get yours today", "#f08a1c"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, pageHTML, label, colour)
}

func (s *server) buy(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "variant": s.cfg.Variant})
}

func (s *server) setFaults(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ErrorRate      *float64 `json:"errorRate"`
		ExtraLatencyMs *int     `json:"extraLatencyMs"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	s.setMu.Lock()
	defer s.setMu.Unlock()
	next := *s.faults.Load()
	if in.ErrorRate != nil {
		next.ErrorRate = *in.ErrorRate
	}
	if in.ExtraLatencyMs != nil {
		next.ExtraLatencyMs = *in.ExtraLatencyMs
	}
	if next.ErrorRate < 0 || next.ErrorRate > 1 || next.ExtraLatencyMs < 0 || next.ExtraLatencyMs > 5000 {
		http.Error(w, "errorRate must be 0..1 and extraLatencyMs 0..5000", http.StatusBadRequest)
		return
	}
	s.faults.Store(&next)
	writeJSON(w, http.StatusOK, &next)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// pageHTML takes the button label (%[1]s) and the button colour (%[2]s).
const pageHTML = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Desk lamp</title>
<style>
body{font:16px system-ui,sans-serif;max-width:360px;margin:48px auto;padding:0 16px;color:#222}
h1{margin:0 0 8px}p{margin:0 0 24px;color:#555}
button{font:inherit;font-weight:600;color:#fff;background:%[2]s;border:0;border-radius:6px;padding:12px 24px;cursor:pointer}
</style></head><body>
<h1>Desk lamp</h1><p>Warm light, adjustable arm. $39.</p>
<button id="buy">%[1]s</button> <span id="msg"></span>
<script>
document.getElementById("buy").onclick=async()=>{
const r=await fetch("/buy",{method:"POST"});
document.getElementById("msg").textContent=r.ok?"Thanks!":"Try again";
};
</script></body></html>
`
