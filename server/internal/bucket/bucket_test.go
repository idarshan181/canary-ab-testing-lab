package bucket

import (
	"fmt"
	"testing"
)

func TestHashKnownValues(t *testing.T) {
	tests := []struct {
		exp, uid string
		hash     uint32
		bucket   int
	}{
		{"exp-1", "u00001", 3643950714, 14},
		{"exp-1", "u00042", 1076386627, 27},
	}
	for _, tc := range tests {
		if got := Hash(tc.exp, tc.uid); got != tc.hash {
			t.Errorf("Hash(%q,%q) = %d, want %d", tc.exp, tc.uid, got, tc.hash)
		}
		for i := 0; i < 1000; i++ {
			if got := Hash(tc.exp, tc.uid); got != tc.hash {
				t.Fatalf("Hash(%q,%q) = %d on call %d, want %d", tc.exp, tc.uid, got, i, tc.hash)
			}
			if got := Bucket(tc.exp, tc.uid); got != tc.bucket {
				t.Fatalf("Bucket(%q,%q) = %d, want %d (call %d)", tc.exp, tc.uid, got, tc.bucket, i)
			}
		}
	}
}

func share(exp string, weight int) float64 {
	const n = 100000
	b := 0
	for i := 1; i <= n; i++ {
		if v, _, _ := Assign(exp, fmt.Sprintf("u%06d", i), weight); v == "B" {
			b++
		}
	}
	return float64(b) / n
}

func TestAssignSplit(t *testing.T) {
	tests := []struct {
		weight int
		lo, hi float64
	}{
		{50, 0.48, 0.52},
		{10, 0.08, 0.12},
	}
	for _, tc := range tests {
		if got := share("exp-1", tc.weight); got < tc.lo || got > tc.hi {
			t.Errorf("weight %d: B share %.4f outside [%.2f, %.2f]", tc.weight, got, tc.lo, tc.hi)
		}
	}
}

func TestAssignFields(t *testing.T) {
	v, h, b := Assign("exp-1", "u00042", 50)
	if v != "B" || h != 1076386627 || b != 27 {
		t.Errorf("Assign = %s %d %d", v, h, b)
	}
	if v, _, _ := Assign("exp-1", "u00042", 27); v != "A" {
		t.Errorf("bucket 27 with weight 27 should be A, got %s", v)
	}
}

func TestExperimentsReshuffle(t *testing.T) {
	both, inB := 0, 0
	for i := 1; i <= 100000; i++ {
		uid := fmt.Sprintf("u%06d", i)
		if v, _, _ := Assign("exp-1", uid, 50); v == "B" {
			inB++
			if v2, _, _ := Assign("exp-2", uid, 50); v2 == "B" {
				both++
			}
		}
	}
	if s := float64(both) / float64(inB); s < 0.45 || s > 0.55 {
		t.Errorf("overlap %.4f outside [0.45, 0.55]", s)
	}
}
