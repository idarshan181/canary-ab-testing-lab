// Command router sits in front of stable and candidate: the traffic plane on :8080 and the
// control plane (API, SSE, dashboard files) on :9000.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"canarylab/internal/abtest"
	"canarylab/internal/api"
	"canarylab/internal/canary"
	"canarylab/internal/events"
	"canarylab/internal/loadgen"
	"canarylab/internal/router"
	"canarylab/internal/store/pgstore"
	"canarylab/internal/window"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		client := &http.Client{Timeout: 2 * time.Second}
		resp, err := client.Get("http://127.0.0.1:9000/api/health")
		if err != nil {
			os.Exit(1)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		os.Exit(0)
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := connectStore(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer st.Close()

	hub := events.NewHub()
	win := window.New()
	tracker := abtest.New(func(id, verdict string) {
		hub.Publish("verdict", map[string]string{"experimentId": id, "verdict": verdict})
	})
	rt := router.New(router.Config{
		Stable: cfg.StableURL, Candidate: cfg.CandidateURL, Store: st, Window: win, Tracker: tracker,
		Rand: rand.Float64,
		OnRouted: func(variant string, status int, latency time.Duration) {
			hub.PublishSampled("routed", map[string]any{"variant": variant, "status": status, "ms": float64(latency.Microseconds()) / 1000})
		},
		OnExposure: func(uid, variant string) {
			hub.PublishSampled("exposure", map[string]string{"uid": uid, "variant": variant})
		},
		OnConversion: func(uid, variant string) {
			hub.PublishSampled("conversion", map[string]string{"uid": uid, "variant": variant})
		},
	})

	load := loadgen.New(loadgen.Config{
		BaseURL: "http://127.0.0.1:8080",
		Params: func() loadgen.Params {
			t, c := rt.Table(), tracker.Config()
			return loadgen.Params{Convert: t.Mode == router.ModeAB, ExperimentID: t.ExperimentID, PA: c.PA, PB: c.PB}
		},
	})

	ccfg := canary.DefaultConfig()
	ccfg.HoldWindows, ccfg.MinRequests = cfg.HoldWindows, cfg.MinCanaryRequests
	if err := ccfg.Validate(); err != nil {
		return fmt.Errorf("canary config: %w", err)
	}
	srv := api.New(api.Config{
		Router: rt, Window: win, Tracker: tracker, Load: load, Hub: hub, Canary: ccfg, WindowSeconds: cfg.WindowSeconds,
		TrafficURL: "http://127.0.0.1:8080",
		SetFaults:  candidateFaults(cfg.CandidateURL.String()),
	})

	mux := http.NewServeMux()
	mux.Handle("/api/", srv.Handler())
	mux.Handle("/", http.FileServer(http.Dir("/viz")))

	go load.Run(ctx)
	go srv.Run(ctx)

	// No write timeout: SSE streams stay open.
	traffic := &http.Server{Addr: ":8080", Handler: rt, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second}
	control := &http.Server{Addr: ":9000", Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	errc := make(chan error, 2)
	go func() { errc <- traffic.ListenAndServe() }()
	go func() { errc <- control.ListenAndServe() }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		for _, srv := range []*http.Server{traffic, control} {
			if err := srv.Shutdown(shutdown); err != nil {
				log.Printf("shutdown %s: %v", srv.Addr, err)
			}
		}
		return nil
	}
}

// connectStore retries for a while: Postgres may still be starting even when compose says it is up.
func connectStore(ctx context.Context, url string) (*pgstore.Store, error) {
	var err error
	for i := 0; i < 15; i++ {
		var s *pgstore.Store
		if s, err = pgstore.New(ctx, url); err == nil {
			return s, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return nil, fmt.Errorf("DATABASE_URL: %w", err)
}

// candidateFaults returns the SetFaults seam: POST {base}/admin/faults on the candidate app.
func candidateFaults(base string) func(context.Context, float64, int) error {
	client := &http.Client{Timeout: 3 * time.Second}
	return func(ctx context.Context, rate float64, extraMs int) error {
		body, _ := json.Marshal(map[string]any{"errorRate": rate, "extraLatencyMs": extraMs})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/admin/faults", bytes.NewReader(body))
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("candidate answered %d", resp.StatusCode)
		}
		return nil
	}
}
