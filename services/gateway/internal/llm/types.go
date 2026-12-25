// Package llm holds the canonical, OpenAI-shaped types every provider adapter
// translates to and from.
package llm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type FunctionCall struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments"`
}

type ToolCall struct {
	ID       string       `json:"id,omitempty"`
	Type     string       `json:"type,omitempty"`
	Function FunctionCall `json:"function"`
	// ExtraContent carries Gemini thought signatures. It is round-tripped to the
	// client and only ever sent back to Google.
	ExtraContent json.RawMessage `json:"extra_content,omitempty"`
}

type ToolCallDelta struct {
	Index int `json:"index"`
	ToolCall
}

// Message is deliberately a whitelist: SDKs echo back response-only fields
// (refusal, annotations, audio) that several providers reject.
type Message struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content,omitempty"`
	Name       string          `json:"name,omitempty"`
	ToolCalls  []ToolCall      `json:"tool_calls,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
}

type ContentPart struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL *struct {
		URL string `json:"url"`
	} `json:"image_url,omitempty"`
}

// Parts normalises string-or-array content.
func (m Message) Parts() ([]ContentPart, error) {
	raw := bytes.TrimSpace(m.Content)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		return []ContentPart{{Type: "text", Text: s}}, nil
	}
	var parts []ContentPart
	if err := json.Unmarshal(raw, &parts); err != nil {
		return nil, errors.New("content must be a string or an array of content parts")
	}
	return parts, nil
}

func (m Message) Text() string {
	parts, _ := m.Parts()
	var b strings.Builder
	for _, p := range parts {
		if p.Text != "" {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

type Tool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters,omitempty"`
		Strict      *bool           `json:"strict,omitempty"`
	} `json:"function"`
}

type ResponseFormat struct {
	Type       string `json:"type"`
	JSONSchema *struct {
		Name   string          `json:"name"`
		Schema json.RawMessage `json:"schema"`
		Strict *bool           `json:"strict,omitempty"`
	} `json:"json_schema,omitempty"`
}

type Extension struct {
	Policy string `json:"policy"`
	// RestorePII puts real values back into the reply; by default the caller
	// sees placeholders too.
	RestorePII bool `json:"restore_pii"`
	// PII set to "strict" also hides names, addresses and the like.
	PII string `json:"pii"`
	// ConversationID groups the calls of one agent run in the trace view.
	ConversationID string `json:"conversation_id"`
	// Prompt fetches a registry prompt by label (production unless given) or by
	// exact version, and fills in its variables.
	Prompt *PromptRef `json:"prompt"`
	// Fallback set to false keeps the request on the named model, for evals.
	Fallback *bool `json:"fallback"`
	// Cache set to "off" always asks a model.
	Cache string `json:"cache"`
}

type Request struct {
	Model               string          `json:"model"`
	Messages            []Message       `json:"messages"`
	Stream              bool            `json:"stream"`
	StreamOptions       *StreamOptions  `json:"stream_options"`
	Tools               []Tool          `json:"tools"`
	ToolChoice          json.RawMessage `json:"tool_choice"`
	ParallelToolCalls   *bool           `json:"parallel_tool_calls"`
	Temperature         *float64        `json:"temperature"`
	TopP                *float64        `json:"top_p"`
	MaxTokens           *int            `json:"max_tokens"`
	MaxCompletionTokens *int            `json:"max_completion_tokens"`
	Stop                json.RawMessage `json:"stop"`
	Seed                *int64          `json:"seed"`
	N                   *int            `json:"n"`
	Logprobs            *bool           `json:"logprobs"`
	ResponseFormat      *ResponseFormat `json:"response_format"`
	User                string          `json:"user"`
	Tomato              *Extension      `json:"tomato"`
}

type PromptRef struct {
	Slug      string         `json:"slug"`
	Label     string         `json:"label"`
	Version   int            `json:"version"`
	Variables map[string]any `json:"variables"`
}

type StreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// MaxOut is the caller's output cap, 0 when unset.
func (r *Request) MaxOut() int {
	if r.MaxCompletionTokens != nil {
		return *r.MaxCompletionTokens
	}
	if r.MaxTokens != nil {
		return *r.MaxTokens
	}
	return 0
}

func (r *Request) Choices() int {
	if r.N == nil {
		return 1
	}
	return *r.N
}

func (r *Request) HasImages() bool {
	for _, m := range r.Messages {
		parts, _ := m.Parts()
		for _, p := range parts {
			if p.Type == "image_url" {
				return true
			}
		}
	}
	return false
}

func (r *Request) StopList() []string {
	var one string
	if json.Unmarshal(r.Stop, &one) == nil && one != "" {
		return []string{one}
	}
	var many []string
	_ = json.Unmarshal(r.Stop, &many)
	return many
}

