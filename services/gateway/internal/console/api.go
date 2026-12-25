package console

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"tomato/gateway/internal/limits"
	"tomato/gateway/internal/trace"
)

//go:embed web
var web embed.FS

// Handler serves the dashboard under /dashboard/, behind a password.
func (c *Console) Handler() http.Handler {
	files, _ := fs.Sub(web, "web")
	mux := http.NewServeMux()
	mux.Handle("GET /dashboard/", http.StripPrefix("/dashboard/", http.FileServerFS(files)))
	mux.HandleFunc("GET /dashboard/api/overview", c.overview)
	mux.HandleFunc("GET /dashboard/api/traces", c.traces)
	mux.HandleFunc("GET /dashboard/api/traces/{id}", c.trace)
	c.admin(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		_, pass, _ := r.BasicAuth()
		if subtle.ConstantTimeCompare([]byte(pass), []byte(c.Password)) != 1 {
			time.Sleep(300 * time.Millisecond) // slows guessing
			h.Set("WWW-Authenticate", `Basic realm="Tomato dashboard"`)
			http.Error(w, "Password required. Any username works.", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func reply(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if errors.Is(err, pgx.ErrNoRows) {
		w.WriteHeader(http.StatusNotFound)
		v = map[string]string{"error": "No such trace. Traces are kept for " + keepRows + "."}
	} else if err != nil {
		slog.Error("dashboard query", "err", err)
		w.WriteHeader(http.StatusServiceUnavailable)
		v = map[string]string{"error": "The trace store did not answer. Try again in a moment."}
	}
	_ = json.NewEncoder(w).Encode(v)
}

// rows runs a query and returns each row as a JSON object.
func (c *Console) rows(ctx context.Context, q string, a ...any) ([]map[string]any, error) {
	r, err := c.Pool.Query(ctx, q, a...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(r, pgx.RowToMap)
	if out == nil {
		out = []map[string]any{}
	}
	return out, err
}

// A failure is ours or a provider's (5xx, or a stream cut short). Rate limits,
// budgets and policy blocks are the platform working, so they count as refused.
const stats = `count(*)::int AS requests,
 count(*) FILTER (WHERE status >= 500 OR error_type = 'provider_stream_interrupted')::int AS failed,
 count(*) FILTER (WHERE status BETWEEN 400 AND 498)::int AS refused,
 (sum(cost_micro) / 1e6)::float8 AS spend,
 sum(prompt_tokens + completion_tokens)::bigint AS tokens,
 percentile_cont(0.5) WITHIN GROUP (ORDER BY latency_ms) FILTER (WHERE status = 200) AS p50,
 percentile_cont(0.95) WITHIN GROUP (ORDER BY latency_ms) FILTER (WHERE status = 200) AS p95`

func (c *Console) overview(w http.ResponseWriter, r *http.Request) {
	hours, _ := strconv.Atoi(r.URL.Query().Get("hours"))
	if hours < 1 || hours > 14*24 {
		hours = 24
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	out := map[string]any{"hours": hours}
	step := hours * 60 // seconds: always 60 buckets
	end := time.Now().Unix()/int64(step)*int64(step) + int64(step)
	start := time.Unix(end-int64(hours)*3600, 0)
	out["start"], out["step"] = start, step

	for name, q := range map[string]string{
		"totals": `SELECT ` + stats + `, count(*) FILTER (WHERE fallbacks > 0 AND status = 200)::int AS rescued,
			percentile_cont(0.95) WITHIN GROUP (ORDER BY overhead_us) FILTER (WHERE status = 200) / 1000 AS overhead_p95,
			count(*) FILTER (WHERE pii <> '{}')::int AS with_pii, count(*) FILTER (WHERE schema_repaired)::int AS repaired,
			count(*) FILTER (WHERE usage_estimated)::int AS estimated,
			count(*) FILTER (WHERE cache <> '')::int AS cache_asked, count(*) FILTER (WHERE cache = 'exact')::int AS cache_exact, count(*) FILTER (WHERE cache = 'similar')::int AS cache_similar,
			(sum(saved_micro) / 1e6)::float8 AS saved FROM traces WHERE ts >= $1`,
		"series": `SELECT (extract(epoch FROM ts - $1::timestamptz)::int / ` + strconv.Itoa(step) + `) AS bucket, ` + stats + ` FROM traces WHERE ts >= $1 GROUP BY 1 ORDER BY 1`,
		"teams": `SELECT s.*, t.id::text AS team_id, t.budget_micro FROM (SELECT team, ` + stats + ` FROM traces WHERE ts >= $1 GROUP BY team ORDER BY spend DESC, requests DESC LIMIT 40) s
			LEFT JOIN teams t ON t.slug = s.team ORDER BY spend DESC, requests DESC`,
		"models": `SELECT provider, model, ` + stats + `, percentile_cont(0.5) WITHIN GROUP (ORDER BY ttft_ms) FILTER (WHERE status = 200) AS ttft
			FROM traces WHERE ts >= $1 AND provider NOT IN ('', 'cache') GROUP BY 1, 2 ORDER BY requests DESC`,
		"cache_teams": `SELECT team, count(*)::int AS asked, count(*) FILTER (WHERE cache <> 'miss')::int AS hits, (sum(saved_micro) / 1e6)::float8 AS saved
			FROM traces WHERE ts >= $1 AND cache <> '' GROUP BY 1 ORDER BY saved DESC, hits DESC LIMIT 10`,
		"attempts": `SELECT a->>'provider' AS provider, a->>'model' AS model, a->>'outcome' AS outcome, count(*)::int AS n
			FROM traces, jsonb_array_elements(attempts) a WHERE ts >= $1 AND a->>'outcome' NOT IN ('ok', 'chaos') GROUP BY 1, 2, 3 ORDER BY n DESC`,
		"refusals": `SELECT error_type, count(*)::int AS n FROM traces WHERE ts >= $1 AND error_type <> '' GROUP BY 1 ORDER BY n DESC`,
		"pii":      `SELECT key AS kind, sum(value::int)::int AS n FROM traces, jsonb_each_text(pii) WHERE ts >= $1 GROUP BY 1 ORDER BY n DESC`,
	} {
		rows, err := c.rows(ctx, q, start)
		if err != nil {
			reply(w, nil, err)
			return
		}
		out[name] = rows
	}
	lim := &limits.Limiter{Redis: c.Redis, Now: time.Now}
	for _, t := range out["teams"].([]map[string]any) {
		// The budget itself lives in Redis; traces are only a record of it.
		if id, ok := t["team_id"].(string); ok {
			if u, err := lim.Usage(ctx, id); err == nil {
				t["month_spend"] = float64(u.SpentMicro) / 1e6
			}
		}
	}
	out["health"] = c.health(ctx)
	out["queue"] = c.queue(ctx)
	reply(w, out, nil)
}

// health merges what each gateway last reported about its breakers.
func (c *Console) health(ctx context.Context) []trace.Health {
	var out []trace.Health
	iter := c.Redis.Scan(ctx, 0, trace.HealthPrefix+"*", 100).Iterator()
	for iter.Next(ctx) {
		var h trace.Health
		if raw, err := c.Redis.Get(ctx, iter.Val()).Bytes(); err == nil && json.Unmarshal(raw, &h) == nil {
			out = append(out, h)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Gateway < out[j].Gateway })
	return out
}

// queue reports how many traces are waiting and how long the oldest has waited.
func (c *Console) queue(ctx context.Context) map[string]any {
	n, err := c.Redis.XLen(ctx, trace.Stream).Result()
	if err != nil {
		return map[string]any{"waiting": nil}
	}
	var age float64
	if first, err := c.Redis.XRangeN(ctx, trace.Stream, "-", "+", 1).Result(); err == nil && len(first) == 1 {
		if ms, err := strconv.ParseInt(first[0].ID[:max(0, len(first[0].ID)-2)], 10, 64); err == nil {
			age = max(0, time.Since(time.UnixMilli(ms)).Seconds())
		}
	}
	return map[string]any{"waiting": n, "oldest_seconds": age}
}

const summary = `request_id, ts, team, conversation_id, policy, requested_model, provider, model, status, error_type, stream, tools, partial, schema_repaired,
 prompt_tokens, completion_tokens, (cost_micro / 1e6)::float8 AS cost, latency_ms, ttft_ms, overhead_us, fallbacks, chaos, pii, prompt, cache, cache_score::float8 AS cache_score, cache_question, (saved_micro / 1e6)::float8 AS saved`

func (c *Console) traces(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rows, err := c.rows(r.Context(), `SELECT `+summary+` FROM traces WHERE ($1 = '' OR team = $1) AND ($2 = '' OR provider = $2)
		AND ($3 = '' OR conversation_id = $3) AND ($4 = '' OR request_id = $4 OR conversation_id = $4 OR team = $4)
		AND CASE $5 WHEN 'failed' THEN status >= 500 OR partial WHEN 'refused' THEN status BETWEEN 400 AND 498 WHEN 'fallback' THEN fallbacks > 0
			WHEN 'pii' THEN pii <> '{}' WHEN 'cache' THEN cache IN ('exact','similar') WHEN 'repaired' THEN schema_repaired ELSE true END
		ORDER BY ts DESC LIMIT 100`, q.Get("team"), q.Get("provider"), q.Get("conversation"), q.Get("q"), q.Get("show"))
	reply(w, rows, err)
}

func (c *Console) trace(w http.ResponseWriter, r *http.Request) {
	rows, err := c.rows(r.Context(), `SELECT `+summary+`, cached_tokens, usage_estimated, attempts, breaker_skipped, config_version, key_id, input, output,
		extract(epoch FROM stored_at - ts)::float8 AS stored_after FROM traces WHERE request_id = $1`, r.PathValue("id"))
	if err == nil && len(rows) == 0 {
		err = pgx.ErrNoRows
	}
	if err != nil {
		reply(w, nil, err)
		return
	}
	reply(w, rows[0], nil)
}
