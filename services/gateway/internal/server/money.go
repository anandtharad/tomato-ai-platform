package server

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"tomato/gateway/internal/limits"
	"tomato/gateway/internal/llm"
	"tomato/gateway/internal/provider"
	"tomato/gateway/internal/trace"
)

const (
	expectedOutput = 512     // tokens, when the caller sets no limit
	mostOutput     = 131_072 // no model here writes more, whatever the caller allows
)

// bill adds up what one request owes. Every provider call goes through it, those
// that failed or were replaced included, so budgets, traces and metrics agree.
type bill struct {
	s    *Server
	owed int64
	used int // tokens, over the same calls
	// cover makes sure the budget holds enough for another call; nil when there is
	// nothing to check. A call it refuses must not be made.
	cover func(m *provider.Model, r *llm.Request) bool
}

func (b *bill) add(m *provider.Model, u llm.Usage) int64 {
	micro := m.CostMicroINR(u, b.s.FXInrPerUSD)
	b.owed += micro
	b.used += u.TotalTokens
	b.s.cost.WithLabelValues(m.Provider.Name, m.ID).Add(inr(micro))
	return micro
}

// likely is the most a call should use: all the output the caller allows, or a usual
// amount if they set no limit.
func likely(m *provider.Model, r *llm.Request) llm.Usage {
	in, out := r.EstimateInput(), expectedOutput
	if n := r.MaxOut(); n > 0 {
		out = min(n, mostOutput) + m.ReasoningHeadroom
	}
	out *= r.Choices()
	return llm.Usage{PromptTokens: in, CompletionTokens: out, TotalTokens: in + out}
}

// covering returns a bill whose further calls raise the hold when they need to.
func (s *Server) covering(ctx context.Context, held limits.Ask, d *limits.Decision) *bill {
	b := &bill{s: s}
	if d == nil {
		return b // Redis is down, and this team has no hard budget
	}
	b.cover = func(m *provider.Model, r *llm.Request) bool {
		u := likely(m, r)
		next := held
		next.EstMicro = max(held.EstMicro, b.owed+m.CostMicroINR(u, s.FXInrPerUSD))
		next.EstTokens = max(held.EstTokens, b.used+u.TotalTokens)
		if next.EstMicro == held.EstMicro && next.EstTokens == held.EstTokens {
			return true
		}
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		got, err := s.Limits.Raise(ctx, next, *d, held)
		if err != nil {
			slog.Error("hold not raised", "request_id", held.RequestID, "err", err)
			return !held.HardStop && s.Limits.GlobalCap < 0
		}
		if got.Verdict != "ok" {
			return false
		}
		held = next
		return true
	}
	return b
}

// settle records what a request cost, and keeps trying while Redis is away: it is
// safe to repeat. If this process dies first, the hold is charged when it expires.
func (s *Server) settle(team string, d limits.Decision, id string, cost int64, tokens int) {
	s.settles.Add(1)
	s.unsettled.Add(1)
	go func() {
		defer s.settles.Done()
		defer s.unsettled.Add(-1)
		for wait := 250 * time.Millisecond; ; wait = min(2*wait, 30*time.Second) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := s.Limits.Settle(ctx, team, d, id, cost, tokens)
			cancel()
			if err == nil {
				return
			}
			slog.Error("spend not recorded yet", "request_id", id, "micro_inr", cost, "err", err)
			select {
			case <-s.closing:
				return
			case <-time.After(wait):
			}
		}
	}()
}

// release gives back what a refused request may hold.
func (s *Server) release(team string, d limits.Decision, id string) {
	s.settles.Add(1)
	go func() {
		defer s.settles.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.Limits.Release(ctx, team, d, id); err != nil {
			slog.Error("hold not released", "request_id", id, "err", err)
		}
	}()
}

// crowd keeps one team from taking every slot, and remembers which keys are over
// their rate, so a flood is refused before it costs a parse or a trip to Redis.
type crowd struct {
	mu      sync.Mutex
	teams   map[string]*atomic.Int64
	refused map[string]refusal
}

type refusal struct {
	until time.Time
	rpm   int
}

// enter counts a request in, unless its team already has limit of them running.
func (c *crowd) enter(team string, limit int) (leave func(), ok bool) {
	c.mu.Lock()
	n := c.teams[team]
	if n == nil {
		n = new(atomic.Int64)
		c.teams[team] = n
	}
	c.mu.Unlock()
	if n.Add(1) > int64(limit) {
		n.Add(-1)
		return nil, false
	}
	return func() { n.Add(-1) }, true
}

// The limit is on any 60 seconds, so until the oldest request leaves that window
// every other one is certain to be refused.
func (c *crowd) refuse(key string, rpm int, wait time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refused[key] = refusal{time.Now().Add(wait), rpm}
}

func (c *crowd) wait(key string, rpm int) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.refused[key]
	if !ok {
		return 0
	}
	left := time.Until(r.until)
	if left <= 0 || r.rpm != rpm {
		delete(c.refused, key)
		return 0
	}
	return left
}

// paid notes a call's cost on the last attempt.
func paid(rec *trace.Record, micro int64) {
	if n := len(rec.Attempts); n > 0 {
		rec.Attempts[n-1].CostMicroINR += micro
	}
}
