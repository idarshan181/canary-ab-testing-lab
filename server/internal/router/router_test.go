package router

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"canarylab/internal/abtest"
	"canarylab/internal/store"
	"canarylab/internal/store/memstore"
	"canarylab/internal/window"
)

type fixture struct {
	r      *Router
	win    *window.Recorder
	tr     *abtest.Tracker
	st     *memstore.Store
	hitsA  *atomic.Int64
	hitsB  *atomic.Int64
	routed []string
}

// seq returns a Rand that plays values in order, then repeats the last.
func seq(vals ...float64) func() float64 {
	i := 0
	return func() float64 {
		v := vals[min(i, len(vals)-1)]
		i++
		return v
	}
}

// backend answers 200, or 500 on every failEvery-th request when failEvery > 0.
func backend(hits *atomic.Int64, failEvery int64) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if failEvery > 0 && n%failEvery == 0 {
			http.Error(w, "boom", 500)
			return
		}
		w.Write([]byte("ok"))
	}))
}

func newFixture(t *testing.T, rnd func() float64, candFailEvery int64) *fixture {
	t.Helper()
	f := &fixture{win: window.New(), tr: abtest.New(nil), st: memstore.New(), hitsA: new(atomic.Int64), hitsB: new(atomic.Int64)}
	a, b := backend(f.hitsA, 0), backend(f.hitsB, candFailEvery)
	t.Cleanup(a.Close)
	t.Cleanup(b.Close)
	au, _ := url.Parse(a.URL)
	bu, _ := url.Parse(b.URL)
	f.r = New(Config{Stable: au, Candidate: bu, Store: f.st, Window: f.win, Tracker: f.tr, Rand: rnd,
		OnRouted: func(v string, _ int, _ time.Duration) { f.routed = append(f.routed, v) }})
	return f
}

func (f *fixture) do(method, path string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(""))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.r.ServeHTTP(rec, req)
	return rec
}

func (f *fixture) startAB(split string) {
	f.tr.Start(abtest.Config{ID: "exp-1", Weight: 50, PA: 0.1, PB: 0.12, Split: split})
	f.r.SetTable(Table{Mode: "ab", Weight: 50, ExperimentID: "exp-1", Split: split})
}

func TestCanaryByRequest(t *testing.T) {
	f := newFixture(t, seq(0.1, 0.3, 0.2, 0.9), 0)
	f.r.SetTable(Table{Mode: "canary", Weight: 25, Split: "user"})
	var got []string
	for i := 0; i < 4; i++ {
		rec := f.do("GET", "/", nil)
		got = append(got, rec.Header().Get("X-Variant"))
	}
	if strings.Join(got, "") != "BABA" {
		t.Errorf("variants %v, want B A B A", got)
	}
	w := f.win.Close(time.Now())
	if w.Candidate.Requests != 2 || w.Stable.Requests != 2 {
		t.Errorf("window = %+v", w)
	}
	if f.hitsA.Load() != 2 || f.hitsB.Load() != 2 {
		t.Errorf("backend hits A %d B %d", f.hitsA.Load(), f.hitsB.Load())
	}
	if strings.Join(f.routed, "") != "BABA" {
		t.Errorf("OnRouted saw %v", f.routed)
	}
}

func TestForcedVariantRecordsNothing(t *testing.T) {
	f := newFixture(t, seq(0.99), 0)
	f.r.SetTable(Table{Mode: "canary", Weight: 0})
	rec := f.do("GET", "/", map[string]string{"X-Force-Variant": "B"})
	if rec.Header().Get("X-Variant") != "B" || f.hitsB.Load() != 1 {
		t.Errorf("forced: variant %q hitsB %d", rec.Header().Get("X-Variant"), f.hitsB.Load())
	}
	if w := f.win.Close(time.Now()); w.Candidate.Requests+w.Stable.Requests != 0 || len(f.routed) != 0 {
		t.Errorf("forced request recorded: %+v %v", w, f.routed)
	}
	// Forced in an A/B test: no cookie, no exposure.
	f.startAB("user")
	f.do("GET", "/", map[string]string{"X-Force-Variant": "A", "Cookie": "uid=u00042"})
	if s := f.tr.Snapshot(); s.NA+s.NB != 0 {
		t.Errorf("forced exposure counted: %+v", s)
	}
}

