package stats

import (
	"math"
	"testing"
)

func near(t *testing.T, name string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Errorf("%s = %v, want %v ± %v", name, got, want, tol)
	}
}

func TestZTestWorkedExample(t *testing.T) {
	r := ZTest(1000, 100, 1000, 130)
	near(t, "z", r.Z, 2.10274, 0.0005)
	near(t, "p", r.P, 0.035488, 0.0005)
	near(t, "ciLow", r.CILow, 0.002068, 0.0005)
	near(t, "ciHigh", r.CIHigh, 0.057932, 0.0005)
	near(t, "lift", r.Lift, 0.03, 1e-12)
	near(t, "rateA", r.RateA, 0.10, 1e-12)
}

func TestRequiredN(t *testing.T) {
	if got := RequiredN(0.10, 0.02, 0.05, 0.8); got != 3841 {
		t.Errorf("RequiredN = %d, want 3841", got)
	}
}

func TestZTestDegenerate(t *testing.T) {
	tests := []struct {
		name           string
		nA, xA, nB, xB int
	}{
		{"nA zero", 0, 0, 100, 10},
		{"nB zero", 100, 10, 0, 0},
		{"no conversions", 100, 0, 100, 0},
		{"all convert", 100, 100, 100, 100},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := ZTest(tc.nA, tc.xA, tc.nB, tc.xB)
			for _, v := range []float64{r.RateA, r.RateB, r.Lift, r.Z, r.P, r.CILow, r.CIHigh} {
				if math.IsNaN(v) || math.IsInf(v, 0) {
					t.Errorf("non-finite value in %+v", r)
				}
			}
			if r.Z != 0 || r.P != 1 {
				t.Errorf("z=%v p=%v, want 0 and 1", r.Z, r.P)
			}
		})
	}
}

func TestZTestEmptyArmKeepsOtherRate(t *testing.T) {
	r := ZTest(0, 0, 100, 25)
	if r.RateA != 0 || r.RateB != 0.25 || r.Z != 0 || r.P != 1 {
		t.Errorf("%+v", r)
	}
}

func TestRequiredNInvalidDomain(t *testing.T) {
	tests := []struct {
		name                        string
		baseline, mde, alpha, power float64
	}{
		{"mde zero", 0.10, 0, 0.05, 0.8},
		{"baseline zero", 0, 0.02, 0.05, 0.8},
		{"reaches one", 0.98, 0.02, 0.05, 0.8},
		{"alpha zero", 0.10, 0.02, 0, 0.8},
		{"power one", 0.10, 0.02, 0.05, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := RequiredN(tc.baseline, tc.mde, tc.alpha, tc.power); got != 0 {
				t.Errorf("got %d, want 0", got)
			}
		})
	}
}

func TestVerdict(t *testing.T) {
	tests := []struct {
		name string
		r    Result
		n    int
		want string
	}{
		{"too few", Result{NA: 100, NB: 4000, Z: 5, P: 0.001}, 3841, NotEnoughData},
		{"B wins", Result{NA: 3841, NB: 3841, Z: 2.5, P: 0.01}, 3841, BWins},
		{"A wins", Result{NA: 3841, NB: 4000, Z: -2.5, P: 0.01}, 3841, AWins},
		{"no diff", Result{NA: 3841, NB: 3841, Z: 1, P: 0.3}, 3841, NoDifference},
		{"p exactly 0.05", Result{NA: 3841, NB: 3841, Z: 1.96, P: 0.05}, 3841, NoDifference},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Verdict(tc.r, tc.n); got != tc.want {
				t.Errorf("%q, want %q", got, tc.want)
			}
		})
	}
}
