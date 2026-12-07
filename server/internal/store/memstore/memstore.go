// Package memstore is the in-memory store.Store used by fast tests.
package memstore

import (
	"context"
	"sync"
)

type key struct{ experimentID, uid string }

// Store keeps exposures and conversions in maps.
type Store struct {
	mu        sync.Mutex
	exposures map[key]string
	converted map[key]bool
}

// New returns an empty Store.
func New() *Store {
	return &Store{exposures: map[key]string{}, converted: map[key]bool{}}
}

// RecordExposure implements store.Store.
func (s *Store) RecordExposure(_ context.Context, uid, experimentID, variant string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key{experimentID, uid}
	if _, ok := s.exposures[k]; ok {
		return false, nil
	}
	s.exposures[k] = variant
	return true, nil
}

// RecordConversion implements store.Store.
func (s *Store) RecordConversion(_ context.Context, uid, experimentID string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key{experimentID, uid}
	variant, ok := s.exposures[k]
	if !ok || s.converted[k] {
		return "", false, nil
	}
	s.converted[k] = true
	return variant, true, nil
}
