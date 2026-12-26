// Package prompt renders versioned prompts from the registry.
package prompt

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"tomato/gateway/internal/llm"
)

// Version is one immutable version. Variables maps each name to its type:
// string, number or boolean.
type Version struct {
	Slug           string              `json:"slug"`
	Version        int                 `json:"version"`
	Messages       []Message           `json:"messages"`
	Variables      map[string]string   `json:"variables"`
	Model          string              `json:"model,omitempty"`
	Temperature    *float64            `json:"temperature,omitempty"`
	MaxTokens      *int                `json:"max_tokens,omitempty"`
	ResponseFormat *llm.ResponseFormat `json:"response_format,omitempty"`
}

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Prompt is every version of one prompt and what its labels point at.
type Prompt struct {
	Team     string // id of the only team that may use it; empty if shared
	Versions map[int]*Version
	Labels   map[string]int
	Scores   map[int]Scores // by version
}

// Score is how one model did on a version's test cases.
type Score struct {
	Cases, Correct int
	P50            float64 // ms
	Cost           int64   // micro-INR for all the cases
	At             time.Time
}

// Scores are by model.
type Scores map[string]Score

var slot = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)

// Check reports what is wrong with a version before it is saved.
func (v *Version) Check() error {
	if len(v.Messages) == 0 {
		return errors.New("a prompt needs at least one message")
	}
	used := map[string]bool{}
	for i, m := range v.Messages {
		if m.Role != "system" && m.Role != "user" && m.Role != "assistant" {
			return fmt.Errorf("message %d: role must be system, user or assistant", i+1)
		}
		if strings.TrimSpace(m.Content) == "" {
			return fmt.Errorf("message %d is empty", i+1)
		}
		for _, s := range slot.FindAllStringSubmatch(m.Content, -1) {
			used[s[1]] = true
			if v.Variables[s[1]] == "" {
				return fmt.Errorf("message %d uses {{%s}}, which is not in the list of variables", i+1, s[1])
			}
		}
		if rest := slot.ReplaceAllString(m.Content, ""); strings.Contains(rest, "{{") || strings.Contains(rest, "}}") {
			return fmt.Errorf("message %d has a broken {{variable}}", i+1)
		}
	}
	for name, kind := range v.Variables {
		if kind != "string" && kind != "number" && kind != "boolean" {
			return fmt.Errorf("variable %s: type must be string, number or boolean", name)
		}
		if !used[name] {
			return fmt.Errorf("variable %s is never used", name)
		}
	}
	return nil
}

// Apply puts the rendered prompt in front of the caller's messages. Settings
// the caller gave explicitly win over the prompt's.
func (v *Version) Apply(r *llm.Request, vars map[string]any) error {
	text := map[string]string{}
	for name, kind := range v.Variables {
		x, ok := vars[name]
		if !ok {
			return fmt.Errorf("variable %s is missing", name)
		}
		good := false
		switch t := x.(type) {
		case string:
			good, text[name] = kind == "string", t
		case float64:
			b, _ := json.Marshal(t)
			good, text[name] = kind == "number", string(b)
		case bool:
			good, text[name] = kind == "boolean", fmt.Sprint(t)
		}
		if !good {
			return fmt.Errorf("variable %s must be a %s", name, kind)
		}
	}
	var extra []string
	for name := range vars {
		if v.Variables[name] == "" {
			extra = append(extra, name)
		}
	}
	if len(extra) > 0 {
		sort.Strings(extra)
		return fmt.Errorf("unknown variable: %s", strings.Join(extra, ", "))
	}
	msgs := make([]llm.Message, 0, len(v.Messages)+len(r.Messages))
	for _, m := range v.Messages {
		// One pass over the template: braces inside a value are never expanded.
		s := slot.ReplaceAllStringFunc(m.Content, func(x string) string { return text[slot.FindStringSubmatch(x)[1]] })
		b, err := json.Marshal(s)
		if err != nil {
			return err
		}
		msgs = append(msgs, llm.Message{Role: m.Role, Content: b})
	}
	r.Messages = append(msgs, r.Messages...)
	if r.Model == "" || r.Model == "auto" {
		r.Model = "auto"
		if v.Model != "" {
			r.Model = v.Model
		}
	}
	if r.Temperature == nil {
		r.Temperature = v.Temperature
	}
	if r.MaxOut() == 0 {
		r.MaxTokens = v.MaxTokens
	}
	if r.ResponseFormat == nil {
		r.ResponseFormat = v.ResponseFormat
	}
	return nil
}
