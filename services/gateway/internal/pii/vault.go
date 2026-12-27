package pii

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"tomato/gateway/internal/llm"
)

// Vault maps placeholders to real values for one request. It lives only in
// memory, and it refuses to be printed or serialised.
type Vault struct {
	byValue map[string]string
	byToken map[string]string
	counts  map[string]int
	extra   map[string][]Span // what the model found, by text
}

func NewVault() *Vault {
	return &Vault{byValue: map[string]string{}, byToken: map[string]string{}, counts: map[string]int{}}
}

func (*Vault) String() string               { return "[vault]" }
func (*Vault) GoString() string             { return "[vault]" }
func (*Vault) MarshalJSON() ([]byte, error) { return []byte(`"[vault]"`), nil }

// Counts is safe to log: how many distinct values of each kind were hidden.
func (v *Vault) Counts() map[string]int { return v.counts }
func (v *Vault) Empty() bool            { return len(v.byToken) == 0 }

func (v *Vault) token(kind, value string) string {
	// The same number written two ways should become the same placeholder.
	norm, _ := normalise(value)
	id := kind + ":" + strings.ToLower(string(norm))
	if kind == "PHONE" || kind == "AADHAAR" || kind == "CARD" {
		d := digitsIn(norm) // said or written, it is the same number
		if kind == "PHONE" {
			d = phone(string(norm), d)
		}
		id = kind + ":" + d
	}
	if t, ok := v.byValue[id]; ok {
		return t
	}
	v.counts[kind]++
	t := fmt.Sprintf("[%s_%d]", kind, v.counts[kind])
	v.byValue[id], v.byToken[t] = t, value
	return t
}

// phone gives a number its country code, so one number written two ways is the same,
// and numbers of two countries that end alike are not. No code means India.
func phone(written, digits string) string {
	digits = strings.TrimPrefix(digits, "00")
	if strings.HasPrefix(strings.TrimSpace(written), "+") || len(digits) > 12 {
		return digits
	}
	if d := strings.TrimPrefix(digits, "0"); len(d) == 10 {
		return "91" + d
	}
	return digits
}

// Redact replaces every find in s.
func (v *Vault) Redact(s string) string {
	spans := merge(Find(s), v.extra[s])
	if len(spans) == 0 {
		return s
	}
	var b strings.Builder
	at := 0
	for _, sp := range spans {
		b.WriteString(s[at:sp.Start])
		b.WriteString(v.token(sp.Kind, s[sp.Start:sp.End]))
		at = sp.End
	}
	b.WriteString(s[at:])
	return b.String()
}

// redactJSON redacts inside a JSON document without breaking it: a number that
// is a phone number becomes a string.
func (v *Vault) redactJSON(s string) string {
	if len(Find(s)) == 0 && len(v.extra) == 0 {
		return s
	}
	doc, err := parse(s)
	if err != nil {
		return v.Redact(s)
	}
	out, err := encode(v.walk(doc))
	if err != nil {
		return v.Redact(s)
	}
	return out
}

func encode(x any) (string, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	err := e.Encode(x)
	return strings.TrimSuffix(b.String(), "\n"), err
}

func (v *Vault) walk(x any) any {
	switch y := x.(type) {
	case string:
		return v.Redact(y)
	case json.Number:
		if r := v.Redact(y.String()); r != y.String() {
			return r
		}
	case []any:
		for i := range y {
			y[i] = v.walk(y[i])
		}
	case map[string]any:
		for k, val := range y {
			nk := v.Redact(k)
			nv := v.walk(val)
			if nk != k {
				delete(y, k)
			}
			y[nk] = nv
		}
	}
	return x
}

const note = "Tokens such as [PHONE_1] or [EMAIL_1] stand for private details that are hidden from you. When you need to mention one, write its token exactly."

// merge joins pattern and model finds. Overlaps become one span, so nothing
// either of them saw is left showing.
func merge(a, b []Span) []Span {
	if len(b) == 0 {
		return a
	}
	all := append(append([]Span(nil), a...), b...)
	sort.SliceStable(all, func(i, j int) bool { return all[i].Start < all[j].Start })
	out := all[:1]
	for _, s := range all[1:] {
		last := &out[len(out)-1]
		if s.Start >= last.End {
			out = append(out, s)
			continue
		}
		if s.End-s.Start > last.End-last.Start {
			last.Kind = s.Kind
		}
		last.End = max(last.End, s.End)
	}
	return out
}

func parse(s string) (doc any, err error) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	err = dec.Decode(&doc)
	return doc, err
}

// redactSchema cleans the text in a JSON schema. One with nothing to hide is
// returned as it came, byte for byte, so providers can still cache it.
func (v *Vault) redactSchema(raw json.RawMessage) json.RawMessage {
	doc, err := parse(string(raw))
	if err != nil {
		return raw
	}
	changed := false
	var walk func(any) any
	walk = func(x any) any {
		switch y := x.(type) {
		case string:
			r := v.Redact(y)
			changed = changed || r != y
			return r
		case []any:
			for i := range y {
				y[i] = walk(y[i])
			}
		case map[string]any:
			for k := range y {
				y[k] = walk(y[k])
			}
		}
		return x
	}
	doc = walk(doc)
	if !changed {
		return raw
	}
	s, err := encode(doc)
	if err != nil {
		return raw
	}
	return json.RawMessage(s)
}

