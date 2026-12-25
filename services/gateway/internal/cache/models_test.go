package cache

import (
	"encoding/json"
	"os"
	"testing"
)

// The figures in the README come from this test. The development questions
// shaped the rules; the unseen ones were written afterwards and changed nothing.
func TestQuestions(t *testing.T) {
	dir := os.Getenv("CACHE_MODELS_DIR")
	if dir == "" {
		t.Skip("CACHE_MODELS_DIR is not set")
	}
	m, err := LoadModels(dir)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("testdata/questions.json")
	if err != nil {
		t.Fatal(err)
	}
	var sets map[string]struct{ Same, Different [][2]string }
	if err := json.Unmarshal(raw, &sets); err != nil {
		t.Fatal(err)
	}
	for name, set := range sets {
		count := func(pairs [][2]string, accept func(a, b string) bool, show string) (n int) {
			for _, p := range pairs {
				if accept(p[0], p[1]) {
					n++
					if show != "" {
						t.Logf("%s: %q answered with %q", show, p[1], p[0])
					}
				}
			}
			return n
		}
		full := func(a, b string) bool {
			if Similarity(m.Embed(a), m.Embed(b)) < minCosine || Differ(a, b) != "" {
				return false
			}
			s, err := m.Same(a, b, 0)
			return err == nil && s >= DefaultThreshold
		}
		vectors := func(a, b string) bool { return Similarity(m.Embed(a), m.Embed(b)) >= 0.9 }
		hits, wrong := count(set.Same, full, ""), count(set.Different, full, "WRONG")
		t.Logf("%s: reused %d of %d rephrasings, wrongly reused %d of %d lookalikes (vectors alone at 0.9: %d and %d)", name,
			hits, len(set.Same), wrong, len(set.Different), count(set.Same, vectors, ""), count(set.Different, vectors, ""))
		if wrong*25 > len(set.Different) || hits*8 < len(set.Same) {
			t.Errorf("%s: too many wrong answers or too few hits", name)
		}
	}
}
