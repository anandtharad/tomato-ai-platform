package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"tomato/gateway/internal/llm"
)

const anthropicDefaultMaxTokens = 4096

type block = map[string]any

type anthropicMessage struct {
	Role    string  `json:"role"`
	Content []block `json:"content"`
}

func anthropicBody(m *Model, r *llm.Request) (map[string]any, error) {
	b := map[string]any{"model": m.ID, "stream": true}
	for k, v := range m.Extra {
		b[k] = v
	}
	maxOut := r.MaxOut()
	if maxOut == 0 {
		maxOut = anthropicDefaultMaxTokens
	}
	b["max_tokens"] = maxOut + m.ReasoningHeadroom

	var system []string
	var msgs []anthropicMessage
	push := func(role string, blocks ...block) {
		if len(blocks) == 0 {
			return
		}
		// Parallel tool results must share one user turn, so same-role turns merge.
		if n := len(msgs); n > 0 && msgs[n-1].Role == role {
			msgs[n-1].Content = append(msgs[n-1].Content, blocks...)
			return
		}
		msgs = append(msgs, anthropicMessage{role, blocks})
	}
	for _, msg := range r.Messages {
		switch msg.Role {
		case "system", "developer":
			system = append(system, msg.Text())
		case "user":
			blocks, err := anthropicParts(msg)
			if err != nil {
				return nil, err
			}
			push("user", blocks...)
		case "tool":
			res := block{"type": "tool_result", "tool_use_id": msg.ToolCallID}
			if t := msg.Text(); strings.TrimSpace(t) != "" {
				res["content"] = t
			}
			push("user", res)
		case "assistant":
			var blocks []block
			if t := strings.TrimRight(msg.Text(), " \n\t"); t != "" {
				blocks = append(blocks, block{"type": "text", "text": t})
			}
			for _, tc := range msg.ToolCalls {
				input := json.RawMessage(tc.Function.Arguments)
				var obj map[string]any
				if json.Unmarshal(input, &obj) != nil || obj == nil {
					input = json.RawMessage(`{}`)
				}
				blocks = append(blocks, block{"type": "tool_use", "id": tc.ID, "name": tc.Function.Name, "input": input})
			}
			push("assistant", blocks...)
		}
	}
	// The conversation must open and close on a user turn: prefill is rejected.
	if len(msgs) == 0 || msgs[0].Role != "user" {
		msgs = append([]anthropicMessage{{"user", []block{{"type": "text", "text": "Begin."}}}}, msgs...)
	}
	if msgs[len(msgs)-1].Role == "assistant" {
		msgs = append(msgs, anthropicMessage{"user", []block{{"type": "text", "text": "Continue."}}})
	}
	b["messages"] = msgs

	if s := r.StopList(); len(s) > 0 {
		var keep []string
		for _, x := range s {
			if strings.TrimSpace(x) != "" { // whitespace-only stops are rejected
				keep = append(keep, x)
			}
		}
		if len(keep) > 0 {
			b["stop_sequences"] = keep
		}
	}
	if f := r.ResponseFormat; f != nil {
		switch f.Type {
		case "json_object":
			system = append(system, "Respond with a single valid JSON object and nothing else: no prose, no code fences.")
		case "json_schema":
			schema, err := strictSchema(f.JSONSchema.Schema)
			if err != nil {
				return nil, err
			}
			out := map[string]any{}
			if raw, ok := m.Extra["output_config"]; ok {
				_ = json.Unmarshal(raw, &out)
			}
			out["format"] = map[string]any{"type": "json_schema", "schema": schema}
			b["output_config"] = out
		}
	}
	if len(r.Tools) > 0 {
		tools := make([]block, len(r.Tools))
		for i, t := range r.Tools {
			schema := t.Function.Parameters
			if len(schema) == 0 || string(schema) == "null" || string(schema) == "{}" {
				schema = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			tools[i] = block{"name": t.Function.Name, "input_schema": schema}
			if t.Function.Description != "" {
				tools[i]["description"] = t.Function.Description
			}
		}
		b["tools"] = tools
		choice, instruction := anthropicToolChoice(m, r.ToolChoice)
		if r.ParallelToolCalls != nil && !*r.ParallelToolCalls && choice["type"] != "none" {
			choice["disable_parallel_tool_use"] = true
		}
		b["tool_choice"] = choice
		if instruction != "" {
			system = append(system, instruction)
		}
	}
	if s := strings.TrimSpace(strings.Join(system, "\n\n")); s != "" {
		b["system"] = s
	}
	return b, nil
}

func anthropicToolChoice(m *Model, raw json.RawMessage) (choice block, instruction string) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		switch s {
		case "none":
			return block{"type": "none"}, ""
		case "required":
			if m.NoForcedTool {
				return block{"type": "auto"}, "You must respond by calling one of the provided tools."
			}
			return block{"type": "any"}, ""
		}
		return block{"type": "auto"}, ""
	}
	var named struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if json.Unmarshal(raw, &named) == nil && named.Function.Name != "" {
		if m.NoForcedTool {
			return block{"type": "auto"}, fmt.Sprintf("You must respond by calling the %q tool.", named.Function.Name)
		}
		return block{"type": "tool", "name": named.Function.Name}, ""
	}
	return block{"type": "auto"}, ""
}

