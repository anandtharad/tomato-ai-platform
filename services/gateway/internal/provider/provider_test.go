package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"tomato/gateway/internal/llm"
)

func catalog(t *testing.T) *Catalog {
	t.Helper()
	c, err := Load("", "http://mock")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func parse(t *testing.T, s string) *llm.Request {
	t.Helper()
	var r llm.Request
	if err := json.Unmarshal([]byte(s), &r); err != nil {
		t.Fatal(err)
	}
	if p, m := r.Validate(); m != "" {
		t.Fatal(p, m)
	}
	return &r
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func collect(t *testing.T, s llm.Stream, n int) *llm.Aggregator {
	t.Helper()
	a := llm.NewAggregator()
	for {
		c, err := s.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		a.Add(c)
	}
	if !a.Finished(n) {
		t.Fatal("stream did not finish")
	}
	return a
}

func body(s string) io.ReadCloser { return io.NopCloser(strings.NewReader(s)) }

func TestCost(t *testing.T) {
	c := catalog(t)
	luna, haiku := c.Find("gpt-6-luna"), c.Find("claude-haiku-5-5")
	cases := []struct {
		m    *Model
		u    llm.Usage
		want int64
	}{
		{luna, llm.Usage{PromptTokens: 1_000_000 / 10, CompletionTokens: 10_000}, 1_500_000},                                                              // 100k×0.10 + 10k×0.50 = $0.015
		{luna, llm.Usage{PromptTokens: 1000, PromptTokensDetails: &llm.PromptDetails{CachedTokens: 800}}, 2800},                                           // 200×0.10 + 800×0.01 = 28 µ$
		{luna, llm.Usage{PromptTokens: 300_000, CompletionTokens: 1000}, 6_075_000},                                                                       // long: 300k×0.20 + 1k×0.75
		{haiku, llm.Usage{PromptTokens: 100_001, CompletionTokens: 1000}, 5_250_050},                                                                      // long: ×5
		{haiku, llm.Usage{PromptTokens: 100, PromptTokensDetails: &llm.PromptDetails{CachedTokens: 20, CacheWriteTokens: 80}, CompletionTokens: 0}, 1020}, // 0.2+10 µ$
	}
	for i, x := range cases {
		if got := x.m.CostMicroINR(x.u, 100); got < x.want || got > x.want+1 {
			t.Errorf("case %d: got %d want %d", i, got, x.want)
		}
	}
}

func TestAnthropicRequest(t *testing.T) {
	c := catalog(t)
	r := parse(t, `{"model":"auto","temperature":0,"top_p":0.5,"stop":["\n","END"],"max_tokens":50,
	 "tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object","properties":{"id":{"type":"string"}}}}}],"tool_choice":"required",
	 "messages":[{"role":"system","content":"be kind"},{"role":"user","content":"a"},{"role":"user","content":"b"},
	  {"role":"assistant","content":null,"tool_calls":[{"id":"1","type":"function","function":{"name":"lookup","arguments":"{\"id\":\"x\"}"}},{"id":"2","type":"function","function":{"name":"lookup","arguments":"broken"}}]},
	  {"role":"tool","tool_call_id":"1","content":"r1"},{"role":"tool","tool_call_id":"2","content":"r2"}]}`)
	b, err := anthropicBody(c.Find("claude-haiku-5-5"), r)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := b["temperature"]; ok {
		t.Error("temperature must never reach Claude")
	}
	want := `[{"role":"user","content":[{"text":"a","type":"text"},{"text":"b","type":"text"}]},` +
		`{"role":"assistant","content":[{"id":"1","input":{"id":"x"},"name":"lookup","type":"tool_use"},{"id":"2","input":{},"name":"lookup","type":"tool_use"}]},` +
		`{"role":"user","content":[{"content":"r1","tool_use_id":"1","type":"tool_result"},{"content":"r2","tool_use_id":"2","type":"tool_result"}]}]`
	if got := asJSON(t, b["messages"]); got != want {
		t.Errorf("messages\n got %s\nwant %s", got, want)
	}
	if got := asJSON(t, []any{b["system"], b["stop_sequences"], b["tool_choice"], b["max_tokens"], b["thinking"]}); got !=
		`["be kind",["END"],{"type":"any"},50,{"type":"disabled"}]` {
		t.Error(got)
	}
	b, _ = anthropicBody(c.Find("claude-sonnet-5-6"), r)
	if got := asJSON(t, []any{b["tool_choice"], b["max_tokens"], b["output_config"]}); got != `[{"type":"auto"},4050,{"effort":"low"}]` {
		t.Error(got)
	}
}

func TestAnthropicSchema(t *testing.T) {
	r := parse(t, `{"model":"auto","messages":[{"role":"user","content":"a"}],"response_format":{"type":"json_schema","json_schema":{"name":"x","schema":
	 {"type":"object","properties":{"maximum":{"type":"number","maximum":5},"l":{"type":"array","items":{"type":"object","properties":{}}}}}}}}`)
	b, err := anthropicBody(catalog(t).Find("claude-sonnet-5-6"), r)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"effort":"low","format":{"schema":{"additionalProperties":false,"properties":{"l":{"items":{"additionalProperties":false,"properties":{},"type":"object"},"type":"array"},"maximum":{"type":"number"}},"type":"object"},"type":"json_schema"}}`
	if got := asJSON(t, b["output_config"]); got != want {
		t.Errorf("got %s", got)
	}
}

func TestAnthropicStream(t *testing.T) {
	const s = `event: message_start
data: {"type":"message_start","message":{"usage":{"input_tokens":10,"cache_read_input_tokens":90,"cache_creation_input_tokens":5,"output_tokens":1}}}

event: ping
data: {"type":"ping"}

data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Let me "}}

data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"look."}}

