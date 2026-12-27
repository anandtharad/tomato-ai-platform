package console

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"tomato/gateway/internal/ledger"
	"tomato/gateway/internal/limits"
)

const checkEvery = time.Minute

// books is the last look at the spending ledger.
type books struct {
	mu      sync.Mutex
	at      time.Time
	failed  bool
	drifts  []ledger.Drift // of the last hour
	when    []time.Time
	summary ledger.Summary
}

// KeepBooks looks after the ledger until ctx ends: it closes the calls of gateways that
// died, and puts right any budget in Redis that does not match. Several consoles may do
// this at once.
func (c *Console) KeepBooks(ctx context.Context) {
	k := &ledger.Checker{Pool: c.Pool, Limits: &limits.Limiter{Redis: c.Redis, GlobalCap: -1, Now: time.Now}}
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(checkEvery):
		}
		c.checkBooks(ctx, k)
	}
}

// accounts reads what teams have spent, from the ledger where Redis has forgotten it.
func (c *Console) accounts() *limits.Limiter {
	l := &limits.Limiter{Redis: c.Redis, Now: time.Now}
	if os.Getenv("LEDGER") != "off" {
		l.Books = ledger.Reader(c.Pool)
	}
	return l
}

func (c *Console) checkBooks(ctx context.Context, k *ledger.Checker) {
	ctx, cancel := context.WithTimeout(ctx, checkEvery)
	defer cancel()
	n, err := k.Abandoned(ctx)
	if n > 0 {
		slog.Warn("calls nobody closed were charged at their estimate", "count", n)
	}
	var drifts []ledger.Drift
	var sum ledger.Summary
	if err == nil {
		drifts, err = k.Run(ctx)
	}
	if err == nil {
		sum, err = k.Summary(ctx)
	}
	if err != nil && ctx.Err() == nil {
		slog.Error("the ledger was not checked", "err", err)
	}
	b := &c.books
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failed = err != nil
	now := time.Now()
	for _, d := range drifts {
		b.drifts, b.when = append(b.drifts, d), append(b.when, now)
	}
	for len(b.when) > 0 && now.Sub(b.when[0]) > time.Hour {
		b.drifts, b.when = b.drifts[1:], b.when[1:]
	}
	if err == nil {
		b.at, b.summary = now, sum
	}
}

// booksAlerts says what a person should know about the ledger.
func (c *Console) booksAlerts(add func(level, key, f string, a ...any)) {
	b := &c.books
	b.mu.Lock()
	defer b.mu.Unlock()
	fixed, left := 0, 0
	for _, d := range b.drifts {
		if d.Fixed {
			fixed++
		} else {
			left++
		}
	}
	if left > 0 {
		add("bad", "books", "%d budgets do not match the spending ledger and could not be corrected yet.", left)
	}
	if fixed > 0 {
		add("warn", "books:fixed", "%d budgets had lost track of spending in the last hour, and were corrected from the ledger.", fixed)
	}
	if b.failed {
		add("warn", "books:unchecked", "The spending ledger could not be checked.")
	}
}

func (c *Console) ledger(w http.ResponseWriter, r *http.Request) {
	rows, err := c.rows(r.Context(), `SELECT l.request_id, coalesce(t.slug, l.team_id) AS team, l.provider, l.model, l.opened_at, (l.held_micro / 1e6)::float8 AS most, (l.charged_micro / 1e6)::float8 AS charged, l.why
		FROM ledger l LEFT JOIN teams t ON t.id::text = l.team_id WHERE l.state = 'unresolved' ORDER BY l.opened_at DESC LIMIT 100`)
	c.books.mu.Lock()
	at, sum := c.books.at, c.books.summary
	c.books.mu.Unlock()
	out := map[string]any{"unresolved": rows, "week": sum, "checked_at": nil}
	if !at.IsZero() {
		out["checked_at"] = at.UTC()
	}
	reply(w, out, err)
}