func anthropicParts(m llm.Message) ([]block, error) {
	parts, err := m.Parts()
	if err != nil {
		return nil, err
	}
	var out []block
	for _, p := range parts {
		switch {
		case p.ImageURL != nil:
			src := block{"type": "url", "url": p.ImageURL.URL}
			if rest, ok := strings.CutPrefix(p.ImageURL.URL, "data:"); ok {
				mt, data, ok := strings.Cut(rest, ";base64,")
				if !ok {
					return nil, errors.New("image data URLs must be base64")
				}
				src = block{"type": "base64", "media_type": mt, "data": data}
			}
			out = append(out, block{"type": "image", "source": src})
		case strings.TrimSpace(p.Text) != "":
			out = append(out, block{"type": "text", "text": p.Text})
		}
	}
	if len(out) == 0 {
		out = []block{{"type": "text", "text": "(empty message)"}}
	}
	return out, nil
}

// unsupportedKeywords are rejected by Claude's structured outputs. The caller's
// own schema still applies when the gateway validates the response.
var unsupportedKeywords = []string{"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf",
	"minLength", "maxLength", "pattern", "minItems", "maxItems", "uniqueItems", "minProperties", "maxProperties", "$schema"}

func strictSchema(raw json.RawMessage) (any, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, errors.New("json_schema.schema is not valid JSON")
	}
	return tighten(v), nil
}

// tighten walks schema positions only, so a property that happens to be named
// "pattern" or "maximum" survives.
func tighten(v any) any {
	o, ok := v.(map[string]any)
	if !ok {
		return v
	}
	for _, k := range unsupportedKeywords {
		delete(o, k)
	}
	for _, k := range []string{"properties", "$defs", "definitions"} {
		if sub, ok := o[k].(map[string]any); ok {
			for name, s := range sub {
				sub[name] = tighten(s)
			}
		}
	}
	for _, k := range []string{"anyOf", "allOf", "oneOf"} {
		if list, ok := o[k].([]any); ok {
			for i := range list {
				list[i] = tighten(list[i])
			}
		}
	}
	if items, ok := o["items"]; ok {
		o["items"] = tighten(items)
	}
	if _, has := o["properties"]; has || o["type"] == "object" {
		o["additionalProperties"] = false
	}
	return o
}

type anthropicStream struct {
	body      io.ReadCloser
	sse       *llm.SSE
	usage     anthropicUsage
	toolIndex map[int]int
	sawArgs   map[int]bool
}

type anthropicUsage struct {
	Input      int `json:"input_tokens"`
	Output     int `json:"output_tokens"`
	CacheRead  int `json:"cache_read_input_tokens"`
	CacheWrite int `json:"cache_creation_input_tokens"`
}

func (u anthropicUsage) toOpenAI() *llm.Usage {
	// Anthropic reports cached tokens separately; OpenAI counts them inside prompt_tokens.
	in := u.Input + u.CacheRead + u.CacheWrite
	return &llm.Usage{PromptTokens: in, CompletionTokens: u.Output, TotalTokens: in + u.Output,
		PromptTokensDetails: &llm.PromptDetails{CachedTokens: u.CacheRead, CacheWriteTokens: u.CacheWrite}}
}

