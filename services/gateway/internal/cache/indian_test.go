package cache

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"os"
	"testing"
)

func TestWhichModelComparesIt(t *testing.T) {
	for text, want := range map[string]bool{"मेरा रिफंड कब आएगा?": true, "mera refund kab aayega": true, "order cancel karna hai": true, "எனது ஆர்டர் எங்கே?": true,
		"Where is my order?": false, "Is the main course on par with the starter?": false, "What does the hero do?": false, "How do I make chai?": false} {
		if indian(text) != want {
			t.Errorf("%q: %v", text, !want)
		}
	}
	if _, known := bar("我的订单在哪里", 0.9); known {
		t.Error("the model does not know Chinese")
	}
}

func TestCertaintyScale(t *testing.T) {
	for _, text := range []string{"नमस्ते", "வணக்கம்", "નમસ્તે"} {
		for _, sure := range []float64{0.5, 0.8, 0.9, 0.95, 1} {
			b, _ := bar(text, sure)
			if got := certainty(text, b); math.Abs(got-sure) > 1e-9 {
				t.Errorf("%s at %.2f: back to %.4f", text, sure, got)
			}
		}
	}
	h, _ := bar("नमस्ते", 0.9)
	o, _ := bar("નમસ્તે", 0.9) // nobody has listed which words of Gujarati are unimportant
	if h != knownBar || o != otherBar {
		t.Errorf("%v %v", h, o)
	}
}

// Real rephrasings and lookalikes, held out while the rules were written.
func TestHindiQuestions(t *testing.T) {
	raw, err := os.ReadFile("testdata/hindi.json")
	if err != nil {
		t.Fatal(err)
	}
	var in struct {
		Pairs   [][3]any          `json:"pairs"`
		Vectors map[string]string `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	vector := func(s string) []byte { b, _ := base64.StdEncoding.DecodeString(in.Vectors[s]); return b }
	same, hits, wrong := 0, 0, 0
	for _, p := range in.Pairs {
		a, b := p[0].(string), p[1].(string)
		is := p[2].(float64) == 1
		if is {
			same++
		}
		if near, _ := bar(a, DefaultThreshold); Similarity(vector(a), vector(b)) < near || Differ(a, b) != "" {
			continue
		}
		if is {
			hits++
		} else {
			wrong++
			t.Logf("wrong: %q answered with %q", b, a)
		}
	}
	t.Logf("reused %d of %d rephrasings, and %d of %d lookalikes", hits, same, wrong, len(in.Pairs)-same)
	// Fewer rephrasings than before the rule about details (28), and fewer mistakes (1 in
	// these, and about one in four among many similar requests; see TestLanguages).
	if hits < 11 || wrong > 0 {
		t.Error("worse than when this was measured")
	}
}