func TestBlueGreen(t *testing.T) {
	f := newFixture(t, seq(0.5), 0)
	f.r.SetTable(Table{Mode: "bluegreen", Weight: 100})
	for i := 0; i < 5; i++ {
		if v := f.do("GET", "/", nil).Header().Get("X-Variant"); v != "B" {
			t.Fatalf("weight 100: %s", v)
		}
	}
	f.r.SetTable(Table{Mode: "bluegreen", Weight: 0})
	if v := f.do("GET", "/", nil).Header().Get("X-Variant"); v != "A" {
		t.Errorf("weight 0: %s", v)
	}
}

func TestABUserSplit(t *testing.T) {
	f := newFixture(t, seq(0.5), 0)
	f.startAB("user")

	rec := f.do("GET", "/", nil)
	if c := rec.Header().Get("Set-Cookie"); !strings.HasPrefix(c, "uid=v-") || !strings.Contains(c, "Max-Age=31536000") || !strings.Contains(c, "SameSite=Lax") {
		t.Errorf("Set-Cookie = %q", c)
	}

	// u00042: bucket 27 < 50 so B, every time, one exposure.
	for i := 0; i < 10; i++ {
		rec := f.do("GET", "/", map[string]string{"Cookie": "uid=u00042"})
		if v := rec.Header().Get("X-Variant"); v != "B" {
			t.Fatalf("visit %d: %s", i, v)
		}
		if rec.Header().Get("Set-Cookie") != "" {
			t.Error("cookie set for a known uid")
		}
	}
	before := f.tr.Snapshot()

	f.do("POST", "/buy", map[string]string{"Cookie": "uid=u00042"})
	after := f.tr.Snapshot()
	if after.XB != before.XB+1 || after.XA != before.XA {
		t.Errorf("conversion not attributed to B: %+v -> %+v", before, after)
	}
	f.do("POST", "/buy", map[string]string{"Cookie": "uid=u00042"})
	if again := f.tr.Snapshot(); again.XA+again.XB != after.XA+after.XB {
		t.Error("second buy counted")
	}
	f.do("POST", "/buy", map[string]string{"Cookie": "uid=u00001"}) // never visited
	if again := f.tr.Snapshot(); again.XA+again.XB != after.XA+after.XB {
		t.Error("buy without exposure counted")
	}
}

func TestABUserSplitOneExposure(t *testing.T) {
	f := newFixture(t, seq(0.5), 0)
	f.startAB("user")
	for i := 0; i < 10; i++ {
		f.do("GET", "/", map[string]string{"Cookie": "uid=u00042"})
	}
	if s := f.tr.Snapshot(); s.NA != 0 || s.NB != 1 {
		t.Errorf("exposures A %d B %d, want 0 and 1", s.NA, s.NB)
	}
}

func TestABRequestSplit(t *testing.T) {
	f := newFixture(t, seq(0.1, 0.9, 0.2, 0.8), 0)
	f.startAB("request")
	var got string
	for i := 0; i < 4; i++ {
		got += f.do("GET", "/", map[string]string{"Cookie": "uid=u00042"}).Header().Get("X-Variant")
	}
	if got != "BABA" {
		t.Errorf("variants %s, want BABA", got)
	}
	if s := f.tr.Snapshot(); s.NA+s.NB != 1 || s.NB != 1 {
		t.Errorf("exposures %+v, want exactly one (first variant B)", s)
	}
}

func TestNoRecordingUnlessRunning(t *testing.T) {
	f := newFixture(t, seq(0.5), 0)
	f.startAB("user")
	f.tr.Stop()
	f.do("GET", "/", map[string]string{"Cookie": "uid=u00042"})
	if _, ins, _ := f.st.RecordConversion(t.Context(), "u00042", "exp-1"); ins {
		t.Error("exposure stored for an idle experiment")
	}
	f.tr.Start(abtest.Config{ID: "exp-1", Weight: 50, PA: 0.1, PB: 0.12})
	f.do("GET", "/", map[string]string{"Cookie": "uid=u00042"})
	f.tr.Stop()
	f.do("POST", "/buy", map[string]string{"Cookie": "uid=u00042"})
	if s := f.tr.Snapshot(); s.XA+s.XB != 0 {
		t.Errorf("conversion counted while idle: %+v", s)
	}
}

