// Package stats decides A/B tests that people look at whenever they like.
//
// The usual test is right 95% of the time if one looks once, at a time chosen beforehand.
// Whoever looks every day and stops at the first good news is wrong far more often: in our
// simulation 57 to 65% of tests between two equal models named a winner. The interval here
// holds at every look at once, so it does not matter when, or how often, anyone looks.
// It is Robbins' normal mixture; for estimated variances see Waudby-Smith and others,
// "Time-uniform central limit theory and asymptotic confidence sequences" (2021).
package stats

import "math"

const (
	Alpha = 0.05 // the chance that the interval ever misses the truth
	Few   = 20   // callers in each arm before anything is said

	// The mixture's one setting: where the interval is at its best. Chosen by simulation;
	// the results change little between 40 and 300.
	sharpest = 100
	imagined = 2      // callers of each kind, all good and all bad, see spread
	power    = 0.8416 // for finding a true difference four times out of five
)

// Arm is what one arm's callers said, as sums over callers. S is the sum of a caller's
// scores (each 0 to 1) and N their number. Scores of one caller resemble each other, so
// it is callers that count, not scores.
type Arm struct {
	Callers, N, S, SS, SN, NN float64 // count, ΣN, ΣS, ΣS², ΣSN, ΣN²
}

// Add notes one caller. Arms may also be filled from a database's sums.
func (a *Arm) Add(scores int, sum float64) {
	n := float64(scores)
	a.Callers, a.N, a.S, a.SS, a.SN, a.NN = a.Callers+1, a.N+n, a.S+sum, a.SS+sum*sum, a.SN+sum*n, a.NN+n*n
}

func (a Arm) Mean() float64 { return a.S / a.N }

// spread is the variance of the mean, times the number of callers. A few imagined callers
// are counted in, half with the best score and half with the worst. Without them a small
// arm in which nobody has complained yet looks certain, and is not: with a tenth of the
// callers and 95% good scores, that alone named a false winner in 9% of tests.
func (a Arm) spread() float64 {
	size, extra := a.N/a.Callers, 2.0*imagined
	a.Callers, a.N, a.S = a.Callers+extra, a.N+extra*size, a.S+imagined*size
	a.SS, a.SN, a.NN = a.SS+imagined*size*size, a.SN+imagined*size*size, a.NN+extra*size*size
	m := a.S / a.N
	rest := a.SS - 2*m*a.SN + m*m*a.NN // Σ(S - mN)²
	return rest * a.Callers * a.Callers / (a.N * a.N) / (a.Callers - 1)
}

type Verdict string

const (
	TooFew Verdict = "few"    // too little to say anything
	Open   Verdict = "open"   // nothing is settled yet
	Better Verdict = "better" // b is
	Worse  Verdict = "worse"
	Same   Verdict = "same"  // any difference is smaller than what matters
	Uneven Verdict = "split" // callers were not split as they should have been, so nothing can be trusted
)

// Result is about b's mean score minus a's.
type Result struct {
	Verdict Verdict `json:"verdict"`
	Diff    float64 `json:"diff"`
	Low     float64 `json:"low"`
	High    float64 `json:"high"`
	Missing int     `json:"missing,omitempty"` // about how many more callers would settle it
}

// Compare looks at the scores so far. share is the part of callers that b should get, and
// matters the smallest difference worth knowing about, fixed when the test was started.
func Compare(a, b Arm, share, matters float64) Result {
	if a.Callers < Few || b.Callers < Few {
		return Result{Verdict: TooFew}
	}
	va, vb := a.spread(), b.spread()
	d := b.Mean() - a.Mean()
	h := half(va/a.Callers+vb/b.Callers, va+vb)
	r := Result{Open, d, max(-1, d-h), min(1, d+h), 0}
	switch {
	case r.Low > 0:
		r.Verdict = Better
	case r.High < 0:
		r.Verdict = Worse
	case r.Low > -matters && r.High < matters:
		r.Verdict = Same
	default:
		r.Missing = max(1, needed(va, vb, share, matters)-int(a.Callers+b.Callers))
	}
	return r
}

// half is half the width of the interval, for a squared error of the difference.
func half(se2, v float64) float64 {
	have, prior := 1/se2, sharpest/v
	return math.Sqrt((have+prior)*(math.Log((have+prior)/prior)+2*math.Log(1/Alpha))) / have
}

// needed is how many callers in all find a true difference this large, four times in five.
func needed(va, vb, share, diff float64) int {
	const most = 1 << 24
	enough := func(n float64) bool {
		se2 := va/(n*(1-share)) + vb/(n*share)
		return half(se2, va+vb)+power*math.Sqrt(se2) <= diff
	}
	low, high := 1, most
	for low < high {
		if mid := (low + high) / 2; enough(float64(mid)) {
			high = mid
		} else {
			low = mid + 1
		}
	}
	return low
}

// Needed is the same before a test starts, for scores that are good about rate of the time.
func Needed(rate, share, diff float64) int {
	v := rate * (1 - rate)
	return needed(v, v, share, diff)
}

// SplitBroken reports that callers did not reach the arms in the share they should have,
// which means that something other than chance decides who gets which model. It too may be
// asked at any time: it is a test by betting, and wrong in fewer than one test in 1,000.
func SplitBroken(a, b int, share float64) bool {
	if share <= 0 || share >= 1 {
		return false
	}
	const weight = 100 // how closely the bets stay to the right share
	x, y, p, q := float64(b), float64(a), weight*share, weight*(1-share)
	lg := func(v float64) float64 { l, _ := math.Lgamma(v); return l }
	won := lg(p+x) + lg(q+y) - lg(p+q+x+y) - lg(p) - lg(q) + lg(p+q) - x*math.Log(share) - y*math.Log(1-share)
	return won >= math.Log(1000)
}
