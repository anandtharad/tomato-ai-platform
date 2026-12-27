package console

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"strconv"

	"github.com/jackc/pgx/v5"

	"tomato/gateway/internal/prompt"
)

//go:embed seed.json
var seedJSON []byte

var name = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,60}$`)

const (
	maxCalls  = 600
	maxModels = 12
)

// problem is a mistake the person can fix.
type problem string

func (p problem) Error() string { return string(p) }

func (c *Console) admin(mux *http.ServeMux) {
	handle := func(pattern string, f func(context.Context, *http.Request) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			v, err := f(r.Context(), r)
			var p problem
			if errors.As(err, &p) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnprocessableEntity)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": string(p)})
				return
			}
			reply(w, v, err)
		})
	}
	c.authRoutes(mux, handle)
	c.teamRoutes(handle)
	c.experimentRoutes(handle)
	c.keyRoutes(handle)
	handle("GET /dashboard/api/prompts", c.listPrompts)
	handle("GET /dashboard/api/prompts/{slug}", c.getPrompt)
	handle("POST /dashboard/api/prompts/{slug}/versions", c.addVersion)
	handle("POST /dashboard/api/prompts/{slug}/labels/{label}", c.moveLabel)
	handle("PUT /dashboard/api/prompts/{slug}/owner", c.setOwner)
	handle("PUT /dashboard/api/prompts/{slug}/tests", c.setTests)
	handle("POST /dashboard/api/prompts/{slug}/score", c.scoreAll)
	handle("GET /dashboard/api/datasets", func(ctx context.Context, _ *http.Request) (any, error) {
		return c.rows(ctx, "SELECT name, revision, items, jsonb_array_length(items) AS size, created_at, coalesce((SELECT array_agg(slug ORDER BY slug) FROM prompt_tests t WHERE t.dataset = name), '{}') AS prompts FROM datasets ORDER BY name")
	})
	handle("PUT /dashboard/api/datasets/{name}", c.putDataset)
	handle("GET /dashboard/api/runs", func(ctx context.Context, _ *http.Request) (any, error) {
		return c.rows(ctx, `SELECT id::text, slug, versions, models, dataset, automatic, status, error, summary, created_at, finished_at,
			jsonb_array_length(items) * cardinality(versions) * cardinality(models) AS calls, (SELECT count(*)::int FROM eval_results WHERE run_id = id) AS answered
			FROM eval_runs ORDER BY created_at DESC LIMIT 50`)
	})
	handle("POST /dashboard/api/runs", c.startRun)
	handle("GET /dashboard/api/runs/{id}", c.getRun)
	handle("POST /dashboard/api/runs/{id}/cancel", func(ctx context.Context, r *http.Request) (any, error) {
		_, err := c.Pool.Exec(ctx, "UPDATE eval_runs SET status = 'cancelled', finished_at = now() WHERE id::text = $1 AND status IN ('queued','running')", r.PathValue("id"))
		return map[string]bool{"ok": true}, err
	})
}

func body(r *http.Request, into any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 2<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return problem("The request could not be read: " + err.Error())
	}
	return nil
}

func (c *Console) listPrompts(ctx context.Context, _ *http.Request) (any, error) {
	return c.rows(ctx, `SELECT v.slug, max(v.version) AS latest, max(v.created_at) AS changed, min(t.slug) AS team,
		coalesce((SELECT jsonb_object_agg(label, version) FROM prompt_labels l WHERE l.slug = v.slug), '{}') AS labels,
		(SELECT count(*)::int FROM traces t WHERE t.prompt LIKE v.slug || '@%' AND ts > now() - interval '24 hours') AS used
		FROM prompt_versions v LEFT JOIN prompt_owners o ON o.slug = v.slug LEFT JOIN teams t ON t.id = o.team_id
		WHERE $1 = '' OR o.team_id IS NULL OR o.team_id::text = $1 GROUP BY v.slug ORDER BY v.slug`, who(ctx).TeamID)
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// lockPrompt makes other changes to the same prompt wait until this one is done, so
// what was checked is still true when it is written.
func lockPrompt(ctx context.Context, tx pgx.Tx, slug string) error {
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", "prompt:"+slug)
	return err
}

// belongsTo says which team a prompt belongs to: none if it is shared.
func belongsTo(ctx context.Context, db querier, slug string) (id, name string, exists bool, err error) {
	err = db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM prompt_versions WHERE slug = $1), coalesce(min(o.team_id::text), ''), coalesce(min(t.slug), '')
		FROM prompt_owners o JOIN teams t ON t.id = o.team_id WHERE o.slug = $1`, slug).Scan(&exists, &id, &name)
	return id, name, exists, err
}

