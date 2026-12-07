// Package storetest holds the contract tests every store.Store adapter must pass.
package storetest

import (
	"context"
	"testing"

	"canarylab/internal/store"
)

// Run runs the contract against fresh stores made by newStore.
func Run(t *testing.T, newStore func(t *testing.T) store.Store) {
	ctx := context.Background()

	t.Run("second exposure is not inserted and keeps the first variant", func(t *testing.T) {
		s := newStore(t)
		if ins, err := s.RecordExposure(ctx, "u1", "e1", "B"); err != nil || !ins {
			t.Fatalf("first exposure: %v %v", ins, err)
		}
		if ins, err := s.RecordExposure(ctx, "u1", "e1", "A"); err != nil || ins {
			t.Fatalf("second exposure: %v %v", ins, err)
		}
		if v, ins, err := s.RecordConversion(ctx, "u1", "e1"); err != nil || !ins || v != "B" {
			t.Errorf("conversion = %q %v %v, want B true", v, ins, err)
		}
	})

	t.Run("conversion without exposure is not inserted", func(t *testing.T) {
		s := newStore(t)
		if _, ins, err := s.RecordConversion(ctx, "u1", "e1"); err != nil || ins {
			t.Errorf("got %v %v", ins, err)
		}
		// An exposure in another experiment does not count.
		mustExpose(t, s, "u1", "e2", "A")
		if _, ins, err := s.RecordConversion(ctx, "u1", "e1"); err != nil || ins {
			t.Errorf("other experiment: %v %v", ins, err)
		}
	})

	t.Run("second conversion is not inserted", func(t *testing.T) {
		s := newStore(t)
		mustExpose(t, s, "u1", "e1", "A")
		if v, ins, err := s.RecordConversion(ctx, "u1", "e1"); err != nil || !ins || v != "A" {
			t.Fatalf("first: %q %v %v", v, ins, err)
		}
		if _, ins, err := s.RecordConversion(ctx, "u1", "e1"); err != nil || ins {
			t.Errorf("second: %v %v", ins, err)
		}
	})
}

// mustExpose is test setup: it fails the test on a store error.
func mustExpose(t *testing.T, s store.Store, uid, exp, variant string) {
	t.Helper()
	if _, err := s.RecordExposure(context.Background(), uid, exp, variant); err != nil {
		t.Fatal(err)
	}
}
