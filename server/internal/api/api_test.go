package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"canarylab/internal/abtest"
	"canarylab/internal/canary"
	"canarylab/internal/events"
	"canarylab/internal/loadgen"
	"canarylab/internal/router"
	"canarylab/internal/store/memstore"
	"canarylab/internal/window"
)

type env struct {
	s       *Server
	h       http.Handler
	r       *router.Router
	win     *window.Recorder
	tr      *abtest.Tracker
	hub     *events.Hub
	traffic *httptest.Server
	faults  func(float64, int) error
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{win: window.New(), hub: events.NewHub()}
	be := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }))
	t.Cleanup(be.Close)
	u, _ := url.Parse(be.URL)
	e.tr = abtest.New(func(id, v string) { e.hub.Publish("verdict", map[string]string{"experimentId": id, "verdict": v}) })
	e.r = router.New(router.Config{Stable: u, Candidate: u, Store: memstore.New(), Window: e.win, Tracker: e.tr, Rand: func() float64 { return 0.5 }})
	e.traffic = httptest.NewServer(e.r)
	t.Cleanup(e.traffic.Close)
	e.s = New(Config{
		Router: e.r, Window: e.win, Tracker: e.tr, Hub: e.hub, Canary: canary.DefaultConfig(), WindowSeconds: 10,
		Load:       loadgen.New(loadgen.Config{BaseURL: e.traffic.URL, Params: func() loadgen.Params { return loadgen.Params{} }}),
		TrafficURL: e.traffic.URL, AAPoll: 5 * time.Millisecond,
		SetFaults: func(_ context.Context, rate float64, ms int) error {
			if e.faults != nil {
				return e.faults(rate, ms)
			}
			return nil
		},
	})
	e.h = e.s.Handler()
	return e
}

func (e *env) post(path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, httptest.NewRequest("POST", path, strings.NewReader(body)))
	return rec
}

func (e *env) get(path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	return rec
}

func TestValidation(t *testing.T) {
	tests := []struct{ name, path, body, field string }{
		{"mode x", "/api/mode", `{"mode":"x","weight":0}`, "mode"},
		{"weight 101", "/api/mode", `{"mode":"canary","weight":101}`, "weight"},
		{"weight -1", "/api/mode", `{"mode":"canary","weight":-1}`, "weight"},
		{"weight 2.5", "/api/mode", `{"mode":"canary","weight":2.5}`, "weight"},
		{"bluegreen 50", "/api/mode", `{"mode":"bluegreen","weight":50}`, "weight"},
		{"not an object", "/api/mode", `[1]`, ""},
		{"pA 1.5", "/api/ab/start", `{"pA":1.5}`, "pA"},
		{"pA 0.99", "/api/ab/start", `{"pA":0.99}`, "pA"},
		{"pB 1.5", "/api/ab/start", `{"pB":1.5}`, "pB"},
		{"pB -0.1", "/api/ab/start", `{"pB":-0.1}`, "pB"},
		{"ab weight 0", "/api/ab/start", `{"weight":0}`, "weight"},
		{"ab split x", "/api/ab/start", `{"split":"x"}`, "split"},
		{"aa p 0.99", "/api/ab/aa", `{"p":0.99}`, "p"},
		{"aa runs 0", "/api/ab/aa", `{"runs":0}`, "runs"},
		{"rps 6000", "/api/load", `{"rps":6000}`, "rps"},
		{"users 50", "/api/load", `{"users":50}`, "users"},
		{"error rate 2", "/api/faults", `{"candidateErrorRate":2}`, "candidateErrorRate"},
		{"latency 5001", "/api/faults", `{"candidateExtraLatencyMs":5001}`, "candidateExtraLatencyMs"},
		{"split x", "/api/ab/split", `{"split":"x"}`, "split"},
		{"peeking missing", "/api/ab/peeking", `{}`, "on"},
	}
	for _, tc := range tests {
		e := newEnv(t)
		rec := e.post(tc.path, tc.body)
		var got apiErr
		json.Unmarshal(rec.Body.Bytes(), &got)
		if rec.Code != 400 || got.Field != tc.field || got.Error == "" {
			t.Errorf("%s: %d %s", tc.name, rec.Code, rec.Body)
		}
	}
	e := newEnv(t)
	if rec := e.post("/api/ab/start", `{"experimentId":"exp-1"}`); rec.Code != 200 {
		t.Fatalf("first start: %d %s", rec.Code, rec.Body)
	}
	rec := e.post("/api/ab/start", `{"experimentId":"exp-1"}`)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), `"field":"experimentId"`) {
		t.Errorf("reused id: %d %s", rec.Code, rec.Body)
	}
	rec = e.get("/api/bucket")
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), `"field":"uid"`) {
		t.Errorf("missing uid: %d %s", rec.Code, rec.Body)
	}
	if rec = e.get("/api/bucket?uid=u1&visits=21"); rec.Code != 400 {
		t.Errorf("visits 21: %d", rec.Code)
	}
}