// mayEdit stops a team member from changing a prompt that is not their team's.
func mayEdit(ctx context.Context, tx pgx.Tx, slug string) error {
	me := who(ctx)
	if me.TeamID == "" {
		return nil
	}
	id, _, exists, err := belongsTo(ctx, tx, slug)
	switch {
	case err != nil:
		return err
	case !exists || id == me.TeamID:
		return nil
	case id == "":
		return problem("This prompt is shared by every team, so only a builder or an admin can change it.")
	}
	return problem("That name is taken.")
}

func (c *Console) setOwner(ctx context.Context, r *http.Request) (any, error) {
	var in struct {
		Team string `json:"team"` // empty to share it with every team
	}
	if err := body(r, &in); err != nil {
		return nil, err
	}
	slug := r.PathValue("slug")
	err := pgx.BeginFunc(ctx, c.Pool, func(tx pgx.Tx) error {
		if err := lockPrompt(ctx, tx, slug); err != nil {
			return err
		}
		_, before, exists, err := belongsTo(ctx, tx, slug)
		if err != nil {
			return err
		}
		if !exists {
			return problem("There is no prompt with that name.")
		}
		if before == in.Team {
			return nil
		}
		if in.Team == "" {
			if _, err := tx.Exec(ctx, "DELETE FROM prompt_owners WHERE slug = $1", slug); err != nil {
				return err
			}
		} else {
			tag, err := tx.Exec(ctx, "INSERT INTO prompt_owners (slug, team_id) SELECT $1, id FROM teams WHERE slug = $2 ON CONFLICT (slug) DO UPDATE SET team_id = excluded.team_id", slug, in.Team)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return problem("There is no team with that name.")
			}
		}
		_, err = tx.Exec(ctx, "INSERT INTO prompt_handovers (slug, from_team, to_team, who) VALUES ($1,$2,$3,$4)", slug, before, in.Team, who(ctx).Name)
		return err
	})
	return map[string]bool{"ok": true}, err
}

func (c *Console) getPrompt(ctx context.Context, r *http.Request) (any, error) {
	slug := r.PathValue("slug")
	id, team, _, err := belongsTo(ctx, c.Pool, slug)
	if err != nil {
		return nil, err
	}
	if mine := who(ctx).TeamID; mine != "" && id != "" && id != mine {
		return nil, problem("There is no prompt with that name.")
	}
	versions, err := c.rows(ctx, "SELECT version, body, note, created_at, who FROM prompt_versions WHERE slug = $1 ORDER BY version DESC", slug)
	if err != nil {
		return nil, err
	}
	if len(versions) == 0 {
		return nil, problem("There is no prompt with that name.")
	}
	labels, err := c.rows(ctx, "SELECT label, version, moved_at FROM prompt_labels WHERE slug = $1 ORDER BY label", slug)
	if err != nil {
		return nil, err
	}
	moves, err := c.rows(ctx, "SELECT label, from_version, to_version, reason, run_id::text, forced, moved_at, who FROM prompt_moves WHERE slug = $1 ORDER BY id DESC LIMIT 30", slug)
	if err != nil {
		return nil, err
	}
	handovers, err := c.rows(ctx, "SELECT from_team, to_team, who, at FROM prompt_handovers WHERE slug = $1 ORDER BY id DESC LIMIT 30", slug)
	if err != nil {
		return nil, err
	}
	scores, err := c.scores(ctx, slug)
	if err != nil {
		return nil, err
	}
	advice, err := c.advice(ctx, slug)
	return map[string]any{"slug": slug, "team": team, "scores": scores, "advice": advice, "versions": versions, "labels": labels, "moves": moves, "handovers": handovers}, err
}

func (c *Console) addVersion(ctx context.Context, r *http.Request) (any, error) {
	var in struct {
		prompt.Version
		Note string `json:"note"`
	}
	if err := body(r, &in); err != nil {
		return nil, err
	}
	slug := r.PathValue("slug")
	n, err := c.saveVersion(ctx, slug, in.Version, in.Note, 0)
	if err != nil {
		return nil, err
	}
	run, why := c.autoTest(ctx, slug, n)
	return map[string]any{"version": n, "run": run, "not_tested": why}, nil
}

