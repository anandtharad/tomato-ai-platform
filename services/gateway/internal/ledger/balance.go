package ledger

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"tomato/gateway/internal/limits"
)

// abandonAfter is longer than a request may take, and than a gateway may need to store
// how its calls ended after a short outage.
const abandonAfter = 10 * time.Minute

// Rebuild says what a team has spent this month, or the platform today, for a Redis that
// does not know. kept is what Redis still had from before there was a ledger: what the
// ledger does not know of it is written down first, so nobody starts again at zero.
func (b *Book) Rebuild(ctx context.Context, a limits.Account, kept limits.Balance) (limits.Balance, error) {
	var out limits.Balance
	err := pgx.BeginFunc(ctx, b.pool, func(tx pgx.Tx) error {
		// Two gateways may meet the same empty balance; only one brings it in.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(7063, hashtext($1))", a.TeamID+a.Period+a.Day); err != nil {
			return err
		}
		var err error
		if out, err = balance(ctx, tx, a); err != nil {
			return err
		}
		micro, tokens := max(0, kept.Micro-out.Micro), max(0, kept.Tokens-out.Tokens)
		if micro == 0 && tokens == 0 {
			return nil
		}
		slog.Warn("brought a balance into the ledger", "team", a.TeamID, "period", a.Period, "day", a.Day, "micro_inr", micro)
		out.Micro, out.Tokens = out.Micro+micro, out.Tokens+tokens
		_, err = tx.Exec(ctx, `INSERT INTO ledger (id, request_id, team_id, period, day, kind, provider, model, state, held_micro, held_tokens, charged_micro, tokens, closed_at, why)
			VALUES ('opening:' || gen_random_uuid(), '', $1, $2, $3, 'opening', '', '', 'settled', 0, 0, $4, $5, now(), 'spent before it was in the ledger')`, a.TeamID, a.Period, a.Day, micro, tokens)
		return err
	})
	return out, err
}

// Reader is for those who read balances and make no calls, such as the console.
func Reader(pool *pgxpool.Pool) limits.Books { return &Book{pool: pool} }

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// balance adds up a team's month, or the platform's day. A request that is still running
// counts as held, with all of its calls: Redis will be told its whole cost at once.
func balance(ctx context.Context, q querier, a limits.Account) (limits.Balance, error) {
	var b limits.Balance
	where, args := "team_id = $1 AND period = $2", []any{a.TeamID, a.Period}
	if a.Day != "" {
		where, args = "day = $1", []any{a.Day}
	}
	if err := q.QueryRow(ctx, "SELECT coalesce(sum(charged_micro), 0)::bigint, coalesce(sum(tokens), 0)::bigint, count(*) FILTER (WHERE id IN (request_id || ':1', request_id || ':free')) FROM ledger WHERE "+where, args...).Scan(&b.Micro, &b.Tokens, &b.Requests); err != nil {
		return b, err
	}
	rows, err := q.Query(ctx, `SELECT request_id, sum(charged_micro)::bigint, sum(tokens)::bigint, coalesce(sum(held_micro) FILTER (WHERE state = 'open'), 0)::bigint,
		coalesce(sum(held_tokens) FILTER (WHERE state = 'open'), 0)::bigint, extract(epoch FROM now() - max(opened_at))::float8
		FROM ledger WHERE request_id IN (SELECT request_id FROM ledger WHERE state = 'open' AND `+where+`) GROUP BY request_id`, args...)
	if err != nil {
		return b, err
	}
	defer rows.Close()
	for rows.Next() {
		var h limits.Hold
		var paid, used int64
		var age float64
		if err := rows.Scan(&h.RequestID, &paid, &used, &h.Micro, &h.Tokens, &age); err != nil {
			return b, err
		}
		b.Micro, b.Tokens = b.Micro-paid, b.Tokens-used
		b.Requests--
		h.Micro, h.Tokens, h.Age = h.Micro+paid, h.Tokens+used, time.Duration(age*float64(time.Second))
		b.Holds = append(b.Holds, h)
	}
	return b, rows.Err()
}

// Checker compares the two balances and puts Redis right. A console runs one.
type Checker struct {
	Pool   *pgxpool.Pool
	Limits *limits.Limiter

	seen map[limits.Account]limits.Balance // differences found last time: ledger minus Redis
	runs int
}

const everything = 10 // every so many checks, look at all accounts and not only at busy ones

// Drift is a balance that Redis and the ledger do not agree on.
type Drift struct {
	limits.Account
	Micro int64 // what the ledger has more
	Fixed bool
}

// Abandoned closes the calls of gateways that died. They are charged at what was held:
// the provider may well have answered, and billed.
func (c *Checker) Abandoned(ctx context.Context) (int64, error) {
	tag, err := c.Pool.Exec(ctx, `UPDATE ledger SET state = 'unresolved', charged_micro = held_micro, tokens = held_tokens, closed_at = now(), why = 'the gateway stopped during the call; charged at the estimate'
		WHERE state = 'open' AND opened_at < now() - $1::interval`, abandonAfter)
	return tag.RowsAffected(), err
}

