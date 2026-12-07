// Command app is the shop page behind the router. VARIANT is A (stable) or B (candidate).
package main

import (
	"fmt"
	"net/http"
	"os"
	"strconv"
	"time"

	"canarylab/internal/appserver"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		client := &http.Client{Timeout: 2 * time.Second}
		resp, err := client.Get("http://127.0.0.1:8080/health")
		if err != nil {
			os.Exit(1)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		os.Exit(0)
	}
	variant := os.Getenv("VARIANT")
	if variant != "A" && variant != "B" {
		fatal("VARIANT must be A or B, got %q", variant)
	}
	latencyMs := 20
	if v := os.Getenv("BASE_LATENCY_MS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			fatal("BASE_LATENCY_MS must be a non-negative integer, got %q", v)
		}
		latencyMs = n
	}
	h := appserver.New(appserver.Config{
		Variant:     variant,
		BaseLatency: time.Duration(latencyMs) * time.Millisecond,
		Jitter:      10 * time.Millisecond, // spreads latency so p95 is stable, not a constant

	})
	if err := http.ListenAndServe(":8080", h); err != nil {
		fatal("%v", err)
	}
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