func TestOldExperimentIDRecordsNothing(t *testing.T) {
	f := newFixture(t, seq(0.5), 0)
	f.startAB("user") // table and tracker say exp-1
	// The tracker moves on to exp-2 while the table still routes under exp-1.
	f.tr.Start(abtest.Config{ID: "exp-2", Weight: 50, PA: 0.1, PB: 0.12, Split: "user"})
	f.do("GET", "/", map[string]string{"Cookie": "uid=u00042"})
	if s := f.tr.Snapshot(); s.NA+s.NB != 0 {
		t.Errorf("old-id request counted in the new experiment: %+v", s)
	}
	for _, exp := range []string{"exp-1", "exp-2"} {
		if ins, _ := f.st.RecordExposure(t.Context(), "u00042", exp, "B"); !ins {
			t.Errorf("a row was stored for %s", exp)
		}
	}
}

func TestDoneExperimentRecordsNothing(t *testing.T) {
	f := newFixture(t, seq(0.5), 0)
	f.startAB("user")
	f.do("GET", "/", map[string]string{"Cookie": "uid=u00042"}) // exposure while running
	for f.tr.Status() == abtest.Running {
		f.tr.AddExposure("A")
		f.tr.AddExposure("B")
	}
	before := f.tr.Snapshot()
	f.do("GET", "/", map[string]string{"Cookie": "uid=u00001"})
	f.do("POST", "/buy", map[string]string{"Cookie": "uid=u00042"})
	if after := f.tr.Snapshot(); after != before {
		t.Errorf("counts moved after done:\n%+v\n%+v", before, after)
	}
	if ins, _ := f.st.RecordExposure(t.Context(), "u00001", "exp-1", "B"); !ins {
		t.Error("exposure stored for a done experiment")
	}
	if _, ins, _ := f.st.RecordConversion(t.Context(), "u00042", "exp-1"); !ins {
		t.Error("conversion stored for a done experiment")
	}
}

type failingStore struct{ store.Store }

func (failingStore) RecordExposure(context.Context, string, string, string) (bool, error) {
	return false, errors.New("db down")
}

func TestStoreErrorsCounted(t *testing.T) {
	f := newFixture(t, seq(0.5), 0)
	f.r.cfg.Store = failingStore{f.st}
	f.startAB("user")
	for i := 0; i < 3; i++ {
		f.do("GET", "/", map[string]string{"Cookie": "uid=u00042"})
	}
	if f.r.StoreErrors() != 3 {
		t.Errorf("store errors = %d, want 3", f.r.StoreErrors())
	}
	if s := f.tr.Snapshot(); s.NA+s.NB != 0 {
		t.Errorf("exposure counted despite store error: %+v", s)
	}
}

func TestInvalidUIDCookieIsReplaced(t *testing.T) {
	f := newFixture(t, seq(0.5), 0)
	f.startAB("user")
	for _, bad := range []string{"has.dot", "a b", strings.Repeat("x", 65)} {
		rec := f.do("GET", "/", map[string]string{"Cookie": "uid=" + bad})
		if !strings.HasPrefix(rec.Header().Get("Set-Cookie"), "uid=v-") {
			t.Errorf("cookie %q kept: %q", bad, rec.Header().Get("Set-Cookie"))
		}
	}
	if rec := f.do("GET", "/", map[string]string{"Cookie": "uid=" + strings.Repeat("x", 64)}); rec.Header().Get("Set-Cookie") != "" {
		t.Error("a valid 64 character uid was replaced")
	}
}

func TestBackendDownIs502AndError(t *testing.T) {
	f := newFixture(t, seq(0.9), 0)
	dead, _ := url.Parse("http://127.0.0.1:1")
	f.r = New(Config{Stable: dead, Candidate: dead, Store: f.st, Window: f.win, Tracker: f.tr, Rand: seq(0.9)})
	f.r.SetTable(Table{Mode: "canary", Weight: 0})
	rec := f.do("GET", "/", nil)
	if rec.Code != 502 || rec.Header().Get("X-Variant") != "A" {
		t.Errorf("code %d variant %q", rec.Code, rec.Header().Get("X-Variant"))
	}
	if w := f.win.Close(time.Now()); w.Stable.Errors != 1 {
		t.Errorf("window %+v", w)
	}
}
