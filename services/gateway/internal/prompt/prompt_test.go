package prompt

import (
	"strings"
	"testing"

	"tomato/gateway/internal/llm"
)

func version() *Version {
	n := 50
	return &Version{Messages: []Message{{"system", "Be {{ tone }}."}, {"user", "{{text}} ({{n}}, {{ok}})"}},
		Variables: map[string]string{"tone": "string", "text": "string", "n": "number", "ok": "boolean"}, MaxTokens: &n}
}

func TestApply(t *testing.T) {
	r := &llm.Request{Messages: []llm.Message{{Role: "user", Content: []byte(`"more"`)}}}
	err := version().Apply(r, map[string]any{"tone": "kind", "text": "say {{tone}} \"x\"\n", "n": 2.5, "ok": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Messages) != 3 || r.Messages[0].Text() != "Be kind." || r.Messages[1].Text() != "say {{tone}} \"x\"\n (2.5, true)" || r.Messages[2].Text() != "more" {
		t.Fatalf("%+v", r.Messages)
	}
	if r.Model != "auto" || r.MaxOut() != 50 {
		t.Fatal("defaults not applied")
	}
	for want, vars := range map[string]map[string]any{
		"n is missing":           {"tone": "a", "text": "b", "ok": true},
		"n must be a number":     {"tone": "a", "text": "b", "n": "2", "ok": true},
		"unknown variable: x, y": {"tone": "a", "text": "b", "n": 1.0, "ok": true, "y": 1.0, "x": 1.0},
	} {
		if err := version().Apply(&llm.Request{}, vars); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %q", err, want)
		}
	}
}

func TestCheck(t *testing.T) {
	if err := version().Check(); err != nil {
		t.Fatal(err)
	}
	for want, change := range map[string]func(*Version){
		"not in the list": func(v *Version) { v.Messages[0].Content = "{{other}} {{tone}}" },
		"never used":      func(v *Version) { v.Variables["spare"] = "string" },
		"broken":          func(v *Version) { v.Messages[0].Content = "{{tone}} {{ 1x }}" },
		"type must be":    func(v *Version) { v.Variables["tone"] = "date" },
		"role must be":    func(v *Version) { v.Messages[0].Role = "tool" },
	} {
		v := version()
		change(v)
		if err := v.Check(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %q", err, want)
		}
	}
}
