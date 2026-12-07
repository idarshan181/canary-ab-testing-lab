package main

import (
	"fmt"
	"net/url"
	"strconv"
)

type config struct {
	StableURL, CandidateURL *url.URL
	DatabaseURL             string
	WindowSeconds           int
	HoldWindows             int
	MinCanaryRequests       int
}

// loadConfig reads and validates the environment. Errors name the variable.
func loadConfig(getenv func(string) string) (config, error) {
	var c config
	var err error
	if c.StableURL, err = urlVar(getenv, "STABLE_URL"); err != nil {
		return c, err
	}
	if c.CandidateURL, err = urlVar(getenv, "CANDIDATE_URL"); err != nil {
		return c, err
	}
	if c.DatabaseURL = getenv("DATABASE_URL"); c.DatabaseURL == "" {
		return c, fmt.Errorf("DATABASE_URL is required")
	}
	if c.WindowSeconds, err = intVar(getenv, "WINDOW_SECONDS", 10); err != nil {
		return c, err
	}
	if c.HoldWindows, err = intVar(getenv, "HOLD_WINDOWS", 3); err != nil {
		return c, err
	}
	c.MinCanaryRequests, err = intVar(getenv, "MIN_CANARY_REQUESTS", 200)
	return c, err
}

func urlVar(getenv func(string) string, name string) (*url.URL, error) {
	u, err := url.Parse(getenv(name))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("%s must be a URL like http://host:8080, got %q", name, getenv(name))
	}
	return u, nil
}

// intVar reads a positive integer, or def when unset.
func intVar(getenv func(string) string, name string, def int) (int, error) {
	v := getenv(name)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%s must be a positive integer, got %q", name, v)
	}
	return n, nil
}
