// Package stats holds the pure statistics for the A/B tracker: a two-proportion z-test and sample size.
package stats

import "math"

// Result is a two-proportion z-test of B against A.
type Result struct {
	NA, XA, NB, XB      int
	RateA, RateB, Lift  float64
	Z, P, CILow, CIHigh float64
}

// Verdict strings.
const (
	NotEnoughData = "Not enough data"
	BWins         = "B wins"
	AWins         = "A wins"
	NoDifference  = "No difference"
)

// Alpha is the significance level used for verdicts, the CI and sample sizing.
const Alpha = 0.05

// quantile is the standard normal quantile, z = sqrt(2) * erfinv(2q - 1).
func quantile(q float64) float64 {
	return math.Sqrt2 * math.Erfinv(2*q-1)
}

// ZTest runs a two-sided z-test with pooled variance and a 95% CI on pB - pA
// with the unpooled standard error. Degenerate input (an empty arm, or a pooled
// rate of 0 or 1) gives Z 0 and P 1, never NaN.
func ZTest(nA, xA, nB, xB int) Result {
	r := Result{NA: nA, XA: xA, NB: nB, XB: xB, P: 1}
	if nA > 0 {
		r.RateA = float64(xA) / float64(nA)
	}
	if nB > 0 {
		r.RateB = float64(xB) / float64(nB)
	}
	if nA == 0 || nB == 0 {
		return r
	}
	pA, pB := r.RateA, r.RateB
	r.Lift = pB - pA

	se := math.Sqrt(pA*(1-pA)/float64(nA) + pB*(1-pB)/float64(nB))
	half := quantile(1-Alpha/2) * se
	r.CILow, r.CIHigh = r.Lift-half, r.Lift+half

	pooled := float64(xA+xB) / float64(nA+nB)
	den := math.Sqrt(pooled * (1 - pooled) * (1/float64(nA) + 1/float64(nB)))
	if den == 0 {
		return r
	}
	r.Z = r.Lift / den
	r.P = math.Erfc(math.Abs(r.Z) / math.Sqrt2)
	return r
}

// RequiredN is the per-variant sample size to detect an absolute lift of mde over baseline
// at significance level sigLevel and the given power. It returns 0 for an invalid domain:
// baseline or mde not above 0, baseline+mde not below 1, or sigLevel or power outside (0, 1).
func RequiredN(baseline, mde, sigLevel, power float64) int {
	if baseline <= 0 || mde <= 0 || baseline+mde >= 1 || sigLevel <= 0 || sigLevel >= 1 || power <= 0 || power >= 1 {
		return 0
	}
	p1, p2 := baseline, baseline+mde
	pbar := (p1 + p2) / 2
	za, zb := quantile(1-sigLevel/2), quantile(power)
	num := za*math.Sqrt(2*pbar*(1-pbar)) + zb*math.Sqrt(p1*(1-p1)+p2*(1-p2))
	return int(math.Ceil(num * num / (mde * mde)))
}

// Verdict judges a fixed-horizon result: not enough data until both arms reach requiredN.
func Verdict(r Result, requiredN int) string {
	if min(r.NA, r.NB) < requiredN {
		return NotEnoughData
	}
	if r.P < Alpha {
		if r.Z > 0 {
			return BWins
		}
		return AWins
	}
	return NoDifference
}
