package stats

import (
	"math"
	"math/rand/v2"
	"testing"
)

// watch runs one test between models that please callers pa and pb of the time, and looks
// after every step callers. It returns the first verdict and when it came.
func watch(g *rand.Rand, pa, pb, share float64, callers, step int, each func() (scores int, shift float64)) (Verdict, int) {
	var a, b Arm
	for i := 1; i <= callers; i++ {
		arm, p := &a, pa
		if g.Float64() < share {
			arm, p = &b, pb
		}
		n, shift := 1, 0.0
		if each != nil {
			n, shift = each()
		}
		sum := 0.0
		for range n {
			if g.Float64() < p+shift {
				sum++
			}
		}
		arm.Add(n, sum)
		if i%step == 0 {
			if r := Compare(a, b, share, 0.05); r.Verdict == Better || r.Verdict == Worse || r.Verdict == Same {
				return r.Verdict, i
			}
		}
	}
	return Open, callers
}

// Two equal models, looked at 200 times. More than one false winner in 20 is too many.
func TestEqualModelsHaveNoWinner(t *testing.T) {
	g := rand.New(rand.NewPCG(1, 1))
	const tests = 600
	for _, share := range []float64{0.5, 0.1, 0.9} {
		for _, p := range []float64{0.5, 0.8, 0.95} {
			wrong := 0
			for range tests {
				if v, _ := watch(g, p, p, share, 4000, 20, nil); v == Better || v == Worse {
					wrong++
				}
			}
			t.Logf("both good %2.0f%% of the time, %2.0f%% to b: a false winner in %.1f%% of tests", 100*p, 100*share, 100*float64(wrong)/tests)
			if wrong > tests/20 {
				t.Errorf("p %.2f share %.1f: %d of %d", p, share, wrong, tests)
			}
		}
	}
}

// One caller sends many scores, and some callers are simply harder to please.
func TestTalkativeCallersDoNotDecide(t *testing.T) {
	g := rand.New(rand.NewPCG(2, 1))
	const tests = 400
	wrong := 0
	for range tests {
		each := func() (int, float64) { return 1 + g.IntN(12), 0.5*g.Float64() - 0.25 }
		if v, _ := watch(g, 0.7, 0.7, 0.5, 1500, 20, each); v == Better || v == Worse {
			wrong++
		}
	}
	t.Logf("a false winner in %.1f%% of tests", 100*float64(wrong)/tests)
	if wrong > tests/20 {
		t.Errorf("%d of %d", wrong, tests)
	}
}

func TestRealDifferencesAreFound(t *testing.T) {
	g := rand.New(rand.NewPCG(3, 1))
	const tests = 300
	for _, c := range []struct {
		pa, pb, share float64
		callers       int
		least         float64 // share of tests that must find it
	}{{0.8, 0.9, 0.5, 1500, 0.95}, {0.8, 0.9, 0.1, 3000, 0.9}, {0.7, 0.85, 0.5, 800, 0.95}, {0.9, 0.8, 0.5, 1500, 0.95}, {0.8, 0.85, 0.5, 5000, 0.9}} {
		right, wrong, sum := 0, 0, 0
		for range tests {
			v, at := watch(g, c.pa, c.pb, c.share, c.callers, 20, nil)
			if v == Better && c.pb > c.pa || v == Worse && c.pb < c.pa {
				right++
				sum += at
			} else if v != Open {
				wrong++
			}
		}
		t.Logf("%.0f%% against %.0f%%, %2.0f%% to b: found in %.0f%% of tests, after %d callers on average; wrong in %.1f%%", 100*c.pa, 100*c.pb, 100*c.share, 100*float64(right)/tests, sum/max(1, right), 100*float64(wrong)/tests)
		if float64(right) < c.least*tests || wrong > tests/20 {
			t.Errorf("%+v: found %d, wrong %d", c, right, wrong)
		}
	}
}

// What we say is needed must be about what it takes.
func TestTheForecastIsHonest(t *testing.T) {
	g := rand.New(rand.NewPCG(4, 1))
	for _, c := range []struct{ share, diff float64 }{{0.5, 0.1}, {0.1, 0.1}} {
		n, found := Needed(0.8, c.share, c.diff), 0
		for range 300 {
			if v, _ := watch(g, 0.8, 0.8+c.diff, c.share, n, 20, nil); v == Better {
				found++
			}
		}
		t.Logf("%.0f%% to b, %.0f points: %d callers are said to be enough, and find it in %.0f%% of tests", 100*c.share, 100*c.diff, n, float64(found)/3)
		if found < 225 {
			t.Errorf("only %d of 300", found)
		}
	}
	if a, b := Needed(0.8, 0.5, 0.05), Needed(0.8, 0.1, 0.05); a >= b {
		t.Errorf("an uneven split should need more: %d and %d", a, b)
	}
}

func TestEqualModelsAreSaidToBeEqualInTheEnd(t *testing.T) {
	g := rand.New(rand.NewPCG(5, 1))
	same := 0
	for range 40 {
		if v, _ := watch(g, 0.8, 0.8, 0.5, 20000, 200, nil); v == Same {
			same++
		}
	}
	if same < 36 {
		t.Errorf("%d of 40", same)
	}
}

func TestASplitGoneWrongIsNoticed(t *testing.T) {
	g := rand.New(rand.NewPCG(6, 1))
	run := func(real, wanted float64) (broken int, at float64) {
		for range 400 {
			a, b := 0, 0
			for i := 1; i <= 5000; i++ {
				if g.Float64() < real {
					b++
				} else {
					a++
				}
				if i%25 == 0 && SplitBroken(a, b, wanted) {
					broken++
					at += float64(i)
					break
				}
			}
		}
		return broken, at / math.Max(1, float64(broken))
	}
	for _, p := range []float64{0.5, 0.1, 0.01} {
		if n, _ := run(p, p); n > 2 {
			t.Errorf("%.2f: %d of 400 false alarms", p, n)
		}
	}
	n, at := run(0.4, 0.5)
	t.Logf("40%% instead of 50%%: noticed in %d of 400, after %.0f callers", n, at)
	if n < 390 {
		t.Error("missed")
	}
}
