package console

import (
	"strings"
	"testing"
)

func TestScore(t *testing.T) {
	want := map[string]any{"decision": "refund", "amount": 640.0}
	for got, exp := range map[string]float64{`{"decision":"Refund ","amount":640}`: 1, `{"decision":"refund","amount":64}`: 0.5, `{"amount":"640"}`: 0.5, "nope": 0} {
		if s, ok := score(want, got); s != exp || ok != (exp == 1) {
			t.Errorf("%s: %v %v", got, s, ok)
		}
	}
	if _, ok := score("Paris", "It is paris."); !ok {
		t.Error("text match should ignore case")
	}
}

// fake builds a run in which each version is right on the first n items.
func fake(items int, right map[int]int, cost map[int]int64) *Summary {
	r := &run{Versions: []int{1, 2}, Models: []string{"a", "b"}, Items: make([]Item, items)}
	var all []result
	for i := range items {
		for _, v := range r.Versions {
			for _, m := range r.Models {
				all = append(all, result{Item: i, Version: v, Model: m, Correct: i < right[v], LatencyMs: 10 * (i + 1), CostMicro: cost[v]})
			}
		}
	}
	return summarise(r, all)
}

func TestGate(t *testing.T) {
	same := map[int]int64{1: 100, 2: 100}
	for name, x := range map[string]struct {
		s    *Summary
		want string
	}{
		"clear win":          {fake(20, map[int]int{1: 8, 2: 16}, same), ""},
		"one lucky item":     {fake(20, map[int]int{1: 15, 2: 16}, same), "too weak"},
		"worse":              {fake(20, map[int]int{1: 16, 2: 8}, same), "did worse"},
		"identical":          {fake(20, map[int]int{1: 9, 2: 9}, same), "too weak"},
		"equal and cheaper":  {fake(20, map[int]int{1: 9, 2: 9}, map[int]int64{1: 100, 2: 60}), ""},
		"too few items":      {fake(6, map[int]int{1: 0, 2: 6}, same), "only 6 items"},
		"nothing to compare": {&Summary{Compares: []Compare{{}}}, "only 0 items"},
	} {
		if got := gate(x.s.Compares[0]); (x.want == "") != (got == "") || !strings.Contains(got, x.want) {
			t.Errorf("%s: %q, want %q (%+v)", name, got, x.want, x.s.Compares[0])
		}
	}
	c := fake(20, map[int]int{1: 8, 2: 16}, same)
	if k := c.Compares[0]; k.Better != 16 || k.Worse != 0 || k.Diff != 0.4 || k.Low <= 0 || k.High >= 1 || k.Pairs != 40 {
		t.Errorf("%+v", k)
	}
	if k := c.Cells[0]; k.Accuracy != 0.4 || k.P50 != 100 || k.P95 != 190 {
		t.Errorf("%+v", k)
	}
}