// keys lists the JSON paths in a decoded body, objects only (arrays are leaves).
func keys(prefix string, v any, out map[string]bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return
	}
	for k, c := range m {
		out[prefix+k] = true
		keys(prefix+k+".", c, out)
	}
}

func TestMetricsHasEveryContractField(t *testing.T) {
	e := newEnv(t)
	var body any
	if err := json.Unmarshal(e.get("/api/metrics").Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	keys("", body, got)
	want := strings.Fields(`routing routing.mode routing.weight routing.experimentId routing.split
load load.rps load.users load.sent load.dropped faults faults.candidateErrorRate faults.candidateExtraLatencyMs
canary canary.status canary.ladder canary.stepIndex canary.held canary.holdWindows canary.minRequests canary.windowSeconds canary.errMargin canary.p95Factor canary.windows
ab ab.experimentId ab.status ab.weight ab.split ab.pA ab.pB ab.peeking ab.nA ab.xA ab.nB ab.xB ab.rateA ab.rateB ab.lift ab.z ab.p ab.ciLow ab.ciHigh ab.requiredN ab.verdict ab.peekVerdict ab.fixedVerdict
ab.aa ab.aa.running ab.aa.runsWanted ab.aa.runsDone ab.aa.peekFalseWinners ab.aa.fixedFalseWinners`)
	for _, k := range want {
		if !got[k] {
			t.Errorf("missing %s", k)
		}
	}
	if body := e.get("/api/metrics").Body.String(); !strings.Contains(body, `"windows":[]`) || strings.Contains(body, "null") {
		t.Errorf("fresh metrics must have empty arrays and no null: %s", body)
	}
	if !got["storeErrors"] {
		t.Error("missing storeErrors")
	}
}

func TestEventsStartsWithMetrics(t *testing.T) {
	e := newEnv(t)
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Scan()
	first := sc.Text()
	sc.Scan()
	if first != "event: metrics" || !strings.HasPrefix(sc.Text(), "data: {\"routing\"") {
		t.Errorf("first frame: %q %q", first, sc.Text())
	}
}

func TestBucketInspector(t *testing.T) {
	e := newEnv(t)
	e.post("/api/ab/start", `{"experimentId":"exp-1","weight":50}`)
	var got bucketResp
	rec := e.get("/api/bucket?uid=u00042")
	json.Unmarshal(rec.Body.Bytes(), &got)
	if got.Hash != 1076386627 || got.Bucket != 27 || got.Variant != "B" || got.ExperimentID != "exp-1" || got.Weight != 50 || got.Split != "user" {
		t.Errorf("bucket = %+v", got)
	}
	// Real visits through the traffic plane: with the stub backend every response lacks the app's own
	// header, so the router's X-Variant is what comes back, and in split user it is always the same.
	rec = e.get("/api/bucket?uid=u00042&visits=10")
	json.Unmarshal(rec.Body.Bytes(), &got)
	if len(got.Visits) != 10 {
		t.Fatalf("visits %v", got.Visits)
	}
	for _, v := range got.Visits {
		if v != "B" {
			t.Errorf("visits %v", got.Visits)
			break
		}
	}
	if s := e.tr.Snapshot(); s.NB != 1 {
		t.Errorf("exposures %+v, want one B", s)
	}
}

func TestBucketWithoutExperiment(t *testing.T) {
	e := newEnv(t)
	var got bucketResp
	json.Unmarshal(e.get("/api/bucket?uid=u00042").Body.Bytes(), &got)
	if got.ExperimentID != "" || got.Weight != 50 || (got.Bucket < 50) != (got.Variant == "B") {
		t.Errorf("bucket = %+v", got)
	}
}

func feed(e *env, cand int, errs int) {
	for i := 0; i < 1000; i++ {
		e.win.Record("A", 29*time.Millisecond, false)
	}
	for i := 0; i < cand; i++ {
		e.win.Record("B", 29*time.Millisecond, i < errs)
	}
}

func TestCanaryLoop(t *testing.T) {
	e := newEnv(t)
	ch, cancel := e.hub.Subscribe()
	defer cancel()
	rec := e.post("/api/canary/start", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"weight":1`) || !strings.Contains(rec.Body.String(), `"mode":"canary"`) {
		t.Fatalf("start: %s", rec.Body)
	}
	for i := 0; i < 3; i++ {
		feed(e, 300, 0)
		e.s.Tick(time.Unix(int64(10*i), 0))
	}
	m := e.s.Metrics()
	if m.Routing.Weight != 5 || m.Canary.StepIndex != 1 || len(m.Canary.Windows) != 3 || m.Canary.Windows[2].Decision != "promote" || m.Canary.Windows[0].Decision != "hold" {
		t.Errorf("after 3 windows: %+v", m.Canary)
	}
	// Rollback at once on 10% candidate errors.
	feed(e, 300, 30)
	e.s.Tick(time.Unix(40, 0))
	m = e.s.Metrics()
	if m.Routing.Weight != 0 || m.Canary.Status != canary.RolledBack {
		t.Errorf("after rollback: %+v %+v", m.Routing, m.Canary)
	}
	var types []string
	for len(ch) > 0 {
		types = append(types, (<-ch).Type)
	}
	joined := strings.Join(types, ",")
	if strings.Count(joined, "promoted") != 1 || strings.Count(joined, "rolled_back") != 1 || strings.Count(joined, "window") != 4 {
		t.Errorf("events %s", joined)
	}
}

func TestWindowsKeepLast30(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 35; i++ {
		e.s.Tick(time.Unix(int64(i), 0))
	}
	w := e.s.Metrics().Canary.Windows
	if len(w) != 30 || w[0].At.Unix() != 5 {
		t.Errorf("%d windows, first at %v", len(w), w[0].At)
	}
}

// A finished canary must not push its weight back after a mode change.
func TestCompleteCanaryDoesNotOverrideLaterMode(t *testing.T) {
	e := newEnv(t)
	e.post("/api/canary/start", "")
	for i := 0; i < 12; i++ {
		feed(e, 300, 0)
		e.s.Tick(time.Unix(int64(i), 0))
	}
	if m := e.s.Metrics(); m.Canary.Status != canary.Complete || m.Routing.Weight != 100 {
		t.Fatalf("not complete: %+v %+v", m.Canary, m.Routing)
	}
	e.post("/api/mode", `{"mode":"bluegreen","weight":0}`)
	feed(e, 300, 0)
	e.s.Tick(time.Unix(100, 0))
	m := e.s.Metrics()
	if m.Routing.Weight != 0 || m.Routing.Mode != "bluegreen" || m.Canary.Status != canary.Idle {
		t.Errorf("after mode change: %+v %+v", m.Routing, m.Canary)
	}
}

func TestModeAndABStopOtherThings(t *testing.T) {
	e := newEnv(t)
	e.post("/api/canary/start", "")
	e.post("/api/ab/start", `{"experimentId":"x"}`)
	m := e.s.Metrics()
	if m.Canary.Status != canary.Aborted || m.Routing.Mode != "ab" || m.AB.Status != abtest.Running {
		t.Fatalf("ab start: %+v", m)
	}
	e.post("/api/mode", `{"mode":"canary","weight":10}`)
	m = e.s.Metrics()
	if m.AB.Status != abtest.Idle || m.Canary.Status != canary.Idle || m.Routing.Weight != 10 {
		t.Errorf("mode: %+v", m)
	}
	e.post("/api/ab/split", `{"split":"request"}`)
	if e.s.Metrics().AB.Split != "request" {
		t.Error("split not reflected")
	}
	e.post("/api/ab/start", `{"peeking":true}`)
	if !e.s.Metrics().AB.Peeking {
		t.Error("peeking from start not applied")
	}
	if rec := e.post("/api/ab/peeking", `{"on":false}`); rec.Code != 200 || e.s.Metrics().AB.Peeking {
		t.Errorf("peeking off: %d", rec.Code)
	}
}

func TestFaultsForwarding(t *testing.T) {
	e := newEnv(t)
	var gotRate float64
	var gotMs int
	e.faults = func(r float64, ms int) error { gotRate, gotMs = r, ms; return nil }
	rec := e.post("/api/faults", `{"candidateErrorRate":0.05}`)
	if rec.Code != 200 || gotRate != 0.05 || gotMs != 0 {
		t.Fatalf("%d %s %v %v", rec.Code, rec.Body, gotRate, gotMs)
	}
	e.post("/api/faults", `{"candidateExtraLatencyMs":100}`) // keeps the error rate
	if gotRate != 0.05 || gotMs != 100 {
		t.Errorf("omitted field not kept: %v %v", gotRate, gotMs)
	}
	e.faults = func(float64, int) error { return errors.New("down") }
	rec = e.post("/api/faults", `{"candidateErrorRate":0.5}`)
	if rec.Code != 502 || strings.TrimSpace(rec.Body.String()) != `{"error":"candidate unreachable","field":""}` {
		t.Errorf("unreachable: %d %s", rec.Code, rec.Body)
	}
	if e.s.Metrics().Faults.CandidateErrorRate != 0.05 {
		t.Error("failed forward changed stored faults")
	}
}

func TestLoadEndpoint(t *testing.T) {
	e := newEnv(t)
	rec := e.post("/api/load", `{"rps":3000}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"rps":3000`) || !strings.Contains(rec.Body.String(), `"users":20000`) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	e.post("/api/load", `{"users":500}`)
	if st := e.s.Metrics().Load; st.RPS != 3000 || st.Users != 500 {
		t.Errorf("%+v", st)
	}
}

func TestAARunner(t *testing.T) {
	e := newEnv(t)
	rec := e.post("/api/ab/aa", `{"runs":2,"p":0.1,"weight":50}`)
	if rec.Code != 200 || !e.tr.Snapshot().AA.Running {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	deadline := time.Now().Add(10 * time.Second)
	for e.tr.Snapshot().AA.RunsDone < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("A/A did not finish: %+v", e.tr.Snapshot())
		}
		// Stand in for the load generator: feed the running experiment until it is done.
		if e.tr.Status() == abtest.Running {
			e.tr.AddExposure("A")
			e.tr.AddExposure("B")
		} else {
			time.Sleep(time.Millisecond)
		}
	}
	m := e.s.Metrics()
	if m.AB.AA.Running || m.AB.AA.RunsDone != 2 || m.Routing.Mode != "ab" || !strings.HasPrefix(m.AB.ExperimentID, "aa-") || !strings.HasSuffix(m.AB.ExperimentID, "-2") {
		t.Errorf("after A/A: %+v routing %+v", m.AB, m.Routing)
	}
}

func TestABStartStopsAA(t *testing.T) {
	e := newEnv(t)
	e.post("/api/ab/aa", `{"runs":5}`)
	e.post("/api/ab/start", `{"experimentId":"manual"}`)
	e.s.aaWG.Wait() // the runner has exited, so it can no longer replace the experiment
	m := e.s.Metrics()
	if m.AB.AA.Running || m.AB.ExperimentID != "manual" || m.Routing.ExperimentID != "manual" {
		t.Errorf("%+v %+v", m.AB, m.Routing)
	}
}

func TestAbortLogsOnlyWhenRunning(t *testing.T) {
	e := newEnv(t)
	ch, cancel := e.hub.Subscribe()
	defer cancel()
	rec := e.post("/api/canary/abort", "")
	if rec.Code != http.StatusOK || len(ch) != 0 {
		t.Errorf("idle abort: code %d, %d events", rec.Code, len(ch))
	}
	e.post("/api/canary/start", "")
	for len(ch) > 0 {
		<-ch
	}
	e.post("/api/canary/abort", "")
	if ev := <-ch; ev.Type != "log" || !strings.Contains(string(ev.Data), "Canary aborted") {
		t.Errorf("running abort event: %+v", ev)
	}
	if e.s.Metrics().Canary.Status != canary.Aborted || e.s.Metrics().Routing.Weight != 0 {
		t.Errorf("%+v", e.s.Metrics().Canary)
	}
}

func TestWindowTimestampWholeSecondsUTC(t *testing.T) {
	e := newEnv(t)
	e.s.Tick(time.Date(2026, 12, 7, 14, 2, 10, 987654321, time.FixedZone("x", 3600)))
	at := e.s.Metrics().Canary.Windows[0].At
	if at.Nanosecond() != 0 || at.Location() != time.UTC {
		t.Errorf("at = %v", at)
	}
}
