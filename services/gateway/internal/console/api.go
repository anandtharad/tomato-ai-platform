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
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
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
	mux.HandleFunc("POST /dashboard/mcp", c.mcp)
	c.admin(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		_, pass, basic := r.BasicAuth()
		if !basic { // how MCP clients send it
			pass, _ = strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		}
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

func (c *Console) overview(w http.ResponseWriter, r *http.Request) {
	hours, _ := strconv.Atoi(r.URL.Query().Get("hours"))
	if hours < 1 || hours > 14*24 {
		hours = 24
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	res := fine
	if hours >= 24 {
		hours, res = hours/24*24, coarse // so that buckets line up with the stored ones
	}
	step := hours * 60 // seconds: always 60 buckets
	end := time.Now().Unix()/int64(step)*int64(step) + int64(step)
	start := time.Unix(end-int64(hours)*3600, 0)
	out, err := c.summary(ctx, start, step, res)
	if err != nil {
		reply(w, nil, err)
		return
	}
	out["hours"], out["start"], out["step"] = hours, start, step
	teams, _ := out["teams"].([]map[string]any)
	names := make([]string, len(teams))
	for i, t := range teams {
		names[i], _ = t["team"].(string)
	}
	known, err := c.rows(ctx, "SELECT slug, id::text AS team_id, budget_micro FROM teams WHERE slug = ANY($1)", names)
	if err != nil {
		reply(w, nil, err)
		return
	}
	for _, k := range known {
		if i := slices.Index(names, k["slug"].(string)); i >= 0 {
			teams[i]["team_id"], teams[i]["budget_micro"] = k["team_id"], k["budget_micro"]
		}
	}
	lim := &limits.Limiter{Redis: c.Redis, Now: time.Now}
	for _, t := range teams {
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
 prompt_tokens, completion_tokens, (cost_micro / 1e6)::float8 AS cost, latency_ms, ttft_ms, overhead_us, fallbacks, chaos, pii, prompt, cache, cache_score::float8 AS cache_score, cache_question, (saved_micro / 1e6)::float8 AS saved, experiment, arm`

func (c *Console) traces(w http.ResponseWriter, r *http.Request) {
	rows, err := c.findTraces(r.Context(), r.URL.Query(), 100)
	for _, t := range rows {
		t["asked"] = lastQuestion(t["input"])
		delete(t, "input")
	}
	reply(w, rows, err)
}

func (c *Console) findTraces(ctx context.Context, q url.Values, limit int) ([]map[string]any, error) {
	return c.rows(ctx, `SELECT `+summary+`, input FROM traces WHERE ($1 = '' OR team = $1) AND ($2 = '' OR provider = $2)
		AND ($3 = '' OR conversation_id = $3) AND ($4 = '' OR request_id = $4 OR conversation_id = $4 OR team = $4)
		AND CASE $5 WHEN 'failed' THEN status >= 500 OR partial WHEN 'refused' THEN status BETWEEN 400 AND 498 WHEN 'fallback' THEN fallbacks > 0
			WHEN 'pii' THEN pii <> '{}' WHEN 'cache' THEN cache IN ('exact','similar','shared') WHEN 'repaired' THEN schema_repaired ELSE true END
		ORDER BY ts DESC LIMIT $6`, q.Get("team"), q.Get("provider"), q.Get("conversation"), q.Get("q"), q.Get("show"), limit)
}

// lastQuestion is what the user last said, cut short for a list.
func lastQuestion(input any) string {
	var msgs []struct {
		Role    string `json:"role"`
		Content any    `json:"content"`
	}
	raw, _ := input.(string)
	if json.Unmarshal([]byte(raw), &msgs) != nil {
		return ""
	}
	for _, m := range slices.Backward(msgs) {
		if text, ok := m.Content.(string); ok && m.Role == "user" {
			r := []rune(strings.Join(strings.Fields(text), " "))
			return string(r[:min(len(r), 160)])
		}
	}
	return ""
}

func (c *Console) trace(w http.ResponseWriter, r *http.Request) {
	t, err := c.oneTrace(r.Context(), r.PathValue("id"))
	reply(w, t, err)
}

func (c *Console) oneTrace(ctx context.Context, id string) (map[string]any, error) {
	rows, err := c.rows(ctx, `SELECT `+summary+`, cached_tokens, usage_estimated, attempts, breaker_skipped, config_version, key_id, input, output,
		extract(epoch FROM stored_at - ts)::float8 AS stored_after FROM traces WHERE request_id = $1`, id)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, pgx.ErrNoRows
	}
	return rows[0], nil
}