data: {"type":"content_block_stop","index":0}

data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"t1","name":"a","input":{}}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":""}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"x\":"}}

data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"1}"}}

data: {"type":"content_block_stop","index":1}

data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"t2","name":"b","input":{}}}

data: {"type":"content_block_stop","index":2}

data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":40}}

data: {"type":"message_stop"}

`
	b := body(s)
	a := collect(t, &anthropicStream{body: b, sse: llm.NewSSE(b), toolIndex: map[int]int{}}, 1)
	want := `[{"index":0,"message":{"role":"assistant","content":"Let me look.","refusal":null,"tool_calls":[{"id":"t1","type":"function","function":{"name":"a","arguments":"{\"x\":1}"}},{"id":"t2","type":"function","function":{"name":"b","arguments":"{}"}}]},"logprobs":null,"finish_reason":"tool_calls"}]`
	if got := asJSON(t, a.Result()); got != want {
		t.Errorf("got %s", got)
	}
	if u := a.Usage; u.PromptTokens != 105 || u.CompletionTokens != 40 || u.PromptTokensDetails.CachedTokens != 90 {
		t.Errorf("usage %+v", u)
	}
}

func TestGeminiQuirks(t *testing.T) {
	// Two whole tool calls that both claim index 0, and thinking tokens that
	// appear only in the total.
	const s = `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"a","function":{"name":"f","arguments":"{\"n\":1}"},"extra_content":{"google":{"thought_signature":"S"}}}]}}]}

data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"b","function":{"name":"f","arguments":"{\"n\":2}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":45}}

data: [DONE]

`
	b := body(s)
	a := collect(t, &openAIStream{body: b, sse: llm.NewSSE(b), fixer: newToolFixer()}, 1)
	calls := a.Result()[0].Message.ToolCalls
	if len(calls) != 2 || calls[0].Function.Arguments != `{"n":1}` || calls[1].Function.Arguments != `{"n":2}` {
		t.Fatalf("calls were spliced: %+v", calls)
	}
	if !strings.Contains(string(calls[0].ExtraContent), `"S"`) {
		t.Error("thought signature lost")
	}
	if a.Usage.CompletionTokens != 35 {
		t.Errorf("thinking tokens not billed: %+v", a.Usage)
	}
	c := catalog(t)
	r := parse(t, `{"model":"auto","messages":[{"role":"user","content":"x"},{"role":"assistant","tool_calls":[{"id":"1","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"1","content":"ok"}]}`)
	if got := asJSON(t, openAIBody(c.Find("gemini-helium"), r, true)); !strings.Contains(got, "skip_thought_signature_validator") {
		t.Error("foreign tool call sent to Gemini without a signature")
	}
	r.Messages[1].ToolCalls[0].ExtraContent = json.RawMessage(`{"google":{}}`)
	if got := asJSON(t, openAIBody(c.Find("openai/gpt-oss-20b"), r, true)); strings.Contains(got, "extra_content") {
		t.Error("Google-only field leaked to another provider")
	}
}

func TestAProvidersOwnBadJSONIsNotTheCallersFault(t *testing.T) {
	e := statusError(400, []byte(`{"error":{"message":"Failed to validate JSON. Please adjust your prompt.","type":"invalid_request_error","code":"json_validate_failed","failed_generation":"{"}}`), nil)
	if e.Outcome != "bad_json" || e.Status == 400 || !e.Transient || e.Unhealthy {
		t.Errorf("%+v", e)
	}
	if e := statusError(400, []byte(`{"error":{"message":"messages is required"}}`), nil); e.Status != 400 || e.Transient {
		t.Errorf("%+v", e)
	}
}

// Only a call that cannot have been billed may be written off.
func TestWhichFailuresMayBeOnTheBill(t *testing.T) {
	for status, refused := range map[int]bool{400: true, 401: true, 402: true, 403: true, 404: true, 413: true, 422: true, 429: true,
		408: false, 499: false, 500: false, 502: false, 503: false, 504: false, 529: false} {
		if e := statusError(status, []byte(`{"error":{"message":"x"}}`), http.Header{}); e.Refused != refused {
			t.Errorf("%d: refused is %v", status, e.Refused)
		}
	}
	if statusError(400, []byte(`{"error":{"message":"x","code":"json_validate_failed"}}`), http.Header{}).Refused {
		t.Error("a model that wrote broken JSON has done work")
	}
	for _, text := range []string{"rate_limit", "overloaded", "something else"} {
		if e := streamError([]byte(text)); e.Refused {
			t.Errorf("%q inside a stream that had begun is not a refusal", text)
		}
	}
	if !netError(&net.OpError{Op: "dial", Err: errors.New("refused")}).Refused {
		t.Error("a provider that was never reached cannot bill")
	}
	if netError(&net.OpError{Op: "read", Err: errors.New("reset")}).Refused || netError(context.DeadlineExceeded).Refused {
		t.Error("one that went silent can")
	}
}

func TestAnUnreadableCountDoesNotSpoilTheAnswer(t *testing.T) {
	s, err := readWhole(strings.NewReader(`{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":"many","completion_tokens":[1]}}`))
	if err != nil {
		t.Fatal(err)
	}
	text := ""
	for {
		c, err := s.Next()
		if err != nil {
			break
		}
		if c.Usage != nil {
			t.Errorf("believed %+v", c.Usage)
		}
		for _, x := range c.Choices {
			if x.Delta.Content != nil {
				text += *x.Delta.Content
			}
		}
	}
	if text != "hi" {
		t.Errorf("%q", text)
	}
}
