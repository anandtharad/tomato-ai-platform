package cache

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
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
		if len(a) > maxChars || len(b) > maxChars || Personal(a) != "" || Personal(b) != "" || Differ(a, b) != "" {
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
					if p >= needed(a, b, th) {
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
			intents := map[string]string{}
			past := &scope{}
			var hits, wrong [6]int
			vecHits, vecWrong, personal := 0, 0, 0
			for n, x := range list {
				text, intent, id := x[0].(string), fmt.Sprint(x[1]), fmt.Sprint(n)
				v := m.Embed(text)
				if near := past.nearest(v); near >= 0 && Similarity(v, past.vector(near)) >= 0.9 {
					if vecHits++; intents[past.questions[near].id] != intent {
						vecWrong++
					}
				}
				if Personal(text) != "" { // neither looked up nor kept
					personal++
					intents[id] = intent
					past.add(question{id, text, 1, time.Now()}, v) // for the comparison above only: no question has this mark
					continue
				}
				var done [6]bool
				judged := 0
				for _, f := range past.find(v, fingerprint(text), time.Hour, looked) {
					if Differ(text, f.text) != "" {
						continue
					}
					if judged++; judged > maxJudged {
						break
					}
					p := judge(text, f.text)
					for i, th := range thresholds {
						if p >= needed(text, f.text, th) && !done[i] {
							done[i] = true
							if hits[i]++; intents[f.id] != intent {
								wrong[i]++
								if th == DefaultThreshold {
									t.Logf("  wrong intent %.2f: %q answered with %q", p, text, f.text)
								}
							}
						}
					}
				}
				intents[id] = intent
				past.add(question{id, text, fingerprint(text), time.Now()}, v)
			}
			t.Logf("%d questions, %d of them about the caller's own affairs, each compared with the %d before it", len(list), personal, scopeSize)
			t.Logf("vectors alone at 0.9: %d reused, %d for another intent", vecHits, vecWrong)
			for i, th := range thresholds {
				t.Logf("cache at %.2f: %d reused, %d for another intent", th, hits[i], wrong[i])
			}
		})
	}
}

// nearest is the closest question by vectors alone, for comparison.
func (s *scope) nearest(v []byte) int {
	best, at := -2.0, -1
	for i := range s.questions {
		if c := Similarity(v, s.vector(i)); c > best {
			best, at = c, i
		}
	}
	return at
}

func (s *scope) vector(i int) []byte {
	out := make([]byte, dim)
	for j, x := range s.rows[i*dim : (i+1)*dim] {
		out[j] = byte(x)
	}
	return out
}
