package console

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"reflect"

	"github.com/jackc/pgx/v5/pgconn"

	"tomato/gateway/internal/stats"
)

func (c *Console) experimentRoutes(handle func(string, func(context.Context, *http.Request) (any, error))) {
	handle("GET /dashboard/api/experiments", func(ctx context.Context, _ *http.Request) (any, error) {
		return c.rows(ctx, `SELECT e.name, e.kind, t.slug AS team, e.model, e.percent, e.started_at, e.stopped_at,
			(SELECT count(*)::int FROM traces x WHERE x.experiment = e.name AND x.arm = CASE e.kind WHEN 'ab' THEN 'b' ELSE 'shadow' END) AS tried
			FROM experiments e LEFT JOIN teams t ON t.id = e.team_id ORDER BY e.stopped_at IS NOT NULL, e.started_at DESC LIMIT 50`)
	})
	handle("POST /dashboard/api/experiments", c.startExperiment)
	handle("GET /dashboard/api/experiments/{name}", c.getExperiment)
	handle("POST /dashboard/api/experiments/{name}/stop", func(ctx context.Context, r *http.Request) (any, error) {
		_, err := c.Pool.Exec(ctx, "UPDATE experiments SET stopped_at = now() WHERE name = $1 AND stopped_at IS NULL", r.PathValue("name"))
		return map[string]bool{"ok": true}, err
	})
}

func (c *Console) startExperiment(ctx context.Context, r *http.Request) (any, error) {
	var in struct {
		Name    string `json:"name"`
		Kind    string `json:"kind"`
		Team    string `json:"team"` // empty for every team
		Model   string `json:"model"`
		Percent int    `json:"percent"`
		Matters int    `json:"matters"` // points of quality; 5 if left out
	}
	if err := body(r, &in); err != nil {
		return nil, err
	}
	if in.Matters == 0 {
		in.Matters = 5
	}
	served := false
	for _, g := range c.health(ctx) {
		for _, m := range g.Models {
			served = served || m.Model == in.Model
		}
	}
	switch {
	case !name.MatchString(in.Name):
		return nil, problem("Names use lower-case letters, digits, dashes and underscores.")
	case in.Kind != "shadow" && in.Kind != "ab":
		return nil, problem("Choose shadow or ab.")
	case in.Percent < 1 || in.Percent > 100:
		return nil, problem("The share of requests must be between 1% and 100%.")
	case in.Matters < 1 || in.Matters > 50:
		return nil, problem("The smallest difference that matters must be between 1 and 50 points.")
	case !served:
		return nil, problem("No gateway serves that model.")
	}
	var team *string
	if in.Team != "" {
		var id string
		if err := c.Pool.QueryRow(ctx, "SELECT id::text FROM teams WHERE slug = $1", in.Team).Scan(&id); err != nil {
			return nil, problem("There is no team with that name.")
		}
		team = &id
	}
	var busy bool
	if err := c.Pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM experiments WHERE kind = $1 AND team_id IS NOT DISTINCT FROM $2::uuid AND stopped_at IS NULL)", in.Kind, team).Scan(&busy); err != nil {
		return nil, err
	}
	if busy {
		return nil, problem("One of that kind is already running there. Stop it first, or its results would be mixed up with this one's.")
	}
	_, err := c.Pool.Exec(ctx, "INSERT INTO experiments (name, kind, team_id, model, percent, matters) VALUES ($1,$2,$3::uuid,$4,$5,$6::int / 100.0)", in.Name, in.Kind, team, in.Model, in.Percent, in.Matters)
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.ConstraintName == "experiments_running" { // someone was a moment quicker
		return nil, problem("One of that kind is already running there. Stop it first, or its results would be mixed up with this one's.")
	}
	if errors.As(err, &pg) && pg.Code == "23505" {
		return nil, problem("That name has been used. Pick another, so old results stay separate.")
	}
	out := map[string]any{"name": in.Name}
	if in.Kind == "ab" && in.Percent < 100 { // if about four callers in five are content
		out["callers_needed"] = stats.Needed(0.8, float64(in.Percent)/100, float64(in.Matters)/100)
	}
	return out, err
}

// Answers from the cache say nothing about a model, so they are left out of time
// and cost, and counted on their own.
const armStats = `count(*)::int AS requests, count(*) FILTER (WHERE t.provider = 'cache')::int AS cached,
	count(*) FILTER (WHERE t.status >= 500 OR t.partial)::int AS failed, count(*) FILTER (WHERE t.fallbacks > 0)::int AS rescued,
	percentile_cont(0.5) WITHIN GROUP (ORDER BY t.latency_ms) FILTER (WHERE t.status = 200 AND t.provider <> 'cache') AS p50,
	percentile_cont(0.95) WITHIN GROUP (ORDER BY t.latency_ms) FILTER (WHERE t.status = 200 AND t.provider <> 'cache') AS p95,
	percentile_cont(0.5) WITHIN GROUP (ORDER BY t.ttft_ms) FILTER (WHERE t.status = 200 AND t.provider <> 'cache') AS ttft,
	(avg(t.cost_micro) FILTER (WHERE t.provider <> 'cache') / 1e3)::float8 AS cost_per_1000,
	count(f.score)::int AS scores, avg(f.score)::float8 AS score`