var stopReasons = map[string]string{"end_turn": "stop", "stop_sequence": "stop", "max_tokens": "length",
	"model_context_window_exceeded": "length", "tool_use": "tool_calls", "refusal": "content_filter", "pause_turn": "stop"}

func (s *anthropicStream) Close() error { return s.body.Close() }

func one(d llm.Delta) llm.Chunk { return llm.Chunk{Choices: []llm.ChunkChoice{{Delta: d}}} }

func (s *anthropicStream) Next() (llm.Chunk, error) {
	for {
		data, err := s.sse.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return llm.Chunk{}, io.EOF
			}
			return llm.Chunk{}, netError(err)
		}
		var ev struct {
			Type    string `json:"type"`
			Index   int    `json:"index"`
			Message struct {
				Usage json.RawMessage `json:"usage"`
			} `json:"message"`
			ContentBlock struct {
				Type  string          `json:"type"`
				ID    string          `json:"id"`
				Name  string          `json:"name"`
				Text  string          `json:"text"`
				Input json.RawMessage `json:"input"`
			} `json:"content_block"`
			Delta struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				PartialJSON string `json:"partial_json"`
				StopReason  string `json:"stop_reason"`
			} `json:"delta"`
			Usage json.RawMessage `json:"usage"`
		}
		if json.Unmarshal(data, &ev) != nil {
			return llm.Chunk{}, &Error{Outcome: "bad_stream", Status: 502, Message: "provider sent an unreadable event", Unhealthy: true, Transient: true}
		}
		switch ev.Type {
		case "message_start":
			_ = json.Unmarshal(ev.Message.Usage, &s.usage) // if it cannot be read, we count for ourselves
			return one(llm.Delta{Role: "assistant"}), nil
		case "content_block_start":
			if ev.ContentBlock.Type == "tool_use" {
				i := len(s.toolIndex)
				s.toolIndex[ev.Index] = i
				return one(llm.Delta{ToolCalls: []llm.ToolCallDelta{{Index: i, ToolCall: llm.ToolCall{
					ID: ev.ContentBlock.ID, Type: "function", Function: llm.FunctionCall{Name: ev.ContentBlock.Name}}}}}), nil
			}
			if t := ev.ContentBlock.Text; ev.ContentBlock.Type == "text" && t != "" {
				return one(llm.Delta{Content: &t}), nil
			}
		case "content_block_delta":
			switch ev.Delta.Type {
			case "text_delta":
				t := ev.Delta.Text
				return one(llm.Delta{Content: &t}), nil
			case "input_json_delta":
				if ev.Delta.PartialJSON == "" {
					continue
				}
				if s.sawArgs == nil {
					s.sawArgs = map[int]bool{}
				}
				s.sawArgs[ev.Index] = true
				return one(llm.Delta{ToolCalls: []llm.ToolCallDelta{{Index: s.toolIndex[ev.Index],
					ToolCall: llm.ToolCall{Function: llm.FunctionCall{Arguments: ev.Delta.PartialJSON}}}}}), nil
			}
		case "content_block_stop":
			// A tool with no parameters streams no arguments; OpenAI clients expect "{}".
			if i, ok := s.toolIndex[ev.Index]; ok && !s.sawArgs[ev.Index] {
				return one(llm.Delta{ToolCalls: []llm.ToolCallDelta{{Index: i,
					ToolCall: llm.ToolCall{Function: llm.FunctionCall{Arguments: "{}"}}}}}), nil
			}
		case "message_delta":
			_ = json.Unmarshal(ev.Usage, &s.usage) // cumulative; only overwrites fields present
			if ev.Delta.StopReason == "" {
				continue
			}
			if ev.Delta.StopReason == "schema_enforcement_failed" {
				return llm.Chunk{Usage: s.usage.toOpenAI()}, &Error{Outcome: "schema_enforcement_failed", Status: 502,
					Message: "model output did not match the schema", Transient: true}
			}
			finish, ok := stopReasons[ev.Delta.StopReason]
			if !ok {
				finish = "stop"
			}
			return llm.Chunk{Choices: []llm.ChunkChoice{{FinishReason: &finish}}, Usage: s.usage.toOpenAI()}, nil
		case "message_stop":
			return llm.Chunk{}, io.EOF
		case "error":
			return llm.Chunk{}, streamError(data)
		}
	}
}
