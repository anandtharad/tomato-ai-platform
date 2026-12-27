package console

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestScore(t *testing.T) {
	want := map[string]any{"decision": "refund", "amount": 640.0}
	for _, x := range []struct {
		want  any
		match string
		got   string
		share float64
		right bool
	}{
		{want, "", `{"decision":"Refund ","amount":640}`, 1, true},
		{want, "", `{"decision":"refund","amount":64}`, 0.5, false},
		{want, "", `{"decision":"refund","amount":"640"}`, 0.5, false}, // a text is not a number
		{want, "", `{"decision":"refund","amount":640,"note":"x"}`, 1, true},
		{want, "only", `{"decision":"refund","amount":640,"note":"x"}`, 1, false},
		{want, "", "nope", 0, false},
		{map[string]any{"a": []any{1.0, "x"}}, "", `{"a":[1,"x"]}`, 1, true},
		{map[string]any{"a": nil}, "", `{}`, 0, false},
		{"Paris", "", " paris. ", 1, true},
		{"Paris", "", "It is Paris.", 0, false},
		{"Paris", "contains", "It is paris, in France.", 1, true},
		{"Paris", "contains", "Parisian food", 0, false},
		{"approved", "contains", "This is not approved.", 0, false},
		{"approved", "contains", "It was never really approved", 0, false},
		{"approved", "contains", "Not yet paid. The claim is now approved", 1, true},
		{"रिफंड", "contains", "आपका रिफंड मिल गया", 1, true},
		{"1", "", "1", 1, true},
		{"1", "contains", "in 10 days", 0, false},
	} {
		if s, ok := score(Item{Expected: x.want, Match: x.match}, x.got); s != x.share || ok != x.right {
			t.Errorf("%v (%s) against %q: %v %v", x.want, x.match, x.got, s, ok)
		}
	}
}

func TestCasesThatMatchAnythingAreRefused(t *testing.T) {
	for _, it := range []Item{{Expected: ""}, {Expected: "  "}, {Expected: map[string]any{}}, {}, {Expected: 5.0}, {Expected: "x", Match: "only"}, {Expected: "x", Match: "fuzzy"}} {
		if it.check() == "" {
			t.Errorf("accepted %+v", it)
		}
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
		"too few items":      {fake(19, map[int]int{1: 0, 2: 19}, same), "only 19 items"},
		"nothing to compare": {&Summary{Compares: []Compare{{}}}, "only 0 items"},
	} {
		if got := gate(x.s.Compares[0], len(x.s.Compares)); (x.want == "") != (got == "") || !strings.Contains(got, x.want) {
			t.Errorf("%s: %q, want %q (%+v)", name, got, x.want, x.s.Compares[0])
		}
	}
	// As many answers fixed as broken, and cheaper: far too uncertain to call it a draw.
	if got := gate(Compare{Version: 2, Items: 40, Pairs: 40, Better: 8, Worse: 8, Low: -0.2, High: 0.2, PBetter: 0.5, CostDiff: -0.3}, 1); !strings.Contains(got, "20 points less accurate") {
		t.Errorf("uncertain but cheaper: %q", got)
	}
	near := Compare{Version: 2, Items: 40, PBetter: 0.96, CostDiff: 0.1}
	if gate(near, 1) != "" || !strings.Contains(gate(near, 3), "98.3% is required") {
		t.Errorf("the best of three must win more clearly: %q, %q", gate(near, 1), gate(near, 3))
	}
	c := fake(20, map[int]int{1: 8, 2: 16}, same)
	if k := c.Compares[0]; k.Better != 16 || k.Worse != 0 || k.Diff != 0.4 || k.Low <= 0 || k.High >= 1 || k.Pairs != 40 {
		t.Errorf("%+v", k)
	}
	if k := c.Cells[0]; k.Accuracy != 0.4 || k.P50 != 100 || k.P95 != 190 {
		t.Errorf("%+v", k)
	}
}

func TestRules(t *testing.T) {
	reply := `{"reply":"Sorry! ₹420 is on its way to you.","amount":420,"tags":["cold","late"],"order":{"items":[{"name":"Raita"}]},"extra":null}`
	for _, x := range []struct {
		want  string
		got   string
		right bool
	}{
		{`{"$contains":"refund"}`, "Your refund is on its way", true},
		{`{"$contains":["refund","₹420"]}`, "Your refund is on its way", false},
		{`{"$contains":"refund"}`, "There is no refund", false},
		{`{"$any":["sorry","माफ़"]}`, "हमें माफ़ करें", true},
		{`{"$not_contains":["guarantee","free"]}`, "We guarantee it", false},
		{`{"$max_words":5}`, "one two three", true},
		{`{"$max_words":2}`, "one two three", false},
		{`{"$matches":"^OD-[0-9]{5}$"}`, "OD-77341", true},
		{`{"$min":10,"$max":20}`, " 15 ", true},
		{`{"$min":10}`, "many", false},
		{`{"amount":{"$min":400,"$max":500},"reply":{"$contains":"₹420","$max_words":12}}`, reply, true},
		{`{"amount":{"$max":400}}`, reply, false},
		{`{"order.items.0.name":"raita"}`, reply, true},
		{`{"order.items.1.name":"raita"}`, reply, false},
		{`{"tags":{"$contains":"cold"}}`, reply, true},
		{`{"amount":{"$one_of":[420,640]}}`, reply, true},
		{`{"refund_id":{"$exists":false},"extra":{"$exists":false},"amount":{"$exists":true}}`, reply, true},
		{`{"amount":{"$exists":false}}`, reply, false},
	} {
		var it Item
		if err := json.Unmarshal([]byte(`{"expected":`+x.want+`}`), &it); err != nil {
			t.Fatal(err)
		}
		if why := it.check(); why != "" {
			t.Errorf("%s: %s", x.want, why)
		}
		if _, ok := score(it, x.got); ok != x.right {
			t.Errorf("%s against %s: %v", x.want, x.got, ok)
		}
	}
	for _, bad := range []string{`{"$containz":"x"}`, `{"$matches":"("}`, `{"a":{"$min":"5"}}`, `{"$contains":""}`, `{"$one_of":[]}`} {
		var it Item
		_ = json.Unmarshal([]byte(`{"expected":`+bad+`}`), &it)
		if it.check() == "" {
			t.Errorf("accepted %s", bad)
		}
	}
}
