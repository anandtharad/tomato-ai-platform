package console

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Every finished eval leaves a score for each model on each prompt version it tried.
// The gateways read them, and try the models that do a prompt well first.

const (
	autoModels = 2                   // tested by themselves on each new version; people can test the rest
	reuseFor   = 14 * 24 * time.Hour // how long an answer from the live version is not asked for again
)

// keepScores stores what a run found. A later run replaces an earlier one.
func (c *Console) keepScores(ctx context.Context, run string) error {
	_, err := c.Pool.Exec(ctx, `INSERT INTO prompt_scores (slug, version, model, cases, correct, bad_json, no_answer, p50_ms, p95_ms, cost_micro, dataset, revision, run_id, measured_at)
		SELECT e.slug, x.version, x.model, count(*) FILTER (WHERE x.error = ''), count(*) FILTER (WHERE x.error = '' AND x.correct), count(*) FILTER (WHERE x.output = $2), count(*) FILTER (WHERE x.error <> ''),
			coalesce(percentile_disc(0.5) WITHIN GROUP (ORDER BY x.latency_ms) FILTER (WHERE x.error = ''), 0), coalesce(percentile_disc(0.95) WITHIN GROUP (ORDER BY x.latency_ms) FILTER (WHERE x.error = ''), 0),
			coalesce(sum(x.cost_micro) FILTER (WHERE x.error = ''), 0), e.dataset, e.revision, e.id, now()
		FROM eval_runs e JOIN eval_results x ON x.run_id = e.id WHERE e.id = $1 AND e.status = 'done' GROUP BY e.id, x.version, x.model
		ON CONFLICT (slug, version, model) DO UPDATE SET cases = excluded.cases, correct = excluded.correct, bad_json = excluded.bad_json, no_answer = excluded.no_answer, p50_ms = excluded.p50_ms, p95_ms = excluded.p95_ms,
			cost_micro = excluded.cost_micro, dataset = excluded.dataset, revision = excluded.revision, run_id = excluded.run_id, measured_at = excluded.measured_at`, run, badJSON)
	return err
}

// served lists the models some gateway can use now, in the catalogue's order.
func (c *Console) served(ctx context.Context) (models []string, provider map[string]string) {
	provider = map[string]string{}
	for _, g := range c.health(ctx) {
		for _, m := range g.Models {
			if provider[m.Model] == "" {
				provider[m.Model] = m.Provider
				models = append(models, m.Model)
			}
		}
	}
	return models, provider
}

func (c *Console) scores(ctx context.Context, slug string) (any, error) {
	rows, err := c.rows(ctx, `SELECT version, model, cases, correct, bad_json, no_answer, p50_ms, p95_ms, (cost_micro / 1e6)::float8 AS cost, dataset, revision, run_id::text, measured_at,
		measured_at < now() - interval '30 days' AS old FROM prompt_scores WHERE slug = $1 ORDER BY version DESC, correct::float8 / greatest(cases, 1) DESC, cost_micro::float8 / greatest(correct, 1)`, slug)
	if err != nil {
		return nil, err
	}
	var dataset *string
	if err := c.Pool.QueryRow(ctx, "SELECT dataset FROM prompt_tests WHERE slug = $1", slug).Scan(&dataset); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	models, _ := c.served(ctx)
	return map[string]any{"rows": rows, "dataset": dataset, "served": models}, nil
}

// setTests chooses the cases every new version is tested on, or none.
func (c *Console) setTests(ctx context.Context, r *http.Request) (any, error) {
	var in struct {
		Dataset string `json:"dataset"`
	}
	if err := body(r, &in); err != nil {
		return nil, err
	}
	slug := r.PathValue("slug")
	if in.Dataset == "" {
		_, err := c.Pool.Exec(ctx, "INSERT INTO prompt_tests (slug, dataset) SELECT $1, '' WHERE EXISTS (SELECT 1 FROM prompt_versions WHERE slug = $1) ON CONFLICT (slug) DO UPDATE SET dataset = ''", slug)
		return map[string]bool{"ok": true}, err
	}
	tag, err := c.Pool.Exec(ctx, `INSERT INTO prompt_tests (slug, dataset) SELECT $1, name FROM datasets WHERE name = $2 AND EXISTS (SELECT 1 FROM prompt_versions WHERE slug = $1)
		ON CONFLICT (slug) DO UPDATE SET dataset = excluded.dataset`, slug, in.Dataset)
	if err == nil && tag.RowsAffected() == 0 {
		err = problem("There is no prompt or dataset with that name.")
	}
	return map[string]bool{"ok": true}, err
}

