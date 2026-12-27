// Package ledger keeps the account of what was spent, in Postgres. A call to a provider
// is written down before it is made, so whatever crashes afterwards, it is known.
// docs/design/ledger.md says why it is built this way.
package ledger

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// What a row can say. All but Open and Unresolved are final.
const (
	Open       = "open"
	Settled    = "settled"    // the provider said what it used
	Estimated  = "estimated"  // it answered without saying, so the text was counted
	Released   = "released"   // it refused before doing any work, or was never called
	Unresolved = "unresolved" // nobody knows whether it was billed
)

// What a row is about.
const (
	Call    = "call"
	Cached  = "cached"  // an answer that cost nothing; its tokens still count
	opening = "opening" // a balance from before the ledger
)

// Platform is the team_id of what the platform's day already held before the ledger.
const Platform = "platform"

// Row is one line of the account. State, ChargedMicro, Tokens and Why are for closing it.
type Row struct {
	ID, RequestID, TeamID, Period, Day, Kind, Provider, Model string
	HeldMicro, HeldTokens                                     int64
	At                                                        time.Time

	State                string
	ChargedMicro, Tokens int64
	Why                  string
}

const (
	writers  = 2
	maxBatch = 500
	writeFor = 3 * time.Second
	// While the database is away, requests are told at once instead of each waiting.
	awayFor = time.Second
)

// ErrAway: the row is not in the database, so the call must not be made.
var ErrAway = errors.New("the ledger cannot be written")

// Book writes rows. Rows that wait at the same moment share one commit, so its cost is
// shared too; nothing waits for company.
type Book struct {
	pool *pgxpool.Pool

	mu      sync.Mutex
	opens   []*waiting
	closes  []Row
	wake    chan struct{}
	done    sync.WaitGroup
	ending  chan struct{}
	pending atomic.Int64 // rows not closed in the database yet
	failed  atomic.Int64 // when the last write failed, in Unix nanoseconds; 0 once one works
}

type waiting struct {
	row  Row
	done chan error
}

func New(pool *pgxpool.Pool) *Book {
	b := &Book{pool: pool, wake: make(chan struct{}, writers), ending: make(chan struct{})}
	b.done.Add(writers)
	for range writers {
		go b.write()
	}
	return b
}

func (b *Book) nudge() {
	select {
	case b.wake <- struct{}{}:
	default: // the writers have enough to do, and look again when they are done
	}
}

// Open returns once the row is safely stored. If it returns an error the call must not
// be made, and the row must still be closed: it may have been stored all the same.
func (b *Book) Open(ctx context.Context, r Row) error {
	if at := b.failed.Load(); at != 0 && time.Since(time.Unix(0, at)) < awayFor {
		return ErrAway
	}
	w := &waiting{r, make(chan error, 1)}
	b.mu.Lock()
	b.opens = append(b.opens, w)
	b.mu.Unlock()
	b.nudge()
	select {
	case err := <-w.done:
		if err != nil {
			return errors.Join(ErrAway, err)
		}
		return nil
	case <-ctx.Done():
		return errors.Join(ErrAway, ctx.Err())
	}
}

// Close says how a call ended. It does not wait, and is repeated until it is stored. The
// whole row is sent again, so it does not matter whether it was ever opened.
func (b *Book) Close(r Row) {
	b.pending.Add(1)
	b.mu.Lock()
	b.closes = append(b.closes, r)
	b.mu.Unlock()
	b.nudge()
}

// Pending is how many calls have ended without that being stored.
func (b *Book) Pending() int64 { return b.pending.Load() }

// Drain waits until everything is stored, or ctx ends. No Open or Close may follow it.
func (b *Book) Drain(ctx context.Context) {
	for b.pending.Load() > 0 && ctx.Err() == nil {
		time.Sleep(20 * time.Millisecond)
	}
	if n := b.pending.Load(); n > 0 {
		slog.Error("calls left open in the ledger; they will be found and charged at their estimate", "count", n)
	}
	close(b.ending)
	b.done.Wait()
}