// Run compares every account that moved lately. It corrects Redis only if nothing of that
// account is running, and only when it sees the same difference a second time, because
// the two are written one after the other.
func (c *Checker) Run(ctx context.Context) ([]Drift, error) {
	accounts, err := c.moved(ctx)
	if err != nil {
		return nil, err
	}
	found := map[limits.Account]limits.Balance{}
	var out []Drift
	for _, a := range accounts {
		// Redis first: what happens in between then shows as a balance that has moved.
		have, quiet, err := c.Limits.Look(ctx, a)
		if err != nil {
			return out, err
		}
		want, err := balance(ctx, c.Pool, a)
		if err != nil {
			return out, err
		}
		diff := limits.Balance{Micro: want.Micro - have.Micro, Tokens: want.Tokens - have.Tokens}
		if !quiet || len(want.Holds) > 0 || diff.Micro == 0 && diff.Tokens == 0 {
			continue
		}
		found[a] = diff
		if last, again := c.seen[a]; !again || last.Micro != diff.Micro || last.Tokens != diff.Tokens {
			continue
		}
		fixed, err := c.Limits.Correct(ctx, a, have, want)
		if err != nil {
			return out, err
		}
		if fixed {
			delete(found, a)
		}
		slog.Warn("a budget in Redis did not match the ledger", "team", a.TeamID, "period", a.Period, "day", a.Day, "redis_micro_inr", have.Micro, "ledger_micro_inr", want.Micro, "corrected", fixed)
		out = append(out, Drift{a, diff.Micro, fixed})
	}
	c.seen = found
	return out, nil
}

// moved lists the accounts with a row that was opened or closed in the last quarter of an
// hour, and those that did not match last time. Now and then, and first of all, it lists
// every account that can still be spent from: one that Redis wrongly takes for used up
// makes no calls, so nothing about it would ever move.
func (c *Checker) moved(ctx context.Context) ([]limits.Account, error) {
	const lately = "(opened_at > now() - interval '15 minutes' OR closed_at > now() - interval '15 minutes')"
	q := "SELECT DISTINCT team_id, period, '' FROM ledger WHERE " + lately + ` AND period <> '' AND $2 <> '' AND $3 <> ''
		UNION SELECT DISTINCT $1, '', day FROM ledger WHERE ` + lately + " AND day <> '' LIMIT 5000"
	if c.runs%everything == 0 {
		q = "SELECT DISTINCT team_id, period, '' FROM ledger WHERE period = $2 UNION SELECT $1, '', $3 LIMIT 5000"
	}
	c.runs++
	rows, err := c.Pool.Query(ctx, q, Platform, c.Limits.Period(), c.Limits.Day())
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (a limits.Account, err error) {
		return a, r.Scan(&a.TeamID, &a.Period, &a.Day)
	})
	if err != nil {
		return nil, err
	}
	have := map[limits.Account]bool{}
	for _, a := range out {
		have[a] = true
	}
	for a := range c.seen {
		if !have[a] {
			out = append(out, a)
		}
	}
	return out, nil
}

// Certainty splits what a team spent by how well it is known. The parts add up to the
// whole: what providers reported, what we counted, and what is charged without knowing.
type Certainty struct {
	Reported   int64 // the provider said so, or it was spent before the ledger began
	Estimated  int64 // it answered without saying, so the text was counted
	Unresolved int64 // charged although nobody knows whether it was billed
	AtMost     int64 // the most the unresolved calls can have cost, charged or not
	Calls      int64 // that are unresolved
}

func (b *Book) Certainty(ctx context.Context, team, period string) (c Certainty, err error) {
	return KnownFor(ctx, b.pool, team, period)
}

func KnownFor(ctx context.Context, pool *pgxpool.Pool, team, period string) (c Certainty, err error) {
	err = pool.QueryRow(ctx, `SELECT coalesce(sum(charged_micro) FILTER (WHERE state = 'settled'), 0)::bigint, coalesce(sum(charged_micro) FILTER (WHERE state = 'estimated'), 0)::bigint,
		coalesce(sum(charged_micro) FILTER (WHERE state = 'unresolved'), 0)::bigint, coalesce(sum(held_micro) FILTER (WHERE state = 'unresolved'), 0)::bigint, count(*) FILTER (WHERE state = 'unresolved')
		FROM ledger WHERE team_id = $1 AND period = $2`, team, period).Scan(&c.Reported, &c.Estimated, &c.Unresolved, &c.AtMost, &c.Calls)
	return c, err
}

// Summary is what people want to know about the account of the last days.
type Summary struct {
	Open       int64 `json:"open"`       // calls running now
	Unresolved int64 `json:"unresolved"` // nobody knows if they were billed
	Charged    int64 `json:"unresolved_charged_micro"`
	Exposed    int64 `json:"unresolved_most_micro"` // the most those can have cost
	Estimated  int64 `json:"estimated"`
	Settled    int64 `json:"settled"`
}

func (c *Checker) Summary(ctx context.Context) (s Summary, err error) {
	err = c.Pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE state = 'open'), count(*) FILTER (WHERE state = 'unresolved'), coalesce(sum(charged_micro) FILTER (WHERE state = 'unresolved'), 0)::bigint,
		coalesce(sum(held_micro) FILTER (WHERE state = 'unresolved'), 0)::bigint, count(*) FILTER (WHERE state = 'estimated'), count(*) FILTER (WHERE state = 'settled' AND kind = 'call')
		FROM ledger WHERE opened_at > now() - interval '7 days'`).Scan(&s.Open, &s.Unresolved, &s.Charged, &s.Exposed, &s.Estimated, &s.Settled)
	return s, err
}
