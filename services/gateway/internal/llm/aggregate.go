package llm

import (
	"encoding/json"
	"sort"
	"strings"
)

type AssistantMessage struct {
	Role      string     `json:"role"`
	Content   *string    `json:"content"`
	Refusal   *string    `json:"refusal"`
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
}

type Choice struct {
	Index        int              `json:"index"`
	Message      AssistantMessage `json:"message"`
	Logprobs     json.RawMessage  `json:"logprobs"`
	FinishReason string           `json:"finish_reason"`
}

type partial struct {
	text, refusal strings.Builder
	tools         map[int]*ToolCall
	finish        string
}

// Aggregator folds chunks into a complete response, and doubles as the record
// of what was generated when a client disconnects before usage arrives.
type Aggregator struct {
	choices map[int]*partial
	Usage   *Usage
}

func NewAggregator() *Aggregator { return &Aggregator{choices: map[int]*partial{}} }

func (a *Aggregator) Add(c Chunk) {
	if c.Usage != nil {
		a.Usage = c.Usage
	}
	for _, ch := range c.Choices {
		p := a.choices[ch.Index]
		if p == nil {
			p = &partial{tools: map[int]*ToolCall{}}
			a.choices[ch.Index] = p
		}
		if ch.Delta.Content != nil {
			p.text.WriteString(*ch.Delta.Content)
		}
		if ch.Delta.Refusal != nil {
			p.refusal.WriteString(*ch.Delta.Refusal)
		}
		for _, d := range ch.Delta.ToolCalls {
			tc := p.tools[d.Index]
			if tc == nil {
				tc = &ToolCall{Type: "function"}
				p.tools[d.Index] = tc
			}
			if d.ID != "" {
				tc.ID = d.ID
			}
			tc.Function.Name += d.Function.Name
			tc.Function.Arguments += d.Function.Arguments
			if len(d.ExtraContent) > 0 {
				tc.ExtraContent = d.ExtraContent
			}
		}
		if ch.FinishReason != nil {
			p.finish = *ch.FinishReason
		}
	}
}

// Finished reports whether every one of n choices ended properly.
func (a *Aggregator) Finished(n int) bool {
	if len(a.choices) < n {
		return false
	}
	for _, p := range a.choices {
		if p.finish == "" {
			return false
		}
	}
	return true
}

func (a *Aggregator) EstimateOutput() (n int) {
	for _, p := range a.choices {
		n += EstimateText(p.text.String())
		for _, t := range p.tools {
			n += EstimateText(t.Function.Name + t.Function.Arguments)
		}
	}
	return n
}

func (a *Aggregator) Result() []Choice {
	out := make([]Choice, 0, len(a.choices))
	for i, p := range a.choices {
		m := AssistantMessage{Role: "assistant"}
		if s := p.refusal.String(); s != "" {
			m.Refusal = &s
		}
		idx := make([]int, 0, len(p.tools))
		for k := range p.tools {
			idx = append(idx, k)
		}
		sort.Ints(idx)
		for _, k := range idx {
			m.ToolCalls = append(m.ToolCalls, *p.tools[k])
		}
		if s := p.text.String(); s != "" || (len(m.ToolCalls) == 0 && m.Refusal == nil) {
			m.Content = &s
		}
		out = append(out, Choice{Index: i, Message: m, FinishReason: p.finish})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Index < out[j].Index })
	return out
}
