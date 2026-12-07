package main

import (
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestLoadConfig(t *testing.T) {
	ok := map[string]string{"STABLE_URL": "http://stable:8080", "CANDIDATE_URL": "http://candidate:8080", "DATABASE_URL": "postgres://app:app@postgres:5432/app"}
	c, err := loadConfig(env(ok))
	if err != nil || c.WindowSeconds != 10 || c.HoldWindows != 3 || c.MinCanaryRequests != 200 {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	tests := []struct{ key, val, wantVar string }{
		{"STABLE_URL", "nope", "STABLE_URL"},
		{"CANDIDATE_URL", "", "CANDIDATE_URL"},
		{"STABLE_URL", "ftp://stable:21", "STABLE_URL"},
		{"DATABASE_URL", "", "DATABASE_URL"},
		{"DATABASE_URL", "postgres://app@host:notaport/db", "DATABASE_URL"},
		{"WINDOW_SECONDS", "0", "WINDOW_SECONDS"},
		{"HOLD_WINDOWS", "abc", "HOLD_WINDOWS"},
		{"MIN_CANARY_REQUESTS", "-5", "MIN_CANARY_REQUESTS"},
	}
	for _, tc := range tests {
		m := map[string]string{}
		for k, v := range ok {
			m[k] = v
		}
		m[tc.key] = tc.val
		if _, err := loadConfig(env(m)); err == nil || !strings.Contains(err.Error(), tc.wantVar) {
			t.Errorf("%s=%q: error %v", tc.key, tc.val, err)
		}
	}
}
