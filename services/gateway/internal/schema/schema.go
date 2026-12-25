// Package schema checks model output against the caller's JSON schema.
package schema

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"tomato/gateway/internal/llm"
)

// Checker validates replies for one response_format. A nil schema only requires
// valid JSON.
type Checker struct{ schema *jsonschema.Schema }

type noLoad struct{}

func (noLoad) Load(string) (any, error) { return nil, errors.New("remote references are not allowed") }

var (
	mu    sync.Mutex
	cache = map[string]*jsonschema.Schema{}
)

// For returns nil when the request does not ask for JSON.
func For(f *llm.ResponseFormat) (*Checker, error) {
	if f == nil || (f.Type != "json_object" && f.Type != "json_schema") {
		return nil, nil
	}
	if f.Type == "json_object" {
		return &Checker{}, nil
	}
	key := string(f.JSONSchema.Schema)
	mu.Lock()
	defer mu.Unlock()
	if s, ok := cache[key]; ok {
		return &Checker{s}, nil
	}
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(key))
	if err != nil {
		return nil, errors.New("json_schema.schema is not valid JSON")
	}
	c := jsonschema.NewCompiler()
	c.UseLoader(noLoad{})
	if err := c.AddResource("schema.json", doc); err != nil {
		return nil, err
	}
	s, err := c.Compile("schema.json")
	if err != nil {
		return nil, err
	}
	if len(cache) > 1000 {
		clear(cache)
	}
	cache[key] = s
	return &Checker{s}, nil
}

// Check returns the JSON to send and what is still wrong with it, if anything.
// Harmless wrapping (code fences, chatter around the object) is removed for free.
func (c *Checker) Check(text string) (fixed, problem string) {
	doc, clean, err := extract(text)
	if err != nil {
		return text, "- the reply is not valid JSON"
	}
	if c.schema == nil {
		if _, ok := doc.(map[string]any); !ok {
			return clean, "- the reply must be a JSON object"
		}
		return clean, ""
	}
	if err := c.schema.Validate(doc); err != nil {
		var ve *jsonschema.ValidationError
		if errors.As(err, &ve) {
			lines := strings.Split(ve.Error(), "\n")
			return clean, strings.Join(lines[1:min(len(lines), 12)], "\n")
		}
		return clean, "- " + err.Error()
	}
	return clean, ""
}

func parse(s string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, errors.New("trailing data")
	}
	return v, nil
}

func extract(s string) (any, string, error) {
	s = strings.TrimSpace(s)
	doc, err := parse(s)
	if err == nil {
		return doc, s, nil
	}
	for i := range len(s) {
		if s[i] != '{' && s[i] != '[' {
			continue
		}
		var raw json.RawMessage
		if json.NewDecoder(strings.NewReader(s[i:])).Decode(&raw) == nil {
			raw = bytes.TrimSpace(raw)
			if d, e := parse(string(raw)); e == nil {
				return d, string(raw), nil
			}
		}
		break
	}
	return nil, s, err
}
