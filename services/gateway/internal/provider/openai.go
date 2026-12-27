package provider

import (
	"encoding/json"
	"errors"
	"io"

	"tomato/gateway/internal/llm"
)

// dummySignature is Google's documented escape hatch for tool calls in history
// that Gemini did not generate, which happens whenever we switch providers
// mid-conversation.
var dummySignature = json.RawMessage(`{"google":{"thought_signature":"skip_thought_signature_validator"}}`)

func openAIBody(m *Model, r *llm.Request, stream bool) map[string]any {
	p := m.Provider
	b := map[string]any{"model": m.ID, "messages": openAIMessages(p, r.Messages)}
	if stream {
		b["stream"] = true
		b["stream_options"] = map[string]bool{"include_usage": true}
	}
	if n := r.MaxOut(); n > 0 {
		b[p.MaxTokensField] = n + m.ReasoningHeadroom
	}
	if !m.DropSampling {
		if r.Temperature != nil {
			b["temperature"] = *r.Temperature
		}
		if r.TopP != nil {
			b["top_p"] = *r.TopP
		}
	}
	if s := r.StopList(); len(s) > 0 {
		b["stop"] = s
	}
	if p.Seed && r.Seed != nil {
		b["seed"] = *r.Seed
	}
	if r.Choices() > 1 {
		b["n"] = r.Choices()
	}
	if len(r.Tools) > 0 {
		b["tools"] = r.Tools
		if len(r.ToolChoice) > 0 && string(r.ToolChoice) != "null" {
			b["tool_choice"] = r.ToolChoice
		}
		if p.ParallelTools && r.ParallelToolCalls != nil {
			b["parallel_tool_calls"] = *r.ParallelToolCalls
		}
	}
	if r.ResponseFormat != nil && r.ResponseFormat.Type != "text" {
		b["response_format"] = r.ResponseFormat
	}
	for k, v := range m.Extra {
		b[k] = v
	}
	return b
}

func openAIMessages(p *Provider, in []llm.Message) []llm.Message {
	out := make([]llm.Message, len(in))
	copy(out, in)
	for i := range out {
		if out[i].Role == "developer" && p.Name != "openai" {
			out[i].Role = "system"
		}
		if len(out[i].ToolCalls) == 0 {
			continue
		}
		calls := make([]llm.ToolCall, len(out[i].ToolCalls))
		copy(calls, out[i].ToolCalls)
		for j := range calls {
			calls[j].Type = "function"
			if !p.ThoughtSignatures {
				calls[j].ExtraContent = nil
			} else if j == 0 && len(calls[j].ExtraContent) == 0 {
				calls[j].ExtraContent = dummySignature
			}
		}
		out[i].ToolCalls = calls
	}
	return out
}

type openAIStream struct {
	body  io.ReadCloser
	sse   *llm.SSE
	fixer *toolFixer
}

func (s *openAIStream) Close() error { return s.body.Close() }

func (s *openAIStream) Next() (llm.Chunk, error) {
	data, err := s.sse.Next()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return llm.Chunk{}, io.EOF
		}
		return llm.Chunk{}, netError(err)
	}
	if string(data) == "[DONE]" {
		return llm.Chunk{}, io.EOF
	}
	var v struct {
		Choices []llm.ChunkChoice `json:"choices"`
		Usage   reported          `json:"usage"`
		Error   json.RawMessage   `json:"error"`
	}
	if json.Unmarshal(data, &v) != nil {
		return llm.Chunk{}, &Error{Outcome: "bad_stream", Status: 502, Message: "provider sent an unreadable event", Unhealthy: true, Transient: true}
	}
	if len(v.Error) > 0 && string(v.Error) != "null" {
		return llm.Chunk{}, streamError(data)
	}
	for i := range v.Choices {
		c := &v.Choices[i]
		if c.FinishReason != nil && *c.FinishReason == "" {
			c.FinishReason = nil
		}
		s.fixer.fix(c)
	}
	return llm.Chunk{Choices: v.Choices, Usage: fixUsage(v.Usage.count)}, nil
}

