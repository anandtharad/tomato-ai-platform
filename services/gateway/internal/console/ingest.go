// Package console stores traces and serves the dashboard. It never sits in a
// request's path: it reads the queue the gateways write to.
package console

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"tomato/gateway/internal/store"
	"tomato/gateway/internal/trace"
)

//go:embed schema.sql
var schema string

const (
	group     = "store"
	batch     = 500
	keepRows  = "14 days" // whole traces
	keepTexts = "3 days"  // prompts and replies
)

type Console struct {
	Pool      *pgxpool.Pool
	Redis     redis.UniversalClient
	Password  string
	Store     *store.Store
	Gateway   string // where evals send their requests
	AutoCalls int    // model calls a day that evals started by themselves may make
	Webhook   string // where alerts are sent; empty for the dashboard only
	Demo      string // password of the read-only account for judges; empty for none
	Agent     string // address of the refund agent, to link to; empty for none

	books books
}

// New prepares the trace tables. The dashboard shows prompts, so it must have a
// password worth the name.
func New(ctx context.Context, st *store.Store, r redis.UniversalClient, password, gateway string) (*Console, error) {
	if len(password) < 12 {
		return nil, errors.New("CONSOLE_PASSWORD must be at least 12 characters")
	}
	c := &Console{Pool: st.Pool(), Redis: r, Password: password, Store: st, Gateway: gateway, Webhook: os.Getenv("ALERT_WEBHOOK"), AutoCalls: 240, Demo: os.Getenv("DEMO_PASSWORD"), Agent: appAddress(os.Getenv("AGENT_URL"))}
	if c.Demo != "" && (len(c.Demo) < 12 || c.Demo == password) {
		return nil, errors.New("DEMO_PASSWORD must be at least 12 characters, and not CONSOLE_PASSWORD")
	}
	if n, err := strconv.Atoi(os.Getenv("AUTO_EVAL_CALLS_PER_DAY")); err == nil && n >= 0 {
		c.AutoCalls = n
	}
	_, err := c.Pool.Exec(ctx, "BEGIN; SELECT pg_advisory_xact_lock(7062); "+schema+"; COMMIT;")
	if err != nil {
		return nil, err
	}
	if err := c.backfill(ctx); err != nil {
		return nil, err
	}
	return c, c.seed(ctx)
}

// Ingest moves traces from the stream to Postgres until ctx ends. An entry
// leaves the stream only after it is stored, so a crash repeats work rather
// than losing it, and the primary key makes repeats harmless.
func (c *Console) Ingest(ctx context.Context) {
	host, _ := os.Hostname()
	var lastClaim, lastPrune time.Time
	for ctx.Err() == nil {
		err := c.Redis.XGroupCreateMkStream(ctx, trace.Stream, group, "0").Err()
		if err != nil && !strings.Contains(err.Error(), "BUSYGROUP") {
			c.pause(ctx, "trace queue unavailable", err)
			continue
		}
		pending := true // anything read but not stored last time comes first
		for ctx.Err() == nil {
			if time.Since(lastClaim) > 30*time.Second {
				// Adopt entries held by a consumer that died.
				c.Redis.XAutoClaimJustID(ctx, &redis.XAutoClaimArgs{Stream: trace.Stream, Group: group, Consumer: host, MinIdle: time.Minute, Start: "0", Count: batch})
				lastClaim, pending = time.Now(), true
			}
			if time.Since(lastPrune) > time.Hour {
				c.prune(ctx)
				lastPrune = time.Now()
			}
			from := ">"
			if pending {
				from = "0"
			}
			res, err := c.Redis.XReadGroup(ctx, &redis.XReadGroupArgs{Group: group, Consumer: host, Streams: []string{trace.Stream, from}, Count: batch, Block: time.Second}).Result()
			if errors.Is(err, redis.Nil) {
				continue
			}
			if err != nil {
				c.pause(ctx, "trace queue read failed", err)
				break // recreate the group if Redis lost it
			}
			msgs := res[0].Messages
			if len(msgs) == 0 {
				pending = false
				continue
			}
			if err := c.store(ctx, msgs); err != nil {
				c.pause(ctx, "trace store unavailable; entries stay queued", err)
				pending = true
			}
		}
	}
}

// Run does the console's background work until ctx ends.
func (c *Console) Run(ctx context.Context) {
	var wg sync.WaitGroup
	if os.Getenv("AUTO_EVAL_CATCH_UP") != "off" {
		go c.catchUp(ctx)
	}
	wg.Add(4)
	go func() { defer wg.Done(); c.KeepBooks(ctx) }()
	go func() { defer wg.Done(); c.Watch(ctx) }()
	go func() { defer wg.Done(); c.Ingest(ctx) }()
	go func() { defer wg.Done(); c.RunEvals(ctx) }()
	wg.Wait()
}

func (c *Console) pause(ctx context.Context, msg string, err error) {
	if ctx.Err() != nil {
		return
	}
	slog.Warn(msg, "err", err)
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
	}
}

