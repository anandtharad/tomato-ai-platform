package cache

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// Public datasets, prepared by testdata/real.py. Two ask "do these mean the
// same?"; the other two replay real questions through the cache and check that
// a reused answer was written for the same intent.
func TestRealData(t *testing.T) {
	dir, data := os.Getenv("CACHE_MODELS_DIR"), os.Getenv("CACHE_REAL_DATA")
	if dir == "" || data == "" {
		t.Skip("CACHE_MODELS_DIR and CACHE_REAL_DATA are not set")
	}
	m, err := LoadModels(dir)
	if err != nil {
		t.Fatal(err)
	}
	read := func(name string, into any) {
		raw, err := os.ReadFile(filepath.Join(data, name))
		if err == nil {
			err = json.Unmarshal(raw, into)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	thresholds := []float64{0.5, 0.6, 0.7, 0.8, 0.9, 0.95}
	judge := func(a, b string) float64 {
		if len(a) > maxChars || len(b) > maxChars || Differ(a, b) != "" {
			return 0
		}
		p, err := m.Same(a, b, 0)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	var pairs map[string][][3]any
	read("pairs.json", &pairs)
	for name, list := range pairs {
		t.Run(name, func(t *testing.T) {
			var good, bad [6]int
			var same, vecGood, vecBad int
			for _, p := range list {
				a, b, is := p[0].(string), p[1].(string), p[2].(bool)
				if is {
					same++
				}
				count := func(good, bad *int) {
					if is {
						*good++
					} else {
						*bad++
					}
				}
				near := Similarity(m.Embed(a), m.Embed(b))
				if near >= 0.9 {
					count(&vecGood, &vecBad)
				}
				if near < minCosine {
					continue
				}
				p := judge(a, b)
				for i, th := range thresholds {
					if p >= th {
						count(&good[i], &bad[i])
					}
				}
			}
			t.Logf("%d pairs mean the same, %d do not", same, len(list)-same)
			t.Logf("vectors alone at 0.9: reused %d, wrongly %d", vecGood, vecBad)
			for i, th := range thresholds {
				t.Logf("cache at %.2f: reused %d, wrongly %d", th, good[i], bad[i])
			}
		})
	}

	var streams map[string][][2]any
	read("streams.json", &streams)
	for name, list := range streams {
		t.Run(name, func(t *testing.T) {
			type item struct {
				text, intent string
				vector       []byte
			}
			var kept []item
			var hits, wrong [6]int
			vecHits, vecWrong := 0, 0
			for _, x := range list {
				q := item{x[0].(string), fmt.Sprint(x[1]), m.Embed(x[0].(string))}
				type near struct {
					item
					s float64
				}
				var found []near
				for i := len(kept) - 1; i >= max(0, len(kept)-scopeSize); i-- {
					if s := Similarity(q.vector, kept[i].vector); s >= minCosine {
						found = append(found, near{kept[i], s})
					}
				}
				sort.SliceStable(found, func(i, j int) bool { return found[i].s > found[j].s })
				if len(found) > 0 && found[0].s >= 0.9 {
					if vecHits++; found[0].intent != q.intent {
						vecWrong++
					}
				}
				var done [6]bool
				judged := 0
				for _, f := range found[:min(len(found), 8)] {
					if Differ(q.text, f.text) != "" {
						continue
					}
					if judged++; judged > maxJudged {
						break
					}
					p := judge(q.text, f.text)
					for i, th := range thresholds {
						if p >= th && !done[i] {
							done[i] = true
							if hits[i]++; f.intent != q.intent {
								wrong[i]++
								if th == DefaultThreshold {
									t.Logf("  wrong intent %.2f: %q answered with %q", p, q.text, f.text)
								}
							}
						}
					}
				}
				kept = append(kept, q)
			}
			t.Logf("%d questions, each compared with the %d before it", len(list), scopeSize)
			t.Logf("vectors alone at 0.9: %d reused, %d for another intent", vecHits, vecWrong)
			for i, th := range thresholds {
				t.Logf("cache at %.2f: %d reused, %d for another intent", th, hits[i], wrong[i])
			}
		})
	}
}
