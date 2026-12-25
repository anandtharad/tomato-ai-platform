package console

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"tomato/gateway/internal/trace"
)

func TestHistogramPercentiles(t *testing.T) {
	all, a, b := []float64{}, histogram{}, histogram{}
	for i := range 20000 {
		v := math.Exp(rand.NormFloat64()*1.2 + 5)
		all = append(all, v)
		if i%2 == 0 {
			a.add(v)
		} else {
			b.add(v)
		}
	}
	a.merge(b)
	slices.Sort(all)
	for _, p := range []float64{0.5, 0.95, 0.99} {
		want, got := all[int(p*20000)-1], a.at(p).(float64)
		if math.Abs(got/want-1) > 0.026 {
			t.Errorf("p%.0f: %.1f, want %.1f", p*100, got, want)
		}
	}
	if (histogram{}).at(0.5) != nil {
		t.Error("an empty histogram has no percentiles")
	}
}

func TestTalliesSplitAndMerge(t *testing.T) {
	at := time.Unix(1_800_000_000, 0)
	recs := []*trace.Record{
		{Time: at, Team: "a", Provider: "groq", Model: "m", Status: 200, CostMicroINR: 5, Fallbacks: 1, Attempts: []trace.Attempt{{Provider: "google", Model: "g", Outcome: "http_500"}, {Provider: "groq", Model: "m", Outcome: "ok"}}},
		{Time: at.Add(61 * time.Second), Team: "a", Provider: "cache", Model: "m", Status: 200, Cache: "exact", SavedMicroINR: 7},
		{Time: at, Team: "b", Status: 429, ErrorType: "rate_limit_exceeded"},
	}
	got := tallies(recs)
	sum := newTally()
	for k, v := range got {
		if k.Res == fine && k.Kind == "team" {
			sum.merge(v)
		}
		if k.Kind == "model" && k.Name != "groq\tm" {
			t.Errorf("unexpected model row %q", k.Name)
		}
	}
	if sum.Requests != 3 || sum.Rescued != 1 || sum.Refused != 1 || sum.Failed != 0 || sum.Cost != 5 || sum.Saved != 7 || sum.Exact != 1 || sum.Attempts["google\tg\thttp_500"] != 1 {
		t.Errorf("%+v", sum)
	}
}