// Texts lists every piece of text RedactRequest will look at.
func Texts(r *llm.Request) []string {
	var out []string
	keys := true
	var walk func(any)
	walk = func(x any) {
		switch y := x.(type) {
		case string:
			out = append(out, y)
		case []any:
			for _, e := range y {
				walk(e)
			}
		case json.Number:
			out = append(out, y.String())
		case map[string]any:
			for k, e := range y {
				if keys {
					out = append(out, k)
				} else if k == "type" || k == "$ref" || k == "format" {
					continue // words of the schema language
				}
				walk(e)
			}
		}
	}
	for _, m := range r.Messages {
		if m.Name != "" {
			out = append(out, m.Name)
		}
		parts, _ := m.Parts()
		for _, p := range parts {
			out = append(out, p.Text)
		}
		for _, t := range m.ToolCalls {
			if doc, err := parse(t.Function.Arguments); err == nil {
				walk(doc)
			} else {
				out = append(out, t.Function.Arguments)
			}
		}
	}
	keys = false
	for _, t := range r.Tools {
		out = append(out, t.Function.Description)
		if doc, err := parse(string(t.Function.Parameters)); err == nil {
			walk(doc)
		}
	}
	if f := r.ResponseFormat; f != nil && f.JSONSchema != nil {
		if doc, err := parse(string(f.JSONSchema.Schema)); err == nil {
			walk(doc)
		}
	}
	return out
}

// Add supplies the model's finds, keyed by the exact text.
func (v *Vault) Add(found map[string][]Span) { v.extra = found }

// RedactRequest cleans every message in place.
func (v *Vault) RedactRequest(r *llm.Request) error {
	for i := range r.Messages {
		m := &r.Messages[i]
		if m.Name != "" && (len(Find(m.Name)) > 0 || len(v.extra[m.Name]) > 0) {
			m.Name = "" // names allow no brackets, so drop rather than replace
		}
		if raw := bytes.TrimSpace(m.Content); len(raw) > 0 && raw[0] == '"' {
			before := m.Text()
			if after := v.Redact(before); after != before {
				s, err := encode(after)
				if err != nil {
					return err
				}
				m.Content = json.RawMessage(s)
			}
		} else if len(raw) > 0 && raw[0] == '[' {
			parts, err := m.Parts()
			if err != nil {
				return err
			}
			changed := false
			for j := range parts {
				after := v.Redact(parts[j].Text)
				changed = changed || after != parts[j].Text
				parts[j].Text = after
			}
			if changed {
				s, err := encode(parts)
				if err != nil {
					return err
				}
				m.Content = json.RawMessage(s)
			}
		}
		for j := range m.ToolCalls {
			f := &m.ToolCalls[j].Function
			f.Arguments = v.redactJSON(f.Arguments)
		}
	}
	// Descriptions, examples and allowed values are read by the model too. Names of
	// fields are left alone: they are part of the contract with the caller's code.
	for i := range r.Tools {
		f := &r.Tools[i].Function
		f.Description, f.Parameters = v.Redact(f.Description), v.redactSchema(f.Parameters)
	}
	if f := r.ResponseFormat; f != nil && f.JSONSchema != nil {
		f.JSONSchema.Schema = v.redactSchema(f.JSONSchema.Schema)
	}
	if !v.Empty() {
		s, err := encode(note)
		if err != nil {
			return err
		}
		r.Messages = append([]llm.Message{{Role: "system", Content: json.RawMessage(s)}}, r.Messages...)
	}
	return nil
}

var tokenRE = regexp.MustCompile(`\[[A-Z]+_\d+\]`)

// Restore puts real values back. Inside JSON they are escaped as string content.
func (v *Vault) Restore(s string, inJSON bool) string {
	if v.Empty() || !strings.Contains(s, "[") {
		return s
	}
	return tokenRE.ReplaceAllStringFunc(s, func(t string) string {
		val, ok := v.byToken[t]
		if !ok {
			return t
		}
		if inJSON {
			if q, err := encode(val); err == nil {
				return q[1 : len(q)-1]
			}
		}
		return val
	})
}

// partialRE matches a tail that could still grow into a placeholder.
var partialRE = regexp.MustCompile(`\[(?:[A-Z]{0,8}|[A-Z]{1,8}_\d{0,4})$`)

// Restorer restores a stream, holding back a tail that may be half a placeholder.
type Restorer struct {
	vault *Vault
	held  map[string]string
}

func (v *Vault) Restorer() *Restorer { return &Restorer{vault: v, held: map[string]string{}} }

// Push adds text to one lane (a choice's content, or one tool call) and returns
// what can be shown now. With end set, nothing is held back.
func (r *Restorer) Push(lane, s string, inJSON, end bool) string {
	s = r.held[lane] + s
	r.held[lane] = ""
	if !end {
		if loc := partialRE.FindStringIndex(s); loc != nil {
			r.held[lane] = s[loc[0]:]
			s = s[:loc[0]]
		}
	}
	return r.vault.Restore(s, inJSON)
}
