package advise

import (
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
)

// cases builds them from lines such as "110", one digit for each model: right or wrong. A
// dash is a case the model was not asked, and an x one it did not answer.
func cases(kind string, times int, lines ...string) (out []Case) {
	for range times {
		for _, l := range lines {
			c := Case{Kind: kind, Answers: map[string]Answer{}}
			for m, r := range l {
				if r == '-' {
					continue
				}
				c.Answers[string(rune('A'+m))] = Answer{Score: map[bool]float64{true: 1}[r == '1'], Cost: float64(10 - 3*m), Silent: r == 'x'}
			}
			out = append(out, c)
		}
	}
	return out
}

func TestPairsSayMoreThanTotals(t *testing.T) {
	models := []string{"A", "B"}
	// Both are right 70 times in 100. Here they fail on the same cases, there on others.
	same := On(models, append(cases("", 7, "11", "11", "11", "11", "11", "11", "11", "11", "11", "11"), cases("", 3, "00", "00", "00", "00", "00", "00", "00", "00", "00", "00")...), nil)
	apart := On(models, append(cases("", 4, "11", "11", "11", "11", "11", "11", "11", "11", "11", "11"), cases("", 3, "10", "01", "10", "01", "10", "01", "10", "01", "10", "01", "10", "01", "10", "01", "10", "01", "10", "01", "10", "01")...), nil)
	if same.Use != "B" || same.Opinions[1].Near < 0.99 {
		t.Errorf("they do the same, and B is cheaper: %+v", same)
	}
	if n := apart.Opinions[1].Near; n >= same.Opinions[1].Near || n > 0.97 {
		t.Errorf("they differ on 60 cases, so it is less sure: %.3f", n)
	}
	if o := apart.Opinions[0]; o.Better != 30 || o.Worse != 30 { // against B: as good, and cheaper
		t.Errorf("%+v", o)
	}
}

func TestItSaysWhenItDoesNotKnow(t *testing.T) {
	models := []string{"A", "B"}
	for name, c := range map[string][]Case{
		"nothing": nil, "19 cases": cases("", 19, "11"),
		"one model asked once":     append(cases("", 30, "1-"), cases("", 1, "11")...),
		"never the same questions": append(cases("", 30, "1-"), cases("", 30, "-1")...),
	} {
		if a := On(models, c, nil); a.Use != "" || a.Why == "" {
			t.Errorf("%s: %+v", name, a)
		}
	}
	// 14 of 20 against 13 of 20, on different cases: either may well be the better by far.
	a := On(models, append(append(cases("", 7, "11"), cases("", 7, "10")...), cases("", 6, "01")...), nil)
	if a.Use != "" || a.Best != "A" || a.More <= 0 || !strings.Contains(a.Why, "90%") {
		t.Errorf("%+v", a)
	}
	if b := On(models, cases("", 200, "11", "11", "11", "10"), nil); b.Use != "A" || b.Opinions[1].Near > 0.1 {
		t.Errorf("800 cases, and B is 25 points worse: %+v", b)
	}
}

func TestNoAnswerIsNotLeftOutOfTheAccount(t *testing.T) {
	models := []string{"A", "B"}
	// B answered 38 of 40, all of them right. That is 95% and not 100%.
	a := On(models, append(cases("", 38, "11"), cases("", 2, "1x")...), nil)
	if got := a.Opinions[1].Share; math.Abs(got-0.95) > 1e-9 {
		t.Errorf("%.3f", got)
	}
	// One that is silent for a quarter of the cases is not compared at all, and that is said.
	a = On(append(models, "C"), append(cases("", 30, "111"), cases("", 10, "11x")...), nil)
	if len(a.Opinions) != 2 || len(a.Left) != 1 || a.Left[0].Model != "C" || !strings.Contains(a.Left[0].Why, "10 of 40") {
		t.Errorf("%+v", a)
	}
}

func TestEachKindCountsForWhatItIsWorth(t *testing.T) {
	models := []string{"A", "B"}
	// B is as good in English and useless in Hindi. Most tests are English; most requests Hindi.
	c := append(cases("English", 80, "11"), cases("Hindi", 20, "10")...)
	a := On(models, c, map[string]float64{"English": 0.2, "Hindi": 0.8})
	if a.Use != "A" || a.Opinions[1].Near > 0.01 || a.Opinions[1].Kinds["Hindi"] != 0 || a.Opinions[1].Kinds["English"] != 1 {
		t.Errorf("%+v", a)
	}
	if b := On(models, c, map[string]float64{"English": 0.97, "Hindi": 0.03}); b.Use != "B" {
		t.Errorf("hardly anybody asks in Hindi: %+v", b)
	}
	if !reflect.DeepEqual(a.Kinds, map[string]int{"English": 80, "Hindi": 20}) {
		t.Errorf("%v", a.Kinds)
	}
}

func TestScoresInBetweenAreNotPretendedToBeRightOrWrong(t *testing.T) {
	// 40 answers that are all half right are known far better than 40 of which half are right.
	half, coin := []Case{}, []Case{}
	for i := range 40 {
		half = append(half, Case{Answers: map[string]Answer{"A": {Score: 0.5}, "B": {Score: 0.5, Cost: 1}}})
		coin = append(coin, Case{Answers: map[string]Answer{"A": {Score: float64(i % 2)}, "B": {Score: float64(i / 2 % 2), Cost: 1}}})
	}
	a, b := On([]string{"A", "B"}, half, nil).Opinions[0], On([]string{"A", "B"}, coin, nil).Opinions[0]
	if a.High-a.Low > 0.6*(b.High-b.Low) {
		t.Errorf("%.2f to %.2f, and %.2f to %.2f", a.Low, a.High, b.Low, b.High)
	}
}

func TestTheSameEvidenceGivesTheSameAdvice(t *testing.T) {
	c := append(cases("", 30, "111"), cases("", 10, "101", "110")...)
	first := On([]string{"A", "B", "C"}, c, nil)
	for range 3 {
		if again := On([]string{"A", "B", "C"}, c, nil); !reflect.DeepEqual(first, again) {
			t.Fatalf("%+v\n%+v", first, again)
		}
	}
}

func BenchmarkOn(b *testing.B) {
	c := []Case{}
	names := []string{}
	for m := range 12 {
		names = append(names, fmt.Sprint(m))
	}
	for i := range 100 {
		x := Case{Answers: map[string]Answer{}}
		for m, n := range names {
			x.Answers[n] = Answer{Score: float64((i * (m + 3)) % 7 / 3 % 2), Cost: float64(m)}
		}
		c = append(c, x)
	}
	for b.Loop() {
		On(names, c, nil)
	}
}
