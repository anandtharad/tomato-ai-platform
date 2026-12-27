package cache

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

// Which closeness is close enough, language by language. Requests from Amazon's MASSIVE
// are replayed through the cache's own rules: each may reuse the answer of one before it.
// The rules were made on one part and judged on another; see testdata/languages.py.
type request struct {
	Text   string `json:"text"`
	En     string `json:"en"`    // what was meant, from the English original
	Own    string `json:"own"`   // the same from the translation, whose names may differ
	Plain  bool   `json:"plain"` // its details were translated, not replaced by local ones
	Vector string `json:"vector"`
}

// same says whether two requests mean the same, and whether that is certain.
func (a request) same(b request) (yes, sure bool) {
	if a.En == b.En {
		return true, a.Own == b.Own || a.Plain && b.Plain
	}
	return false, a.Own != b.Own
}

// reuse is one request that the rules allowed to be answered by an earlier one.
type reuse struct {
	close float64
	right bool
	a, b  string
}

// minding says whether the rule about details is used, to see what it brings.
func replayRequests(list []request, minding bool) (out []reuse) {
	past := &scope{}
	for i, r := range list {
		v, _ := base64.StdEncoding.DecodeString(r.Vector)
		if Personal(r.Text) != "" {
			continue
		}
		mine := words(r.Text)
		for _, f := range past.find(v, fingerprint(r.Text), time.Hour, looked) {
			var j int
			_ = json.Unmarshal([]byte(f.id), &j)
			if f.text == r.Text || differNames(r.Text, f.text) != "" {
				continue
			}
			if why := differIndian(mine, words(f.text)); why != "" && (minding || why != "a detail only one has") {
				continue
			}
			if yes, sure := r.same(list[j]); sure {
				out = append(out, reuse{f.close, yes, r.Text, f.text})
			}
			break
		}
		id, _ := json.Marshal(i)
		past.add(question{string(id), r.Text, fingerprint(r.Text), time.Now()}, v)
	}
	return out
}

func count(l []reuse, bar float64) (right, wrong int) {
	for _, r := range l {
		if r.close >= bar {
			if r.right {
				right++
			} else {
				wrong++
			}
		}
	}
	return right, wrong
}

// atMost is the highest share that wrong of n can stand for, unless with a chance of
// miss we are unlucky (Clopper and Pearson).
func atMost(wrong, n int, miss float64) float64 {
	low, high := 0.0, 1.0
	for range 50 {
		p, sum := (low+high)/2, 0.0
		for k := 0; k <= wrong; k++ {
			a, _ := math.Lgamma(float64(n + 1))
			b, _ := math.Lgamma(float64(k + 1))
			c, _ := math.Lgamma(float64(n - k + 1))
			sum += math.Exp(a - b - c + float64(k)*math.Log(p) + float64(n-k)*math.Log(1-p))
		}
		if sum > miss {
			low = p
		} else {
			high = p
		}
	}
	return high
}

func TestLanguages(t *testing.T) {
	dir := os.Getenv("LANG_DATA")
	if dir == "" {
		t.Skip("LANG_DATA is not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "??.json"))
	sort.Strings(files)
	for _, path := range files {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var in map[string][]request
		if err := json.Unmarshal(raw, &in); err != nil {
			t.Fatal(err)
		}
		t.Run(filepath.Base(path)[:2], func(t *testing.T) {
			part := "calibrate"
			if os.Getenv("LANG_SEALED") != "" { // only once every choice is made
				part = "sealed"
			}
			now, _ := bar(in[part][0].Text, DefaultThreshold)
			show := func(name string, l []reuse, bar float64) {
				right, wrong := count(l, bar)
				t.Logf("  %-32s at %.2f: %4d filed as the same, %3d filed as different (%.1f%%, at most %.1f%%)", name, bar, right, wrong, 100*float64(wrong)/float64(max(1, right+wrong)), 100*atMost(wrong, max(1, right+wrong), 0.05))
			}
			was := otherBar
			if filepath.Base(path)[:2] == "hi" {
				was = 0.88
			}
			t.Logf("%s, %d requests", part, len(in[part]))
			show("without the rule about details", replayRequests(in[part], false), was)
			l := replayRequests(in[part], true)
			show("as shipped", l, now)
			for _, r := range l { // to be read: translators file the same question under different places
				if r.close >= now && !r.right {
					t.Logf("    disputed %.2f: %s | %s", r.close, r.a, r.b)
				}
			}
		})
	}
}
