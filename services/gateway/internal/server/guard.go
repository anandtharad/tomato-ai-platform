package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"tomato/gateway/internal/llm"
	"tomato/gateway/internal/pii"
	"tomato/gateway/internal/provider"
	"tomato/gateway/internal/route"
	"tomato/gateway/internal/schema"
	"tomato/gateway/internal/trace"
)

const (
	traceClip    = 8000
	repairPrompt = "Your previous reply did not satisfy the required JSON schema. Problems:\n%s\nReply with only the corrected JSON."
)

// checked validates a complete reply and, if it is wrong, asks once for a
// correction. It returns the call to report, its choices, what earlier calls
// used, and the remaining problem if the repair failed too.
func (s *Server) checked(ctx context.Context, r *llm.Request, plan []*provider.Model, chaos map[string]bool, rec *trace.Record,
	waited *time.Duration, b *bill, ck *schema.Checker, vault *pii.Vault, first outcome) (outcome, []llm.Choice, llm.Usage, string) {
	choices := first.call.agg.Result()
	problem := inspect(ck, choices)
	if problem == "" {
		return first, choices, llm.Usage{}, ""
	}
	// The provider did its job; the call is paid for and then replaced.
	c := first.call
	c.report(route.Success)
	c.close()
	used, est := usageOf(c, r)
	paid(rec, b.add(c.model, used, est))
	rec.UsageEstimated = est
	rec.Provider, rec.Model = c.model.Provider.Name, c.model.ID
	if len(choices) > 1 {
		return outcome{}, nil, used, problem
	}

	// The reply goes back out, perhaps to another provider, so it is cleaned as any
	// other text would be.
	wrong := *choices[0].Message.Content
	if s.hideNames(ctx, rec, vault, wrong, problem) != nil {
		return outcome{}, nil, used, problem
	}
	fix := *r
	fix.Messages = append(append([]llm.Message(nil), r.Messages...),
		llm.Message{Role: "assistant", Content: quote(orBlank(vault.Redact(wrong)))},
		llm.Message{Role: "user", Content: quote(fmt.Sprintf(repairPrompt, vault.Redact(problem)))})
	same := []*provider.Model{c.model}
	for _, m := range plan {
		if m != c.model {
			same = append(same, m)
		}
	}
	rec.SchemaRepaired = true
	second := s.execute(ctx, &fix, same, chaos, rec, waited, b, true)
	if second.call == nil {
		return outcome{}, nil, used, problem
	}
	choices = second.call.agg.Result()
	if problem = inspect(ck, choices); problem == "" {
		return second, choices, used, ""
	}
	second.call.report(route.Success)
	second.call.close()
	again, guessed := usageOf(second.call, &fix)
	paid(rec, b.add(second.call.model, again, guessed))
	return outcome{}, nil, addUsage(used, again), problem
}

// inspect cleans each choice in place and describes the first problem found.
// Tool calls, refusals and replies cut off by the caller's own token limit are
// passed through, as OpenAI does.
func inspect(ck *schema.Checker, choices []llm.Choice) string {
	if ck == nil {
		return ""
	}
	for i := range choices {
		m := &choices[i].Message
		if len(m.ToolCalls) > 0 || m.Content == nil || choices[i].FinishReason != "stop" {
			continue
		}
		fixed, problem := ck.Check(*m.Content)
		if problem != "" {
			return problem
		}
		m.Content = &fixed
	}
	return ""
}

func orBlank(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(empty reply)"
	}
	return s
}

func quote(s string) json.RawMessage {
	b, _ := json.Marshal(s) // a string always marshals
	return b
}

func addUsage(a, b llm.Usage) llm.Usage {
	if a.TotalTokens == 0 {
		return b
	}
	ar, aw := a.Cached()
	br, bw := b.Cached()
	return llm.Usage{PromptTokens: a.PromptTokens + b.PromptTokens, CompletionTokens: a.CompletionTokens + b.CompletionTokens,
		TotalTokens: a.TotalTokens + b.TotalTokens, PromptTokensDetails: &llm.PromptDetails{CachedTokens: ar + br, CacheWriteTokens: aw + bw}}
}

type ended struct{}

func (ended) Next() (llm.Chunk, error) { return llm.Chunk{}, io.EOF }
func (ended) Close() error             { return nil }

// cachedCall stands in for an upstream call when the answer is already here.
func cachedCall() *call {
	idle := time.NewTimer(time.Hour)
	return &call{stream: ended{}, cancel: func() {}, watchdog: idle, silent: new(atomic.Bool), idle: time.Hour, waited: new(time.Duration),
		report: func(route.Result) {}, agg: llm.NewAggregator(), started: time.Now()}
}

// replay turns a finished call back into a stream of its checked choices.
func (c *call) replay(choices []llm.Choice) {
	c.watchdog.Stop()
	_ = c.stream.Close()
	c.stream, c.early = ended{}, replayed(choices)
}

func replayed(choices []llm.Choice) (out []llm.Chunk) {
	for _, ch := range choices {
		d := llm.Delta{Content: ch.Message.Content, Refusal: ch.Message.Refusal}
		for i, tc := range ch.Message.ToolCalls {
			d.ToolCalls = append(d.ToolCalls, llm.ToolCallDelta{Index: i, ToolCall: tc})
		}
		finish := ch.FinishReason
		out = append(out, llm.Chunk{Choices: []llm.ChunkChoice{{Index: ch.Index, Delta: d}}},
			llm.Chunk{Choices: []llm.ChunkChoice{{Index: ch.Index, FinishReason: &finish}}})
	}
	return out
}