func (b *Book) write() {
	defer b.done.Done()
	for wait := 100 * time.Millisecond; ; {
		b.mu.Lock()
		n, m := min(len(b.opens), maxBatch), min(len(b.closes), maxBatch)
		opens, closes := b.opens[:n:n], b.closes[:m:m]
		b.opens, b.closes = b.opens[n:], b.closes[m:]
		more := len(b.opens)+len(b.closes) > 0
		b.mu.Unlock()
		if more {
			b.nudge() // for the other writer
		}
		if n+m == 0 {
			select {
			case <-b.wake:
				continue
			case <-b.ending:
				return
			}
		}
		err := b.store(opens, closes)
		for _, w := range opens {
			w.done <- err
		}
		if err == nil {
			b.failed.Store(0)
			b.pending.Add(-int64(m))
			wait = 100 * time.Millisecond
			continue
		}
		b.failed.Store(time.Now().UnixNano())
		slog.Error("ledger not written", "opened", n, "closed", m, "err", err)
		if m > 0 {
			b.mu.Lock()
			b.closes = append(closes, b.closes...)
			b.mu.Unlock()
		}
		select {
		case <-time.After(wait):
		case <-b.ending:
			return
		}
		wait = min(2*wait, 5*time.Second)
	}
}

const (
	insert = `INSERT INTO ledger (id, request_id, team_id, period, day, kind, provider, model, held_micro, held_tokens, opened_at, state, charged_micro, tokens, why, closed_at)
		SELECT id, request, team, period, day, kind, provider, model, held, held_tokens, at, state, charged, tokens, why, CASE WHEN state <> 'open' THEN now() END
		FROM unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[], $8::text[], $9::bigint[], $10::bigint[], $11::timestamptz[], $12::text[], $13::bigint[], $14::bigint[], $15::text[])
			AS x(id, request, team, period, day, kind, provider, model, held, held_tokens, at, state, charged, tokens, why) ON CONFLICT (id) DO `
	// A row that is closed already stays as it is: whoever asks again gets the same account.
	closing = `UPDATE SET state = excluded.state, charged_micro = excluded.charged_micro, tokens = excluded.tokens, why = excluded.why, closed_at = now()
		WHERE ledger.state = 'open' OR ledger.state = 'unresolved' AND excluded.state <> 'unresolved'`
)

func (b *Book) store(opens []*waiting, closes []Row) error {
	ctx, cancel := context.WithTimeout(context.Background(), writeFor)
	defer cancel()
	batch := &pgx.Batch{}
	if len(opens) > 0 {
		rows := make([]Row, len(opens))
		for i, w := range opens {
			rows[i] = w.row
			rows[i].State = Open
		}
		batch.Queue(insert+"NOTHING", columns(rows)...)
	}
	if len(closes) > 0 {
		// One statement may touch a row once, and the last word on it counts.
		last := make(map[string]int, len(closes))
		for i, r := range closes {
			last[r.ID] = i
		}
		rows := make([]Row, 0, len(last))
		for i, r := range closes {
			if last[r.ID] == i {
				rows = append(rows, r)
			}
		}
		batch.Queue(insert+closing, columns(rows)...)
	}
	return b.pool.SendBatch(ctx, batch).Close() // one transaction, so one commit
}

func columns(rows []Row) []any {
	n := len(rows)
	text := func(get func(*Row) string) []string {
		out := make([]string, n)
		for i := range rows {
			out[i] = get(&rows[i])
		}
		return out
	}
	number := func(get func(*Row) int64) []int64 {
		out := make([]int64, n)
		for i := range rows {
			out[i] = max(0, get(&rows[i]))
		}
		return out
	}
	at := make([]time.Time, n)
	for i := range rows {
		at[i] = rows[i].At
	}
	return []any{text(func(r *Row) string { return r.ID }), text(func(r *Row) string { return r.RequestID }), text(func(r *Row) string { return r.TeamID }),
		text(func(r *Row) string { return r.Period }), text(func(r *Row) string { return r.Day }), text(func(r *Row) string { return r.Kind }),
		text(func(r *Row) string { return r.Provider }), text(func(r *Row) string { return r.Model }),
		number(func(r *Row) int64 { return r.HeldMicro }), number(func(r *Row) int64 { return r.HeldTokens }), at,
		text(func(r *Row) string { return r.State }), number(func(r *Row) int64 { return r.ChargedMicro }), number(func(r *Row) int64 { return r.Tokens }), text(func(r *Row) string { return r.Why })}
}