// reported is a provider's count of tokens, if it can be read. One that cannot must not
// spoil the answer it came with: the answer was given, and is counted by us instead.
type reported struct{ count *llm.Usage }

func (r *reported) UnmarshalJSON(b []byte) error {
	var u llm.Usage
	if string(b) != "null" && json.Unmarshal(b, &u) == nil {
		r.count = &u
	}
	return nil
}

// fixUsage folds reasoning tokens into completion_tokens for providers whose
// total includes them but whose completion count does not. They are billed.
func fixUsage(u *llm.Usage) *llm.Usage {
	if u == nil {
		return nil
	}
	if hidden := u.TotalTokens - u.PromptTokens - u.CompletionTokens; hidden > 0 {
		u.CompletionTokens += hidden
	}
	u.TotalTokens = u.PromptTokens + u.CompletionTokens
	return u
}

// toolFixer gives every tool call its own index. Some providers send parallel
// calls that all claim index 0, which would splice their arguments together.
type toolFixer struct {
	next  map[int]int            // choice → next free index
	index map[int]map[int]int    // choice → upstream index → our index
	ids   map[int]map[int]string // choice → our index → call id
}

func newToolFixer() *toolFixer {
	return &toolFixer{next: map[int]int{}, index: map[int]map[int]int{}, ids: map[int]map[int]string{}}
}

func (f *toolFixer) fix(c *llm.ChunkChoice) {
	if len(c.Delta.ToolCalls) == 0 {
		return
	}
	if f.index[c.Index] == nil {
		f.index[c.Index], f.ids[c.Index] = map[int]int{}, map[int]string{}
	}
	idx, ids := f.index[c.Index], f.ids[c.Index]
	for i := range c.Delta.ToolCalls {
		d := &c.Delta.ToolCalls[i]
		ours, known := idx[d.Index]
		if !known || (d.ID != "" && ids[ours] != "" && ids[ours] != d.ID) {
			ours = f.next[c.Index]
			f.next[c.Index]++
			idx[d.Index] = ours
		}
		if d.ID != "" {
			ids[ours] = d.ID
			d.Type = "function"
		}
		d.Index = ours
	}
}

// wholeStream replays a non-streamed response as chunks.
type wholeStream struct{ chunks []llm.Chunk }

func (s *wholeStream) Close() error { return nil }
func (s *wholeStream) Next() (llm.Chunk, error) {
	if len(s.chunks) == 0 {
		return llm.Chunk{}, io.EOF
	}
	c := s.chunks[0]
	s.chunks = s.chunks[1:]
	return c, nil
}

func readWhole(r io.Reader) (llm.Stream, error) {
	var v struct {
		Choices []struct {
			Index        int                  `json:"index"`
			Message      llm.AssistantMessage `json:"message"`
			FinishReason string               `json:"finish_reason"`
		} `json:"choices"`
		Usage reported `json:"usage"`
	}
	b, err := io.ReadAll(io.LimitReader(r, 32<<20))
	if err != nil {
		return nil, netError(err)
	}
	if json.Unmarshal(b, &v) != nil || len(v.Choices) == 0 {
		return nil, &Error{Outcome: "bad_response", Status: 502, Message: "provider sent an unreadable response", Unhealthy: true, Transient: true}
	}
	s := &wholeStream{}
	for _, c := range v.Choices {
		d := llm.Delta{Role: "assistant", Content: c.Message.Content, Refusal: c.Message.Refusal}
		for i, tc := range c.Message.ToolCalls {
			d.ToolCalls = append(d.ToolCalls, llm.ToolCallDelta{Index: i, ToolCall: tc})
		}
		finish := c.FinishReason
		s.chunks = append(s.chunks, llm.Chunk{Choices: []llm.ChunkChoice{{Index: c.Index, Delta: d}}},
			llm.Chunk{Choices: []llm.ChunkChoice{{Index: c.Index, FinishReason: &finish}}})
	}
	s.chunks = append(s.chunks, llm.Chunk{Usage: fixUsage(v.Usage.count)})
	return s, nil
}