// saveVersion adds the next version. With only set, it does nothing unless that
// is the number the new version would get.
func (c *Console) saveVersion(ctx context.Context, slug string, v prompt.Version, note string, only int) (n int, err error) {
	if !name.MatchString(slug) {
		return 0, problem("Names use lower-case letters, digits, dashes and underscores.")
	}
	v.Slug, v.Version = "", 0
	if err := v.Check(); err != nil {
		return 0, problem("This prompt cannot be saved: " + err.Error() + ".")
	}
	err = pgx.BeginFunc(ctx, c.Pool, func(tx pgx.Tx) error {
		if err := lockPrompt(ctx, tx, slug); err != nil {
			return err
		}
		if err := mayEdit(ctx, tx, slug); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "SELECT coalesce(max(version), 0) + 1 FROM prompt_versions WHERE slug = $1", slug).Scan(&n); err != nil {
			return err
		}
		if only != 0 && n != only {
			return nil
		}
		if _, err := tx.Exec(ctx, "INSERT INTO prompt_versions (slug, version, body, note, who) VALUES ($1, $2, $3, $4, $5)", slug, n, v, note, who(ctx).Name); err != nil {
			return err
		}
		if n == 1 { // the first version is live at once; there is nothing to compare it with
			if mine := who(ctx).TeamID; mine != "" {
				if _, err := tx.Exec(ctx, "INSERT INTO prompt_owners (slug, team_id) VALUES ($1, $2)", slug, mine); err != nil {
					return err
				}
			}
			return move(ctx, tx, slug, "production", 1, "First version", "", false)
		}
		return nil
	})
	return n, err
}

func move(ctx context.Context, tx pgx.Tx, slug, label string, to int, reason, runID string, forced bool) error {
	var from *int
	if err := tx.QueryRow(ctx, "SELECT version FROM prompt_labels WHERE slug = $1 AND label = $2 FOR UPDATE", slug, label).Scan(&from); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	var run *string
	if runID != "" {
		run = &runID
	}
	if _, err := tx.Exec(ctx, `INSERT INTO prompt_labels (slug, label, version) VALUES ($1, $2, $3)
		ON CONFLICT (slug, label) DO UPDATE SET version = $3, moved_at = now()`, slug, label, to); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, "INSERT INTO prompt_moves (slug, label, from_version, to_version, reason, run_id, forced, who) VALUES ($1,$2,$3,$4,$5,$6::uuid,$7,$8)", slug, label, from, to, reason, run, forced, who(ctx).Name)
	return err
}

// shipLive puts a version live that came with this release. It is for a prompt that names
// tools in our own code, which has to change when they do. It goes live only while every
// version and move so far came with a release: once a person has chosen, they choose. The
// move is on record like any other, as one made without an eval.
func (c *Console) shipLive(ctx context.Context, slug string, version int) error {
	return pgx.BeginFunc(ctx, c.Pool, func(tx pgx.Tx) error {
		if err := lockPrompt(ctx, tx, slug); err != nil {
			return err
		}
		var due bool
		if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) = $2 AND bool_and(who = '') FROM prompt_versions WHERE slug = $1 AND version <= $2)
			AND (SELECT count(*) = $2 - 1 AND bool_and(who = '') FROM prompt_moves WHERE slug = $1 AND label = 'production')
			AND EXISTS (SELECT 1 FROM prompt_labels WHERE slug = $1 AND label = 'production' AND version = $2 - 1)`, slug, version).Scan(&due); err != nil || !due {
			return err
		}
		return move(ctx, tx, slug, "production", version, "Came with this release, for the agent's new tools", "", true)
	})
}

// moveLabel promotes or rolls back. Moving production to a newer version needs
// a passing eval run, or a stated reason to go without one.
func (c *Console) moveLabel(ctx context.Context, r *http.Request) (any, error) {
	slug, label := r.PathValue("slug"), r.PathValue("label")
	var in struct {
		Version int    `json:"version"`
		RunID   string `json:"run_id"`
		Reason  string `json:"reason"`
		Force   bool   `json:"force"`
	}
	if err := body(r, &in); err != nil {
		return nil, err
	}
	if !name.MatchString(label) {
		return nil, problem("Labels use lower-case letters, digits, dashes and underscores.")
	}
	err := pgx.BeginFunc(ctx, c.Pool, func(tx pgx.Tx) error {
		if err := lockPrompt(ctx, tx, slug); err != nil {
			return err
		}
		var exists bool
		var live int // read under the lock: evidence against another version is no evidence
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM prompt_versions WHERE slug = $1 AND version = $2),
			coalesce((SELECT version FROM prompt_labels WHERE slug = $1 AND label = 'production'), 0)`, slug, in.Version).Scan(&exists, &live); err != nil {
			return err
		}
		if !exists {
			return problem(fmt.Sprintf("%s has no version %d.", slug, in.Version))
		}
		if label == "production" && in.Version > live && !in.Force {
			why, err := evidence(ctx, tx, slug, live, in.Version, in.RunID)
			if err != nil {
				return err
			}
			if why != "" {
				return problem(why)
			}
			if in.Reason == "" {
				in.Reason = "Passed its eval"
			}
		}
		if in.Force && in.Reason == "" {
			return problem("Say why this goes live without a passing eval.")
		}
		if in.Reason == "" {
			in.Reason = "Moved by hand"
		}
		return move(ctx, tx, slug, label, in.Version, in.Reason, in.RunID, in.Force)
	})
	return map[string]any{"slug": slug, "label": label, "version": in.Version}, err
}

