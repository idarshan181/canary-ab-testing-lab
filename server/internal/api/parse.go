package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
)

// apiErr is the 400 body: {"error": message, "field": field}.
type apiErr struct {
	Error string `json:"error"`
	Field string `json:"field"`
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	b, err := json.Marshal(v)
	if err != nil { // a bug, not a client error: say so instead of sending a half body
		log.Printf("api: cannot marshal response: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(code)
	w.Write(append(b, '\n'))
}

func writeErr(w http.ResponseWriter, code int, field, msg string) {
	writeJSON(w, code, apiErr{Error: msg, Field: field})
}

// parser reads optional fields from a JSON object. The first problem sticks in err;
// later calls return their defaults so a handler can read everything and check err once.
type parser struct {
	m   map[string]json.RawMessage
	err *apiErr
}

// newParser reads the body as a JSON object. An empty body is an empty object.
func newParser(r *http.Request) *parser {
	p := &parser{m: map[string]json.RawMessage{}}
	b, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		p.fail("", "cannot read body")
		return p
	}
	if len(b) == 0 {
		return p
	}
	if err := json.Unmarshal(b, &p.m); err != nil || p.m == nil {
		p.fail("", "body must be a JSON object")
	}
	return p
}

func (p *parser) fail(field, msg string) {
	if p.err == nil {
		p.err = &apiErr{Error: msg, Field: field}
	}
}

func (p *parser) has(name string) bool { _, ok := p.m[name]; return ok }

// integer reads a whole number in [lo, hi], or def when absent.
func (p *parser) integer(name string, lo, hi, def int) int {
	raw, ok := p.m[name]
	if !ok {
		return def
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err != nil || f != math.Trunc(f) {
		p.fail(name, name+" must be an integer")
		return def
	}
	if f < float64(lo) || f > float64(hi) {
		p.fail(name, fmt.Sprintf("%s must be between %d and %d", name, lo, hi))
		return def
	}
	return int(f)
}

// float reads a number in [lo, hi], or def when absent.
func (p *parser) float(name string, lo, hi, def float64) float64 {
	raw, ok := p.m[name]
	if !ok {
		return def
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err != nil {
		p.fail(name, name+" must be a number")
		return def
	}
	if f < lo || f > hi {
		p.fail(name, fmt.Sprintf("%s must be between %g and %g", name, lo, hi))
		return def
	}
	return f
}

// prob reads a conversion rate: above 0 and at most max (0.98 for a baseline, since RequiredN
// breaks when baseline + 2 points reaches 1; just under 1 for a variant B rate).
func (p *parser) prob(name string, max, def float64) float64 {
	f := p.float(name, 0, 1, def)
	if p.err == nil && (f <= 0 || f > max) {
		p.fail(name, fmt.Sprintf("%s must be above 0 and at most %g", name, max))
	}
	return f
}

// str reads a string that must be one of allowed (any non-empty string when allowed is empty).
func (p *parser) str(name, def string, allowed ...string) string {
	raw, ok := p.m[name]
	if !ok {
		return def
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil || s == "" {
		p.fail(name, name+" must be a non-empty string")
		return def
	}
	if len(allowed) > 0 {
		for _, a := range allowed {
			if s == a {
				return s
			}
		}
		p.fail(name, fmt.Sprintf("%s must be one of %v", name, allowed))
		return def
	}
	return s
}

func (p *parser) boolean(name string, def bool) bool {
	raw, ok := p.m[name]
	if !ok {
		return def
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err != nil {
		p.fail(name, name+" must be true or false")
		return def
	}
	return b
}

// done writes the 400 and returns true when a field was bad.
func (p *parser) done(w http.ResponseWriter) bool {
	if p.err == nil {
		return false
	}
	writeJSON(w, http.StatusBadRequest, p.err)
	return true
}

var errUnreachable = errors.New("candidate unreachable")