func restoreChoices(v *pii.Vault, in []llm.Choice) []llm.Choice {
	out := append([]llm.Choice(nil), in...)
	for i := range out {
		m := &out[i].Message
		if m.Content != nil {
			// A JSON reply needs its values escaped; for plain text it is the same thing.
			t := v.Restore(*m.Content, json.Valid([]byte(*m.Content)))
			m.Content = &t
		}
		m.ToolCalls = append([]llm.ToolCall(nil), m.ToolCalls...)
		for j := range m.ToolCalls {
			f := &m.ToolCalls[j].Function
			f.Arguments = v.Restore(f.Arguments, true)
		}
	}
	return out
}

// restoreDelta restores one streamed delta. When a tool call or the end of the
// choice follows held-back text, that text is flushed first.
func restoreDelta(r *pii.Restorer, choice int, d *llm.Delta, end bool) {
	lane := fmt.Sprintf("c%d", choice)
	text := ""
	if d.Content != nil {
		text = *d.Content
	}
	if out := r.Push(lane, text, false, end || len(d.ToolCalls) > 0); out != "" || d.Content != nil {
		d.Content = &out
	}
	calls := append([]llm.ToolCallDelta(nil), d.ToolCalls...)
	for i := range calls {
		f := &calls[i].Function
		f.Arguments = r.Push(fmt.Sprintf("%s/t%d", lane, calls[i].Index), f.Arguments, true, false)
	}
	d.ToolCalls = calls
}

func countList(m map[string]int) string {
	parts := make([]string, 0, len(m))
	for k, n := range m {
		parts = append(parts, fmt.Sprintf("%s=%d", strings.ToLower(k), n))
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

func clip(s string) string {
	if len(s) > traceClip {
		return strings.ToValidUTF8(s[:traceClip], "") + "…"
	}
	return s
}

func traceInput(msgs []llm.Message) string {
	b, _ := json.Marshal(msgs)
	return clip(string(b))
}

// recorded is the reply as it may be stored. It is cleaned again, because a model
// can produce personal data nobody sent it.
func (s *Server) recorded(rec *trace.Record, c *call, choices []llm.Choice) string {
	if choices == nil {
		choices = c.agg.Result()
	}
	v := pii.NewVault()
	var texts []string
	for _, ch := range choices {
		if ch.Message.Content != nil {
			texts = append(texts, *ch.Message.Content)
		}
		for _, t := range ch.Message.ToolCalls {
			texts = append(texts, t.Function.Arguments)
		}
	}
	if s.hideNames(context.Background(), rec, v, texts...) != nil {
		return "(not kept: the strict privacy check could not run)"
	}
	return joined(choices, v.Redact)
}

func traceText(c *call, choices []llm.Choice) string {
	if choices == nil {
		choices = c.agg.Result()
	}
	return joined(choices, func(s string) string { return s })
}

func joined(choices []llm.Choice, clean func(string) string) string {
	var parts []string
	for _, ch := range choices {
		if ch.Message.Content != nil {
			parts = append(parts, clean(*ch.Message.Content))
		}
		for _, t := range ch.Message.ToolCalls {
			parts = append(parts, t.Function.Name+"("+clean(t.Function.Arguments)+")")
		}
	}
	return clip(strings.Join(parts, "\n"))
}

// hideNames teaches the vault which names and addresses to hide in texts, when the
// request asked for strict checking.
func (s *Server) hideNames(ctx context.Context, rec *trace.Record, v *pii.Vault, texts ...string) error {
	if !rec.Strict || len(texts) == 0 {
		return nil
	}
	if s.PIIModel == nil {
		return errors.New("no model service")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	found, err := s.PIIModel.Find(ctx, texts)
	if err == nil {
		v.Add(found)
	}
	return err
}

// settings is the rest of what a model is sent, for seeing later why it answered as
// it did. Tools and schemas have been cleaned by now.
func settings(r *llm.Request) string {
	b, _ := json.Marshal(struct {
		Temperature    *float64            `json:"temperature,omitempty"`
		TopP           *float64            `json:"top_p,omitempty"`
		MaxOutput      int                 `json:"max_output_tokens,omitempty"`
		N              *int                `json:"n,omitempty"`
		Seed           *int64              `json:"seed,omitempty"`
		Tools          []llm.Tool          `json:"tools,omitempty"`
		ToolChoice     json.RawMessage     `json:"tool_choice,omitempty"`
		ResponseFormat *llm.ResponseFormat `json:"response_format,omitempty"`
	}{r.Temperature, r.TopP, r.MaxOut(), r.N, r.Seed, r.Tools, r.ToolChoice, r.ResponseFormat})
	if len(b) <= 2 {
		return ""
	}
	return clip(string(b))
}

// modelPII fails closed: a caller who asked for strict checking must not have
// names sent out because the checker was down.
func (s *Server) modelPII(ctx context.Context, r *llm.Request) (map[string][]pii.Span, error) {
	if s.PIIModel == nil {
		return nil, errors.New("no model service")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return s.PIIModel.Find(ctx, pii.Texts(r))
}
