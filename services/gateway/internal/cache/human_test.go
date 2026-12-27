package cache

import (
	"encoding/json"
	"os"
	"testing"
)

// Pairs that people judged, from sources that played no part in making or tuning the
// cache; see testdata/human.py.
func TestHumanJudgements(t *testing.T) {
	path, dir := os.Getenv("HUMAN_DATA"), os.Getenv("CACHE_MODELS_DIR")
	if path == "" || dir == "" {
		t.Skip("HUMAN_DATA and CACHE_MODELS_DIR are not set")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var in []struct {
		A, B string
		Same bool
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	m, err := LoadModels(dir)
	if err != nil {
		t.Fatal(err)
	}
	var same, right, wrong, vecRight, vecWrong int
	lost := map[string]int{}
	for _, p := range in {
		is := p.Same
		if is {
			same++
		}
		near := Similarity(m.Embed(p.A), m.Embed(p.B))
		if near >= 0.9 {
			if is {
				vecRight++
			} else {
				vecWrong++
			}
		}
		why := Personal(p.A) + Personal(p.B)
		if why == "" && near < minCosine {
			why = "not alike"
		}
		if why == "" {
			why = Differ(p.A, p.B)
		}
		if why == "" && (len(p.A) > maxChars || len(p.B) > maxChars) {
			why = "too long"
		}
		if why == "" {
			s, err := m.Same(p.A, p.B, 0)
			if err != nil {
				t.Fatal(err)
			}
			if s < needed(p.A, p.B, DefaultThreshold) {
				why = NotSure
			}
		}
		switch {
		case why == "" && is:
			right++
		case why == "":
			wrong++
			t.Logf("  wrong: %q | %q", p.A, p.B)
		case is:
			lost[why]++
		}
	}
	t.Logf("%d pairs, %d of them the same to a doctor", len(in), same)
	t.Logf("the cache reuses %d rightly and %d wrongly: %.1f%% wrong, at most %.1f%%", right, wrong, 100*float64(wrong)/float64(max(1, right+wrong)), 100*atMost(wrong, max(1, right+wrong), 0.05))
	t.Logf("vectors alone at 0.9: %d and %d", vecRight, vecWrong)
	t.Logf("why the others that are the same were not reused: %v", lost)
}
