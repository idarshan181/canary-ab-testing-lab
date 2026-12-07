package appserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// newTest returns a handler with a recording sleep and fixed randomness.
func newTest(variant string, rnd float64) (http.Handler, *[]time.Duration) {
	var slept []time.Duration
	h := New(Config{
		Variant:     variant,
		BaseLatency: 20 * time.Millisecond,
		Jitter:      10 * time.Millisecond,
		Sleep:       func(d time.Duration) { slept = append(slept, d) },
		Rand:        func() float64 { return rnd },
	})
	return h, &slept
}

func do(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	return rec
}

func TestPagesDiffer(t *testing.T) {
	tests := []struct {
		variant, text, colour string
	}{
		{"A", "Buy now", "#1a6fe0"},
		{"B", "Get yours today", "#f08a1c"},
	}
	for _, tc := range tests {
		h, _ := newTest(tc.variant, 0.5)
		rec := do(h, "GET", "/", "")
		body := rec.Body.String()
		if rec.Code != 200 || !strings.Contains(body, tc.text) || !strings.Contains(body, tc.colour) {
			t.Errorf("variant %s: code %d, page missing %q or %q", tc.variant, rec.Code, tc.text, tc.colour)
		}
		if rec.Header().Get("X-Variant") != tc.variant {
			t.Errorf("variant %s: X-Variant = %q", tc.variant, rec.Header().Get("X-Variant"))
		}
		if !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
			t.Errorf("content type %q", rec.Header().Get("Content-Type"))
		}
	}
}

func TestBuyReturnsVariant(t *testing.T) {
	h, _ := newTest("B", 0.5)
	rec := do(h, "POST", "/buy", "")
	if got := strings.TrimSpace(rec.Body.String()); got != `{"ok":true,"variant":"B"}` {
		t.Errorf("body %q", got)
	}
	if rec.Header().Get("Content-Type") != "application/json" {
		t.Errorf("content type %q", rec.Header().Get("Content-Type"))
	}
}

func TestBaseLatencyJitter(t *testing.T) {
	tests := []struct {
		rnd  float64
		want time.Duration
	}{
		{0, 10 * time.Millisecond},
		{0.5, 20 * time.Millisecond},
		{1, 30 * time.Millisecond},
	}
	for _, tc := range tests {
		h, slept := newTest("A", tc.rnd)
		do(h, "GET", "/", "")
		do(h, "POST", "/buy", "")
		if len(*slept) != 2 || (*slept)[0] != tc.want || (*slept)[1] != tc.want {
			t.Errorf("rand %v: slept %v, want 2 x %v", tc.rnd, *slept, tc.want)
		}
	}
}

func TestFaults(t *testing.T) {
	h, slept := newTest("B", 0.5)
	if rec := do(h, "GET", "/admin/faults", ""); strings.TrimSpace(rec.Body.String()) != `{"errorRate":0,"extraLatencyMs":0}` {
		t.Errorf("default faults %q", rec.Body.String())
	}
	if rec := do(h, "POST", "/admin/faults", `{"errorRate":1,"extraLatencyMs":100}`); rec.Code != 200 {
		t.Fatalf("set faults: %d %s", rec.Code, rec.Body)
	}
	if rec := do(h, "GET", "/admin/faults", ""); strings.TrimSpace(rec.Body.String()) != `{"errorRate":1,"extraLatencyMs":100}` {
		t.Errorf("faults %q", rec.Body.String())
	}
	*slept = nil
	for _, path := range []string{"/", "/buy"} {
		method := "GET"
		if path == "/buy" {
			method = "POST"
		}
		if rec := do(h, method, path, ""); rec.Code != 500 {
			t.Errorf("%s with errorRate 1: %d", path, rec.Code)
		}
	}
	if len(*slept) != 2 || (*slept)[0] != 120*time.Millisecond {
		t.Errorf("sleeps %v, want 120ms each (base 20 + extra 100)", *slept)
	}
	*slept = nil
	rec := do(h, "GET", "/health", "")
	if rec.Code != 200 || len(*slept) != 0 {
		t.Errorf("/health under faults: code %d, sleeps %v", rec.Code, *slept)
	}
}

func TestFaultErrorRateIsProbability(t *testing.T) {
	h, _ := newTest("B", 0.3)
	do(h, "POST", "/admin/faults", `{"errorRate":0.5}`)
	if rec := do(h, "GET", "/", ""); rec.Code != 500 {
		t.Errorf("rand 0.3 < 0.5 should fail, got %d", rec.Code)
	}
	h, _ = newTest("B", 0.7)
	do(h, "POST", "/admin/faults", `{"errorRate":0.5}`)
	if rec := do(h, "GET", "/", ""); rec.Code != 200 {
		t.Errorf("rand 0.7 >= 0.5 should pass, got %d", rec.Code)
	}
}

func TestFaultsValidation(t *testing.T) {
	h, _ := newTest("B", 0.5)
	for _, body := range []string{`{"errorRate":2}`, `{"errorRate":-0.1}`, `{"extraLatencyMs":-1}`, `{"extraLatencyMs":5001}`, `nope`} {
		if rec := do(h, "POST", "/admin/faults", body); rec.Code != 400 {
			t.Errorf("%s: code %d, want 400", body, rec.Code)
		}
	}
	// Omitted fields keep their value.
	do(h, "POST", "/admin/faults", `{"errorRate":0.25,"extraLatencyMs":7}`)
	do(h, "POST", "/admin/faults", `{"extraLatencyMs":9}`)
	if got := strings.TrimSpace(do(h, "GET", "/admin/faults", "").Body.String()); got != `{"errorRate":0.25,"extraLatencyMs":9}` {
		t.Errorf("faults %q", got)
	}
}

func TestFaultsUnknownFieldAndConcurrentUpdates(t *testing.T) {
	h, _ := newTest("B", 0.5)
	if rec := do(h, "POST", "/admin/faults", `{"errorRat":0.5}`); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown field: %d", rec.Code)
	}
	if rec := do(h, "POST", "/admin/faults", `{"errorRate":0.5,"pad":"`+strings.Repeat("x", 5000)+`"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("oversize body: %d", rec.Code)
	}
	// Two writers each set one field; neither update may be lost.
	var wg sync.WaitGroup
	for _, body := range []string{`{"errorRate":0.25}`, `{"extraLatencyMs":7}`} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				do(h, "POST", "/admin/faults", body)
			}
		}()
	}
	wg.Wait()
	if got := strings.TrimSpace(do(h, "GET", "/admin/faults", "").Body.String()); got != `{"errorRate":0.25,"extraLatencyMs":7}` {
		t.Errorf("faults %q", got)
	}
}