func (c *Console) getExperiment(ctx context.Context, r *http.Request) (any, error) {
	rows, err := c.rows(ctx, `SELECT e.name, e.kind, t.slug AS team, e.model, e.percent, e.matters, e.started_at, e.stopped_at FROM experiments e LEFT JOIN teams t ON t.id = e.team_id WHERE e.name = $1`, r.PathValue("name"))
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, problem("There is no such experiment.")
	}
	e := rows[0]
	if e["kind"] == "ab" {
		arms, err := c.rows(ctx, "SELECT t.arm, "+armStats+` FROM traces t LEFT JOIN feedback f ON f.request_id = t.request_id AND f.team_id = t.team_id
			WHERE t.experiment = $1 AND t.arm IN ('a','b') GROUP BY t.arm ORDER BY t.arm`, e["name"])
		if err != nil {
			return nil, err
		}
		e["arms"] = arms
		if len(arms) == 2 {
			if e["quality"], err = c.quality(ctx, e["name"], e["percent"], e["matters"]); err != nil {
				return nil, err
			}
		}
		return e, nil
	}
	// A shadow row carries the id of the request it copied.
	const pairs = ` FROM traces s JOIN traces t ON t.request_id = s.conversation_id LEFT JOIN feedback f ON false WHERE s.experiment = $1 AND s.arm = 'shadow'`
	usual, err := c.rows(ctx, "SELECT 'a' AS arm, "+armStats+pairs, e["name"])
	if err != nil {
		return nil, err
	}
	shadow, err := c.rows(ctx, "SELECT 'shadow' AS arm, "+armStats+" FROM traces t LEFT JOIN feedback f ON false WHERE t.experiment = $1 AND t.arm = 'shadow'", e["name"])
	if err != nil {
		return nil, err
	}
	e["arms"] = append(usual, shadow...)
	seen, err := c.rows(ctx, `SELECT t.request_id, s.request_id AS shadow_id, t.model, t.input, t.output, s.output AS shadow_output, s.status AS shadow_status, t.latency_ms, s.latency_ms AS shadow_ms,
		(t.cost_micro / 1e6)::float8 AS cost, (s.cost_micro / 1e6)::float8 AS shadow_cost`+pairs+" ORDER BY s.ts DESC LIMIT 200", e["name"])
	if err != nil {
		return nil, err
	}
	same, comparable := 0, 0
	for _, p := range seen {
		a, _ := p["output"].(string)
		b, _ := p["shadow_output"].(string)
		if p["shadow_status"] != int32(200) || a == "" || b == "" {
			continue
		}
		comparable++
		if p["same"] = sameAnswer(a, b); p["same"] == true {
			same++
		}
	}
	e["same"], e["comparable"], e["pairs"] = same, comparable, seen[:min(len(seen), 25)]
	return e, nil
}

// sameAnswer is strict: equal text, or JSON with equal values.
func sameAnswer(a, b string) bool {
	if a == b {
		return true
	}
	var x, y any
	return json.Unmarshal([]byte(a), &x) == nil && json.Unmarshal([]byte(b), &y) == nil && reflect.DeepEqual(x, y)
}

// quality compares what callers said about the two arms. The answer may be read at any
// time and as often as anyone likes; see package stats.
func (c *Console) quality(ctx context.Context, name, share, matters any) (any, error) {
	const who = "coalesce(nullif(t.caller, ''), nullif(t.conversation_id, ''), t.request_id)"
	var part, least float64
	switch p := share.(type) {
	case int32:
		part = float64(p) / 100
	}
	switch m := matters.(type) {
	case float32:
		least = math.Round(float64(m)*1000) / 1000
	}
	var callers [2]int
	if err := c.Pool.QueryRow(ctx, "SELECT count(DISTINCT "+who+") FILTER (WHERE arm = 'a')::int, count(DISTINCT "+who+") FILTER (WHERE arm = 'b')::int FROM traces t WHERE experiment = $1", name).Scan(&callers[0], &callers[1]); err != nil {
		return nil, err
	}
	rows, err := c.Pool.Query(ctx, `SELECT arm, count(*)::float8, sum(n)::float8, sum(s)::float8, sum(s * s)::float8, sum(s * n)::float8, sum(n * n)::float8 FROM (
			SELECT t.arm, `+who+` AS who, count(*)::float8 AS n, sum(f.score)::float8 AS s FROM traces t JOIN feedback f ON f.request_id = t.request_id AND f.team_id = t.team_id
			WHERE t.experiment = $1 AND t.arm IN ('a','b') GROUP BY 1, 2) x GROUP BY arm`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	arms := map[string]stats.Arm{}
	for rows.Next() {
		var arm string
		var a stats.Arm
		if err := rows.Scan(&arm, &a.Callers, &a.N, &a.S, &a.SS, &a.SN, &a.NN); err != nil {
			return nil, err
		}
		arms[arm] = a
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if stats.SplitBroken(callers[0], callers[1], part) {
		return map[string]any{"verdict": stats.Uneven, "callers": callers}, nil
	}
	r := stats.Compare(arms["a"], arms["b"], part, least)
	if r.Verdict == stats.TooFew {
		return map[string]any{"needed": stats.Few}, nil
	}
	return r, nil
}