// Validate catches caller mistakes locally so they never cost a provider call.
func (r *Request) Validate() (param, msg string) {
	if strings.TrimSpace(r.Model) == "" {
		return "model", "you must provide a model parameter"
	}
	if len(r.Messages) == 0 {
		return "messages", "messages must be a non-empty array"
	}
	for i, m := range r.Messages {
		p := fmt.Sprintf("messages[%d]", i)
		parts, err := m.Parts()
		if err != nil {
			return p + ".content", err.Error()
		}
		for _, part := range parts {
			if part.Type != "text" && (part.Type != "image_url" || part.ImageURL == nil) {
				return p + ".content", "unsupported content part type " + part.Type
			}
		}
		switch m.Role {
		case "system", "developer", "user":
			if len(parts) == 0 {
				return p + ".content", "content is required"
			}
		case "assistant":
			if len(parts) == 0 && len(m.ToolCalls) == 0 {
				return p + ".content", "assistant messages need content or tool_calls"
			}
			for _, tc := range m.ToolCalls {
				if tc.ID == "" || tc.Function.Name == "" {
					return p + ".tool_calls", "each tool call needs an id and a function name"
				}
			}
		case "tool":
			if m.ToolCallID == "" {
				return p + ".tool_call_id", "tool messages need a tool_call_id"
			}
		default:
			return p + ".role", fmt.Sprintf("invalid role %q", m.Role)
		}
	}
	for i, t := range r.Tools {
		if t.Type != "function" || t.Function.Name == "" {
			return fmt.Sprintf("tools[%d]", i), "only named function tools are supported"
		}
	}
	for name, v := range map[string]*int{"max_tokens": r.MaxTokens, "max_completion_tokens": r.MaxCompletionTokens} {
		if v != nil && *v < 1 {
			return name, name + " must be at least 1"
		}
	}
	if n := r.Choices(); n < 1 || n > 8 {
		return "n", "n must be between 1 and 8"
	}
	if r.Temperature != nil && (*r.Temperature < 0 || *r.Temperature > 2) {
		return "temperature", "temperature must be between 0 and 2"
	}
	if r.TopP != nil && (*r.TopP < 0 || *r.TopP > 1) {
		return "top_p", "top_p must be between 0 and 1"
	}
	if r.Logprobs != nil && *r.Logprobs {
		return "logprobs", "logprobs are not supported by this gateway"
	}
	if f := r.ResponseFormat; f != nil {
		switch f.Type {
		case "text", "json_object":
		case "json_schema":
			if f.JSONSchema == nil || len(f.JSONSchema.Schema) == 0 {
				return "response_format.json_schema", "json_schema.schema is required"
			}
		default:
			return "response_format.type", "must be text, json_object or json_schema"
		}
	}
	return "", ""
}

// EstimateInput approximates prompt tokens for budget reservation only; billing
// always uses the provider's own count.
func (r *Request) EstimateInput() int {
	units := 0
	for _, m := range r.Messages {
		units += 16
		parts, _ := m.Parts()
		for _, p := range parts {
			if p.ImageURL != nil {
				units += 6000
			}
			units += textUnits(p.Text)
		}
		for _, tc := range m.ToolCalls {
			units += textUnits(tc.Function.Arguments) + 40
		}
	}
	for _, t := range r.Tools {
		units += len(t.Function.Parameters) + len(t.Function.Description) + 40
	}
	if r.ResponseFormat != nil && r.ResponseFormat.JSONSchema != nil {
		units += len(r.ResponseFormat.JSONSchema.Schema)
	}
	return units/4 + 8
}

// textUnits: ~4 ASCII characters per token, ~1 token per non-ASCII rune.
func textUnits(s string) (n int) {
	for _, c := range s {
		if c < 128 {
			n++
		} else {
			n += 4
		}
	}
	return n
}

func EstimateText(s string) int { return (textUnits(s) + 3) / 4 }

type Usage struct {
	PromptTokens        int            `json:"prompt_tokens"`
	CompletionTokens    int            `json:"completion_tokens"`
	TotalTokens         int            `json:"total_tokens"`
	PromptTokensDetails *PromptDetails `json:"prompt_tokens_details,omitempty"`
	CompletionDetails   *OutputDetails `json:"completion_tokens_details,omitempty"`
}

type PromptDetails struct {
	CachedTokens     int `json:"cached_tokens"`
	CacheWriteTokens int `json:"cache_write_tokens,omitempty"`
}

type OutputDetails struct {
	ReasoningTokens int `json:"reasoning_tokens"`
}

func (u Usage) Cached() (read, write int) {
	if u.PromptTokensDetails == nil {
		return 0, 0
	}
	return u.PromptTokensDetails.CachedTokens, u.PromptTokensDetails.CacheWriteTokens
}

type Delta struct {
	Role      string          `json:"role,omitempty"`
	Content   *string         `json:"content,omitempty"`
	Refusal   *string         `json:"refusal,omitempty"`
	ToolCalls []ToolCallDelta `json:"tool_calls,omitempty"`
}

type ChunkChoice struct {
	Index        int     `json:"index"`
	Delta        Delta   `json:"delta"`
	FinishReason *string `json:"finish_reason"`
}

// Chunk is one normalised upstream event.
type Chunk struct {
	Choices []ChunkChoice
	Usage   *Usage
}

// Meaningful reports whether the chunk carries anything a user would see. Until
// one arrives nothing has been sent, so falling back is still allowed.
func (c Chunk) Meaningful() bool {
	for _, ch := range c.Choices {
		d := ch.Delta
		if ch.FinishReason != nil || len(d.ToolCalls) > 0 ||
			(d.Content != nil && *d.Content != "") || (d.Refusal != nil && *d.Refusal != "") {
			return true
		}
	}
	return false
}

// Stream yields chunks until io.EOF.
type Stream interface {
	Next() (Chunk, error)
	Close() error
}
