// Command router sits in front of stable and candidate. Stub for T0; T8 replaces it.
package main

import (
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
)

const stubMetrics = `{"routing":{"mode":"canary","weight":0,"experimentId":"","split":"user"},` +
	`"load":{"rps":0,"users":20000,"sent":0,"dropped":0},` +
	`"faults":{"candidateErrorRate":0,"candidateExtraLatencyMs":0},` +
	`"canary":{"status":"idle","ladder":[1,5,25,50,100],"stepIndex":0,"held":0,"holdWindows":3,"minRequests":200,"windowSeconds":10,"errMargin":0.01,"p95Factor":1.5,"windows":[]},` +
	`"ab":{"experimentId":"","status":"idle","weight":50,"split":"user","pA":0.1,"pB":0.12,"peeking":false,"nA":0,"xA":0,"nB":0,"xB":0,"rateA":0,"rateB":0,"lift":0,"z":0,"p":1,"ciLow":0,"ciHigh":0,"requiredN":3841,"verdict":"Not enough data","peekVerdict":"","fixedVerdict":"",` +
	`"aa":{"running":false,"runsWanted":0,"runsDone":0,"peekFalseWinners":0,"fixedFalseWinners":0}}}`

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		resp, err := http.Get("http://127.0.0.1:9000/api/health")
		if err != nil || resp.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		os.Exit(0)
	}
	stable, err := url.Parse(os.Getenv("STABLE_URL"))
	if err != nil || stable.Host == "" {
		fmt.Fprintln(os.Stderr, "STABLE_URL must be a URL")
		os.Exit(1)
	}
	go func() {
		if err := http.ListenAndServe(":8080", httputil.NewSingleHostReverseProxy(stable)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}()
	mux := http.NewServeMux()
	mux.Handle("/", http.FileServer(http.Dir("/viz")))
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"status":"ok"}`)
	})
	mux.HandleFunc("GET /api/metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, stubMetrics)
	})
	if err := http.ListenAndServe(":9000", mux); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