const insert = `INSERT INTO traces (request_id, ts, team_id, team, key_id, conversation_id, policy, requested_model, provider, model, status, error_type,
 stream, tools, partial, prompt_tokens, completion_tokens, cached_tokens, usage_estimated, cost_micro, latency_ms, ttft_ms, overhead_us, fallbacks,
 attempts, breaker_skipped, chaos, config_version, pii, schema_repaired, input, output, prompt, cache, cache_score, cache_question, saved_micro, experiment, arm, settings, ranked, caller, why)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29,$30,$31,$32,$33,$34,$35,$36,$37,$38,$39,$40,$41,$42,$43)
 ON CONFLICT (request_id) DO NOTHING`

func args(r *trace.Record) []any {
	t := func(s string) string { return strings.ReplaceAll(s, "\x00", "") } // Postgres text cannot hold NUL
	attempts, skipped, found := r.Attempts, r.BreakerSkipped, r.PII
	if attempts == nil {
		attempts = []trace.Attempt{}
	}
	if skipped == nil {
		skipped = []string{}
	}
	why := r.Why
	why.Closest = t(why.Closest)
	if found == nil {
		found = map[string]int{}
	}
	return []any{r.RequestID, r.Time, r.TeamID, r.Team, r.KeyID, t(r.ConversationID), r.Policy, t(r.RequestedModel), r.Provider, r.Model, r.Status, r.ErrorType,
		r.Stream, r.Tools, r.Partial, r.PromptTokens, r.CompletionTokens, r.CachedTokens, r.UsageEstimated, r.CostMicroINR, r.LatencyMs, r.TTFTMs, r.OverheadUs, r.Fallbacks,
		attempts, skipped, t(r.Chaos), r.ConfigVersion, found, r.SchemaRepaired, t(r.Input), t(r.Output), r.Prompt, r.Cache, r.CacheScore, t(r.CacheQuestion), r.SavedMicroINR, r.Experiment, r.Arm, t(r.Settings), r.Ranked, r.Caller, why}
}

func (c *Console) store(ctx context.Context, msgs []redis.XMessage) error {
	ids := make([]string, 0, len(msgs))
	recs := make([]*trace.Record, 0, len(msgs))
	for _, m := range msgs {
		ids = append(ids, m.ID)
		raw, _ := m.Values["d"].(string)
		r := &trace.Record{}
		if json.Unmarshal([]byte(raw), r) != nil || r.RequestID == "" {
			slog.Warn("unreadable trace skipped", "id", m.ID)
			continue
		}
		recs = append(recs, r)
	}
	if err := c.insert(ctx, recs); err != nil {
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code[:2] != "22" {
			return err
		}
		// One bad value must not block the queue: store the rest one by one.
		for _, r := range recs {
			if err := c.insert(ctx, []*trace.Record{r}); err != nil {
				if !errors.As(err, &pg) || pg.Code[:2] != "22" {
					return err
				}
				slog.Warn("trace rejected by the store", "request_id", r.RequestID, "err", err)
			}
		}
	}
	_, err := c.Redis.TxPipelined(ctx, func(p redis.Pipeliner) error {
		p.XAck(ctx, trace.Stream, group, ids...)
		p.XDel(ctx, trace.Stream, ids...)
		return nil
	})
	return err
}

func (c *Console) insert(ctx context.Context, recs []*trace.Record) error {
	if len(recs) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return pgx.BeginFunc(ctx, c.Pool, func(tx pgx.Tx) error {
		b := &pgx.Batch{}
		for _, r := range recs {
			b.Queue(insert, args(r)...)
		}
		res := tx.SendBatch(ctx, b)
		stored := make([]*trace.Record, 0, len(recs))
		for _, r := range recs {
			tag, err := res.Exec()
			if err != nil {
				_ = res.Close()
				return err
			}
			if tag.RowsAffected() == 1 { // one seen before is already in the totals
				stored = append(stored, r)
			}
		}
		if err := res.Close(); err != nil {
			return err
		}
		return addTallies(ctx, tx, tallies(stored))
	})
}

func (c *Console) prune(ctx context.Context) {
	for _, q := range []string{
		"DELETE FROM console_sessions WHERE expires_at < now()",
		"DELETE FROM feedback WHERE created_at < now() - interval '" + keepRows + "'",
		"DELETE FROM rollups WHERE bucket < extract(epoch FROM now() - CASE WHEN res = 60 THEN interval '25 hours' ELSE interval '" + keepRows + "' END)",
		"DELETE FROM ledger WHERE opened_at < now() - interval '13 months 1 day'",
		"DELETE FROM traces WHERE ts < now() - interval '" + keepRows + "'",
		"UPDATE traces SET input = '', output = '', settings = '', cache_question = '', why = why - 'closest' WHERE ts < now() - interval '" + keepTexts + "' AND (input <> '' OR output <> '')",
	} {
		if _, err := c.Pool.Exec(ctx, q); err != nil && ctx.Err() == nil {
			slog.Warn("trace clean-up failed", "err", err)
		}
	}
}
