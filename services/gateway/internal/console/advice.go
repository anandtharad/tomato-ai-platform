package console

import (
	"context"
	"time"

	"tomato/gateway/internal/advise"
	"tomato/gateway/internal/store"
)

const tooOld = 30 * 24 * time.Hour // as for the router: providers change their models

// advice says where a prompt's live version should go. It changes nothing: the gateway
// keeps to its own rule. Three kinds of evidence are shown, and never mixed:
//
//	tests    every model on the same cases, marked by the same rules. Only these decide.
//	callers  what people who chose to send a score said. They are not a fair sample of
//	         those who asked, so this can raise a doubt and not settle one.
//	use      which models really answered, and what each call cost.
func (c *Console) advice(ctx context.Context, slug string) (any, error) {
	var version int
	if err := c.Pool.QueryRow(ctx, "SELECT coalesce((SELECT version FROM prompt_labels WHERE slug = $1 AND label = 'production'), 0)", slug).Scan(&version); err != nil || version == 0 {
		return nil, err
	}
	served, _ := c.served(ctx)
	cases, err := c.pairedCases(ctx, slug, version)
	if err != nil {
		return nil, err
	}
	asked := map[string]bool{}
	for _, x := range cases {
		for m := range x.Answers {
			asked[m] = true
		}
	}
	var models []string
	for _, m := range served { // one that nobody can call now is no advice
		if asked[m] {
			models = append(models, m)
		}
	}
	a := advise.On(models, cases, nil)
	for i := range a.Opinions {
		a.Opinions[i].Cost /= 1e6
	}

	const mine = `WITH mine AS (SELECT request_id, team_id, conversation_id, model, cost_micro FROM traces WHERE (prompt = $1 || '@' || $2::int OR starts_with(prompt, $1 || '@' || $2::int || ' ('))
		AND team <> $3 AND status = 200 AND provider NOT IN ('', 'cache') AND arm <> 'shadow' AND ts > now() - interval '7 days')`
	// A request that fell back was paid to two models. The ledger knows which got what.
	used, err := c.rows(ctx, mine+`, calls AS (SELECT l.model, avg(l.charged_micro)::float8 AS cost FROM ledger l JOIN mine USING (request_id) WHERE l.kind = 'call' AND l.state IN ('settled', 'estimated') GROUP BY l.model)
		SELECT m.model, count(*)::int AS requests, sum(m.cost_micro)::float8 / 1e6 AS paid, coalesce(max(calls.cost), avg(m.cost_micro)::float8) / 1e6 AS cost FROM mine m LEFT JOIN calls USING (model) GROUP BY m.model ORDER BY 2 DESC, 1`, slug, version, store.EvalTeam)
	if err != nil {
		return nil, err
	}
	// A caller who sends many scores is one caller.
	callers, err := c.rows(ctx, mine+`, said AS (SELECT m.model, coalesce(nullif(m.conversation_id, ''), m.request_id) AS who, avg(f.score) AS score FROM mine m JOIN feedback f ON f.request_id = m.request_id AND f.team_id = m.team_id GROUP BY 1, 2),
		sent AS (SELECT model, count(DISTINCT coalesce(nullif(conversation_id, ''), request_id))::int AS n FROM mine GROUP BY model)
		SELECT s.model, count(*)::int AS callers, avg(s.score)::float8 AS score, (count(*)::float8 / max(sent.n)) AS part FROM said s JOIN sent USING (model) GROUP BY s.model ORDER BY 2 DESC, 1`, slug, version, store.EvalTeam)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"tests": a, "used": used, "callers": callers}
	if now, then := estimate(a, used); now != nil {
		out["now"], out["then"] = now, then
	}
	return out, nil
}

// pairedCases is the latest answer of each model to each case that the live version is
// tested on now. A case without an answer stays in: whoever asked was not helped.
func (c *Console) pairedCases(ctx context.Context, slug string, version int) ([]advise.Case, error) {
	rows, err := c.Pool.Query(ctx, `SELECT DISTINCT ON (x.item, x.model) x.item, x.model, CASE WHEN x.error = '' AND x.correct THEN 1 ELSE 0 END::float8, x.cost_micro::float8, x.error <> '',
			coalesce(e.items -> x.item -> 'notes' ->> 'kind', e.items -> x.item ->> 'kind', '')
		FROM eval_results x JOIN eval_runs e ON e.id = x.run_id JOIN prompt_tests t ON t.slug = e.slug AND t.dataset = e.dataset JOIN datasets d ON d.name = e.dataset AND d.revision = e.revision
		WHERE e.slug = $1 AND x.version = $2 AND e.status = 'done' AND e.scoring = $3 AND e.created_at > now() - $4::interval
		ORDER BY x.item, x.model, e.created_at DESC`, slug, version, scoringRules, tooOld)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []advise.Case
	last := -1
	for rows.Next() {
		var item int
		var model, kind string
		var a advise.Answer
		if err := rows.Scan(&item, &model, &a.Score, &a.Cost, &a.Silent, &kind); err != nil {
			return nil, err
		}
		if item != last {
			out, last = append(out, advise.Case{Kind: kind, Answers: map[string]advise.Answer{}}), item
		}
		out[len(out)-1].Answers[model] = a
	}
	return out, rows.Err()
}

// estimate compares what the last week cost with what the advised model would have. Real
// requests are longer or shorter than the tests, so only the ratio of the models' costs is
// taken from those, and it is applied to what was really paid.
func estimate(a advise.Advice, used []map[string]any) (now, then map[string]any) {
	tested := map[string]advise.Opinion{}
	for _, o := range a.Opinions {
		tested[o.Model] = o
	}
	to, ok := tested[a.Use]
	if !ok {
		return nil, nil
	}
	requests, known, paid, right, cost := 0.0, 0.0, 0.0, 0.0, 0.0
	for _, u := range used {
		name, _ := u["model"].(string)
		n, _ := u["requests"].(int32)
		sum, _ := u["paid"].(float64)
		requests, paid = requests+float64(n), paid+sum
		if o, ok := tested[name]; ok {
			known, right, cost = known+float64(n), right+float64(n)*o.Share, cost+float64(n)*o.Cost
		}
	}
	if known < 0.8*requests || known == 0 || cost == 0 { // most of it went to models that were not tested
		return nil, nil
	}
	return map[string]any{"right": right / known, "cost": paid / requests, "requests": int(requests)}, map[string]any{"right": to.Share, "cost": paid / requests * to.Cost / (cost / known)}
}