// scoreAll tests the live version on every model in use.
func (c *Console) scoreAll(ctx context.Context, r *http.Request) (any, error) {
	slug := r.PathValue("slug")
	var live int
	var dataset string
	err := c.Pool.QueryRow(ctx, "SELECT l.version, t.dataset FROM prompt_labels l JOIN prompt_tests t ON t.slug = l.slug WHERE l.slug = $1 AND l.label = 'production' AND t.dataset <> ''", slug).Scan(&live, &dataset)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, problem("Choose the test cases for this prompt first.")
	}
	if err != nil {
		return nil, err
	}
	models, _ := c.served(ctx)
	if len(models) == 0 {
		return nil, problem("No gateway is reporting which models it can use.")
	}
	id, err := c.queueRun(ctx, newRun{Slug: slug, Versions: []int{live}, Models: models[:min(len(models), maxModels)], Dataset: dataset}, false)
	return map[string]string{"id": id}, err
}

// autoTest tests a new version against the live one, on the models most likely to
// serve it. It stays within a number of calls a day, because each one uses up quota
// that real requests need too. If it does not run, it says why.
func (c *Console) autoTest(ctx context.Context, slug string, version int) (run, why string) {
	var live, size, today int
	var dataset string
	err := c.Pool.QueryRow(ctx, `SELECT t.dataset, jsonb_array_length(d.items), coalesce((SELECT version FROM prompt_labels WHERE slug = $1 AND label = 'production'), 0),
		(SELECT coalesce(sum(planned_calls), 0)::int FROM eval_runs WHERE automatic AND created_at > now() - interval '24 hours')
		FROM prompt_tests t JOIN datasets d ON d.name = t.dataset WHERE t.slug = $1`, slug).Scan(&dataset, &size, &live, &today)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "No test cases are chosen for this prompt."
	}
	if err != nil {
		slog.Error("automatic eval not started", "prompt", slug, "err", err)
		return "", "The test could not be started."
	}
	// The live version's answers are asked for only where there are none.
	twice := live != 0 && live != version
	models, calls, err := c.likely(ctx, slug, dataset, live, size, twice)
	if err != nil {
		slog.Error("automatic eval not started", "prompt", slug, "err", err)
		return "", "The test could not be started."
	}
	if len(models) == 0 {
		return "", "No model is free to test it on today. Start one by hand if you need it now."
	}
	if today+calls > c.AutoCalls {
		return "", fmt.Sprintf("Automatic tests have used today's %d calls. Start one by hand if you need it now.", c.AutoCalls)
	}
	versions := []int{live, version}
	if live == 0 || live == version {
		versions = []int{version}
	}
	id, err := c.queueRun(ctx, newRun{Slug: slug, Versions: versions, Models: models, Dataset: dataset}, true)
	if err != nil {
		var p problem
		if errors.As(err, &p) {
			return "", string(p)
		}
		slog.Error("automatic eval not started", "prompt", slug, "err", err)
		return "", "The test could not be started."
	}
	if _, err := c.Pool.Exec(ctx, "UPDATE eval_runs SET planned_calls = $2 WHERE id = $1", id, calls); err != nil {
		slog.Error("automatic eval not counted", "run", id, "err", err)
	}
	return id, ""
}

// catchUp tests, once, the newest version of each prompt that has cases but was never
// tried: one saved before it had them, or that came with the platform.
func (c *Console) catchUp(ctx context.Context) {
	for wait := 45 * time.Second; ; wait = time.Hour { // gateways first have to say which models they serve
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
			c.testUntested(ctx)
		}
	}
}