func evidence(ctx context.Context, db querier, slug string, live, version int, runID string) (string, error) {
	if runID == "" {
		return "Run an eval against the live version first, or go live without one and give a reason.", nil
	}
	var s *Summary
	var scoring int
	err := db.QueryRow(ctx, "SELECT summary, scoring FROM eval_runs WHERE id::text = $1 AND slug = $2 AND status = 'done'", runID, slug).Scan(&s, &scoring)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && s == nil) {
		return "That eval run is not finished, or is for another prompt.", nil
	}
	if err != nil {
		return "", err
	}
	if scoring != scoringRules {
		return "The rules for marking answers have changed since that run. Run it again.", nil
	}
	for _, k := range s.Compares {
		if k.Version == version && k.Against == live {
			return gate(k, len(s.Compares)), nil
		}
	}
	return fmt.Sprintf("That run did not compare version %d with version %d, which is live now.", version, live), nil
}

func (c *Console) putDataset(ctx context.Context, r *http.Request) (any, error) {
	n := r.PathValue("name")
	var items []Item
	if err := body(r, &items); err != nil {
		return nil, err
	}
	if !name.MatchString(n) || len(items) == 0 || len(items) > 500 {
		return nil, problem("A dataset needs a simple name and between 1 and 500 items.")
	}
	for i, it := range items {
		if why := it.check(); why != "" {
			return nil, problem(fmt.Sprintf("Item %d %s.", i+1, why))
		}
	}
	var revision int
	err := c.Pool.QueryRow(ctx, `INSERT INTO datasets (name, items) VALUES ($1, $2) ON CONFLICT (name) DO UPDATE SET items = $2,
		revision = datasets.revision + (datasets.items IS DISTINCT FROM excluded.items)::int RETURNING revision`, n, items).Scan(&revision)
	return map[string]any{"name": n, "size": len(items), "revision": revision}, err
}

type newRun struct {
	Slug     string   `json:"slug"`
	Versions []int    `json:"versions"`
	Models   []string `json:"models"`
	Dataset  string   `json:"dataset"`
}

func (c *Console) startRun(ctx context.Context, r *http.Request) (any, error) {
	var in newRun
	if err := body(r, &in); err != nil {
		return nil, err
	}
	id, err := c.queueRun(ctx, in, false)
	return map[string]string{"id": id}, err
}

func (c *Console) queueRun(ctx context.Context, in newRun, automatic bool) (string, error) {
	if len(in.Versions) < 1 || len(in.Versions) > 4 || len(in.Models) < 1 || len(in.Models) > maxModels {
		return "", problem("Choose 1 to 4 versions and 1 to 12 models.")
	}
	seen := map[string]bool{}
	for _, v := range in.Versions {
		seen["v"+strconv.Itoa(v)] = true
	}
	for _, m := range in.Models {
		seen["m"+m] = true
	}
	if len(seen) != len(in.Versions)+len(in.Models) {
		return "", problem("The same version or model was chosen twice.")
	}
	var known int
	if err := c.Pool.QueryRow(ctx, "SELECT count(*) FROM prompt_versions WHERE slug = $1 AND version = ANY($2)", in.Slug, in.Versions).Scan(&known); err != nil {
		return "", err
	}
	if known != len(in.Versions) {
		return "", problem("One of those versions does not exist.")
	}
	var items []Item
	var revision int
	if err := c.Pool.QueryRow(ctx, "SELECT items, revision FROM datasets WHERE name = $1", in.Dataset).Scan(&items, &revision); errors.Is(err, pgx.ErrNoRows) {
		return "", problem("There is no dataset with that name.")
	} else if err != nil {
		return "", err
	}
	if why, err := c.fits(ctx, in, items); err != nil || why != "" {
		if err == nil {
			err = problem(why)
		}
		return "", err
	}
	if n := len(items) * len(in.Versions) * len(in.Models); n > maxCalls {
		return "", problem(fmt.Sprintf("That would make %d calls; the limit is %d.", n, maxCalls))
	}
	var id string
	err := c.Pool.QueryRow(ctx, "INSERT INTO eval_runs (slug, versions, models, dataset, items, revision, scoring, automatic) VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING id::text",
		in.Slug, in.Versions, in.Models, in.Dataset, items, revision, scoringRules, automatic).Scan(&id)
	return id, err
}

