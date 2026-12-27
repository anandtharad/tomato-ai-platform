package server

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"tomato/gateway/internal/ledger"
	"tomato/gateway/internal/limits"
	"tomato/gateway/internal/llm"
	"tomato/gateway/internal/provider"
	"tomato/gateway/internal/trace"
)

const (
	expectedOutput = 512     // tokens, when the caller sets no limit
	mostOutput     = 131_072 // no model here writes more, whatever the caller allows
	ledgerWait     = 2 * time.Second
	// Rows that wait in memory for a database that is away. Past this many, teams without
	// a budget are refused too: the next step would be running out of memory, and with it
	// losing all of them.
	mostWaiting = 50_000
	// Requests whose budget is still to be put right. Past this many, a refused request
	// does not wait for Redis: the ledger corrects the budget later.
	mostUnsettled = 10_000
)

// bill adds up what one request owes. Every provider call goes through it, those
// that failed or were replaced included, so budgets, traces and metrics agree.
type bill struct {
	s    *Server
	owed int64
	used int // tokens, over the same calls

	// Each call has a row in the ledger, written before it is made. One is open at a time.
	row   ledger.Row // of the request; what is the same for all its calls
	calls int
	open  *ledger.Row
	must  bool // a budget depends on it, so a call that cannot be written down is not made

	// cover makes sure the budget holds enough for another call; nil when there is
	// nothing to check. A call it refuses must not be made.
	cover func(m *provider.Model, r *llm.Request) bool
}

func (b *bill) add(m *provider.Model, u llm.Usage, guessed bool) int64 {
	micro := m.CostMicroINR(u, b.s.FXInrPerUSD)
	b.owed += micro
	b.used += u.TotalTokens
	state := ledger.Settled
	if guessed {
		state = ledger.Estimated
	}
	b.close(state, micro, u.TotalTokens, "")
	b.s.cost.WithLabelValues(m.Provider.Name, m.ID).Add(inr(micro))
	return micro
}

// record writes a call down before it is made. If that fails and a budget depends on it,
// the call must not be made.
func (b *bill) record(ctx context.Context, m *provider.Model, r *llm.Request) error {
	if b.s.Book == nil {
		return nil
	}
	b.end() // a call nobody spoke for
	b.calls++
	u := likely(m, r)
	row := b.row
	row.ID, row.Kind, row.Provider, row.Model = fmt.Sprintf("%s:%d", row.RequestID, b.calls), ledger.Call, m.Provider.Name, m.ID
	row.HeldMicro, row.HeldTokens, row.At = m.CostMicroINR(u, b.s.FXInrPerUSD), int64(u.TotalTokens), time.Now()
	b.open = &row
	ctx, cancel := context.WithTimeout(ctx, ledgerWait)
	defer cancel()
	err := b.s.Book.Open(ctx, row)
	if err != nil && (b.must || b.s.Book.Pending() > mostWaiting) {
		b.close(ledger.Released, 0, 0, "not called: this row could not be written in time")
		return err
	}
	return nil // without a budget the call goes ahead, and the row is written when it ends
}

func (b *bill) close(state string, micro int64, tokens int, why string) {
	if b.open == nil {
		return
	}
	row := *b.open
	b.open = nil
	row.State, row.ChargedMicro, row.Tokens, row.Why = state, micro, int64(tokens), why
	b.s.Book.Close(row)
}

// failed closes a call that gave no usable reply and no usage. A provider that refused
// did no work. One that broke or went silent may have, and may bill for it; the team is
// not charged, as an outage must not use up budgets, and the row stays unresolved with
// the most it can have cost.
func (b *bill) failed(err *provider.Error) {
	if err.Refused {
		b.close(ledger.Released, 0, 0, "")
		return
	}
	b.close(ledger.Unresolved, 0, 0, "the provider failed ("+err.Outcome+") and did not say what it had done; not charged")
}

// end closes what is still open when the request is over: its caller hung up.
func (b *bill) end() {
	b.close(ledger.Unresolved, 0, 0, "given up before the provider answered; not charged")
}

// free notes the tokens of an answer that cost nothing. They count towards token budgets.
func (b *bill) free(tokens int) {
	if b.s.Book == nil || tokens == 0 {
		return
	}
	row := b.row
	row.ID, row.Kind, row.At, row.State, row.Tokens = row.RequestID+":free", ledger.Cached, time.Now(), ledger.Settled, int64(tokens)
	b.s.Book.Close(row)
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

// hard: this team must never spend more than it has.
func hard(a limits.Ask) bool { return a.HardStop && (a.BudgetMicro >= 0 || a.TokenBudget >= 0) }

// covering returns a bill whose further calls raise the hold when they need to.
func (s *Server) covering(ctx context.Context, held limits.Ask, d *limits.Decision) *bill {
	b := &bill{s: s, must: hard(held), row: ledger.Row{RequestID: held.RequestID, TeamID: held.TeamID, Period: s.Limits.Period(), Day: s.Limits.Day()}}
	if d != nil { // the accounts that hold it, which midnight may have closed since
		b.row.Period = d.Period
		if d.Day != "" {
			b.row.Day = d.Day
		}
	}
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
	s.untilDone("spend not recorded yet", id, func(ctx context.Context) error {
		return s.Limits.Settle(ctx, team, d, id, cost, tokens)
	})
}

// release gives back what a refused request may hold. It is repeated just like settle: a
// hold that is left behind is charged when it expires, for a request that was refused.
func (s *Server) release(team string, d limits.Decision, id string) {
	s.untilDone("hold not released yet", id, func(ctx context.Context) error {
		err := s.Limits.Release(ctx, team, d, id)
		if err != nil && s.unsettled.Load() > mostUnsettled {
			slog.Error("hold given up; the ledger will correct the budget", "request_id", id, "err", err)
			return nil
		}
		return err
	})
}

func (s *Server) untilDone(what, id string, do func(context.Context) error) {
	s.settles.Add(1)
	s.unsettled.Add(1)
	go func() {
		defer s.settles.Done()
		defer s.unsettled.Add(-1)
		for wait := 250 * time.Millisecond; ; wait = min(2*wait, 30*time.Second) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := do(ctx)
			cancel()
			if err == nil {
				return
			}
			slog.Error(what, "request_id", id, "err", err)
			select {
			case <-s.closing:
				return
			case <-time.After(wait):
			}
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