func (c *Console) testUntested(ctx context.Context) {
	rows, err := c.rows(ctx, `SELECT v.slug, max(v.version) AS newest FROM prompt_versions v JOIN prompt_tests t ON t.slug = v.slug AND t.dataset <> ''
		GROUP BY v.slug HAVING NOT EXISTS (SELECT 1 FROM eval_runs e WHERE e.slug = v.slug AND max(v.version) = ANY(e.versions)) ORDER BY max(v.version) = 1, v.slug`)
	if err != nil {
		slog.Warn("untested prompts not looked for", "err", err)
		return
	}
	for _, r := range rows {
		slug, _ := r["slug"].(string)
		newest, _ := r["newest"].(int32)
		run, why := c.autoTest(ctx, slug, int(newest))
		slog.Info("untested prompt version", "prompt", slug, "version", newest, "run", run, "not_tested", why)
	}
}

// likely picks models of different providers: those that did the live version best,
// then those that answer it most.
func (c *Console) likely(ctx context.Context, slug, dataset string, live, size int, twice bool) (out []string, calls int, err error) {
	served, provider := c.served(ctx)
	spent := map[string]int{} // by such tests, in the last day
	busy, err := c.rows(ctx, "SELECT unnest(models) AS model, sum(planned_calls / cardinality(models))::int AS calls FROM eval_runs WHERE automatic AND created_at > now() - interval '24 hours' GROUP BY 1")
	if err != nil {
		return nil, 0, err
	}
	for _, b := range busy {
		m, _ := b["model"].(string)
		n, _ := b["calls"].(int32)
		spent[m] = int(n)
	}
	have, err := c.rows(ctx, `SELECT s.model FROM prompt_scores s JOIN datasets d ON d.name = s.dataset AND d.revision = s.revision
		WHERE s.slug = $1 AND s.version = $2 AND s.dataset = $3 AND s.no_answer = 0 AND s.measured_at > now() - $4::interval`, slug, live, dataset, reuseFor)
	if err != nil {
		return nil, 0, err
	}
	known := map[string]bool{}
	for _, h := range have {
		m, _ := h["model"].(string)
		known[m] = true
	}
	most := c.AutoCalls / 4 // for one model in a day: free tiers allow about 100, and real requests need some
	rows, err := c.Pool.Query(ctx, `SELECT model FROM (
		SELECT model, 1 AS o, correct::float8 / cases AS a, -cost_micro::float8 / greatest(correct, 1) AS b FROM prompt_scores WHERE slug = $1 AND version = $2 AND cases > 0
		UNION ALL SELECT model, 2, count(*)::float8, 0 FROM traces WHERE prompt LIKE $1 || '@%' AND status = 200 AND provider NOT IN ('', 'cache') AND ts > now() - interval '7 days' GROUP BY model) x ORDER BY o, a DESC, b DESC`, slug, live)
	if err != nil {
		return nil, 0, err
	}
	order, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, 0, err
	}
	used := map[string]bool{}
	for _, m := range append(order, served...) {
		need := size
		if twice && !known[m] {
			need *= 2
		}
		if p := provider[m]; p != "" && !used[p] && len(out) < autoModels && spent[m]+need <= most {
			out, used[p] = append(out, m), true
			calls += need
		}
	}
	return out, calls, nil
}

// reuse copies recent answers of the live version to the same cases, so an automatic
// run only asks for the new version's. They must come from the same cases and rules.
func (c *Console) reuse(ctx context.Context, r *run) (int64, error) {
	var tag pgconn.CommandTag
	tag, err := c.Pool.Exec(ctx, `INSERT INTO eval_results (run_id, item, version, model, correct, score, output, error, latency_ms, cost_micro, request_id)
		SELECT DISTINCT ON (x.item, x.version, x.model) e.id, x.item, x.version, x.model, x.correct, x.score, x.output, x.error, x.latency_ms, x.cost_micro, x.request_id
		FROM eval_runs e JOIN eval_runs o ON o.slug = e.slug AND o.dataset = e.dataset AND o.revision = e.revision AND o.scoring = e.scoring AND o.items = e.items AND o.id <> e.id AND o.status = 'done' AND o.created_at > now() - $2::interval
		JOIN eval_results x ON x.run_id = o.id AND x.version = e.versions[1] AND x.model = ANY(e.models) AND x.error = ''
		WHERE e.id = $1 AND e.automatic AND cardinality(e.versions) > 1 ORDER BY x.item, x.version, x.model, o.created_at DESC ON CONFLICT DO NOTHING`, r.ID, reuseFor)
	return tag.RowsAffected(), err
}