// fits checks that the cases give a prompt the variables it needs, before any call is
// spent finding out.
func (c *Console) fits(ctx context.Context, in newRun, items []Item) (string, error) {
	rows, err := c.Pool.Query(ctx, "SELECT version, body FROM prompt_versions WHERE slug = $1 AND version = ANY($2)", in.Slug, in.Versions)
	if err != nil {
		return "", err
	}
	type version struct {
		N    int
		Body prompt.Version
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[version])
	if err != nil {
		return "", err
	}
	for _, v := range list {
		for i, it := range items {
			for name := range v.Body.Variables {
				if _, ok := it.Variables[name]; !ok {
					return fmt.Sprintf("Case %d has no %s, which version %d needs.", i+1, name, v.N), nil
				}
			}
			for name := range it.Variables {
				if v.Body.Variables[name] == "" {
					return fmt.Sprintf("Case %d gives %s, which version %d does not use. Keep it as a note instead.", i+1, name, v.N), nil
				}
			}
		}
	}
	return "", nil
}

func (c *Console) getRun(ctx context.Context, r *http.Request) (any, error) {
	rows, err := c.rows(ctx, `SELECT id::text, slug, versions, models, dataset, revision, scoring, automatic, items, status, error, summary, created_at, finished_at,
		(SELECT version FROM prompt_labels l WHERE l.slug = e.slug AND label = 'production') AS live FROM eval_runs e WHERE id::text = $1`, r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, problem("There is no such run.")
	}
	run := rows[0]
	if run["results"], err = c.rows(ctx, `SELECT item, version, model, correct, score::float8, output, error, latency_ms, (cost_micro / 1e6)::float8 AS cost, request_id
		FROM eval_results WHERE run_id::text = $1 ORDER BY item, model, version`, r.PathValue("id")); err != nil {
		return nil, err
	}
	var s *Summary
	if err := c.Pool.QueryRow(ctx, "SELECT summary FROM eval_runs WHERE id::text = $1", r.PathValue("id")).Scan(&s); err != nil {
		return nil, err
	}
	gates := map[string]string{}
	if s != nil {
		for _, k := range s.Compares {
			gates[strconv.Itoa(k.Version)] = gate(k, len(s.Compares))
		}
	}
	run["gates"] = gates
	return run, nil
}

// seed adds what ships with the platform and is not there yet: example prompts, later
// versions of them, and test cases. A version is only added in its own place, so where
// people have saved their own, theirs stay. Several consoles may start together, so
// saveVersion checks again under its lock.
func (c *Console) seed(ctx context.Context) error {
	var examples []struct {
		Slug     string `json:"slug"`
		Versions []struct {
			prompt.Version
			Note string `json:"note"`
			Live bool   `json:"live"` // goes live with the release: see shipLive
		} `json:"versions"`
		Dataset string            `json:"dataset"`
		Items   []Item            `json:"items"`
		More    map[string][]Item `json:"more"`    // further test cases, by name
		TestOn  string            `json:"test_on"` // the set for new versions, if not Dataset
	}
	if err := json.Unmarshal(seedJSON, &examples); err != nil {
		return err
	}
	for _, s := range examples {
		for i, v := range s.Versions {
			if _, err := c.saveVersion(ctx, s.Slug, v.Version, v.Note, i+1); err != nil {
				return err
			}
			if v.Live {
				if err := c.shipLive(ctx, s.Slug, i+1); err != nil {
					return err
				}
			}
		}
		if s.Dataset == "" {
			continue
		}
		sets := map[string][]Item{s.Dataset: s.Items}
		maps.Copy(sets, s.More)
		for name, items := range sets {
			if _, err := c.Pool.Exec(ctx, "INSERT INTO datasets (name, items) VALUES ($1, $2) ON CONFLICT DO NOTHING", name, items); err != nil {
				return err
			}
		}
		// A row with no name means that somebody chose not to test, and stays.
		if _, err := c.Pool.Exec(ctx, "INSERT INTO prompt_tests (slug, dataset) VALUES ($1, $2) ON CONFLICT DO NOTHING", s.Slug, cmp.Or(s.TestOn, s.Dataset)); err != nil {
			return err
		}
	}
	return nil
}
