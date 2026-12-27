package console

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"tomato/gateway/internal/ledger"
	"tomato/gateway/internal/route"
	"tomato/gateway/internal/store"
)

var (
	teamName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,60}$`)
	uuid     = regexp.MustCompile(`^[0-9a-f-]{36}$`)
)

const (
	maxRPM    = 100_000
	maxBudget = 1e9 // rupees
)

// settings is a team as people edit it: rupees, not micro-rupees.
type settings struct {
	Name          string   `json:"name"`
	Policy        string   `json:"policy"`
	BudgetINR     *float64 `json:"budget_inr"`   // null for no limit
	TokenBudget   *int64   `json:"token_budget"` // null for no limit
	HardStop      bool     `json:"hard_stop"`
	StrictPII     bool     `json:"strict_pii"`
	BlockedTopics []string `json:"blocked_topics"`
	Cache         bool     `json:"cache"`
	CacheSure     float64  `json:"cache_threshold"`
	CacheSeconds  int      `json:"cache_ttl_seconds"`
}

func (in settings) team() (store.Team, error) {
	t := store.Team{Slug: in.Name, Policy: in.Policy, BudgetMicro: -1, TokenBudget: -1, HardStop: in.HardStop, PIIStrict: in.StrictPII,
		Cache: in.Cache, CacheThreshold: in.CacheSure, CacheTTLSeconds: in.CacheSeconds, BlockedTopics: []string{}}
	switch {
	case !teamName.MatchString(in.Name):
		return t, problem("Team names use lower-case letters, digits, dots, dashes and underscores.")
	case !route.Policies[in.Policy]:
		return t, problem("Choose cheapest, fastest or best.")
	case in.BudgetINR != nil && (*in.BudgetINR < 0 || *in.BudgetINR > maxBudget):
		return t, problem("The budget must be zero or more. Leave it empty for no limit.")
	case in.TokenBudget != nil && *in.TokenBudget < 0:
		return t, problem("The token budget must be zero or more. Leave it empty for no limit.")
	case in.CacheSure < 0.5 || in.CacheSure > 1:
		return t, problem("The cache must be between 50% and 100% sure.")
	case in.CacheSeconds < 1 || in.CacheSeconds > int(store.MaxCacheTTL.Seconds()):
		return t, problem("Cached answers can be kept for at most 72 hours.")
	}
	if in.BudgetINR != nil {
		t.BudgetMicro = int64(math.Round(*in.BudgetINR * 1e6))
	}
	if in.TokenBudget != nil {
		t.TokenBudget = *in.TokenBudget
	}
	for _, x := range in.BlockedTopics {
		if x = strings.TrimSpace(x); x != "" && !slices.Contains(t.BlockedTopics, x) {
			t.BlockedTopics = append(t.BlockedTopics, x)
		}
	}
	if len(t.BlockedTopics) > 50 {
		return t, problem("At most 50 topics can be blocked.")
	}
	return t, nil
}

func (c *Console) teamRoutes(handle func(string, func(context.Context, *http.Request) (any, error))) {
	handle("GET /dashboard/api/teams", c.listTeams)
	handle("POST /dashboard/api/teams", c.createTeam)
	handle("GET /dashboard/api/teams/{id}", c.getTeam)
	handle("PUT /dashboard/api/teams/{id}", c.updateTeam)
	handle("POST /dashboard/api/teams/{id}/keys", c.addKey)
	handle("PUT /dashboard/api/teams/{id}/keys/{key}", c.updateKey)
}

const teamColumns = `t.id::text, t.slug AS name, t.policy, CASE WHEN t.budget_micro >= 0 THEN (t.budget_micro / 1e6)::float8 END AS budget_inr,
	CASE WHEN t.token_budget >= 0 THEN t.token_budget END AS token_budget, t.hard_stop, t.pii_strict AS strict_pii, t.blocked_topics,
	t.cache_enabled AS cache, t.cache_threshold::text::float8 AS cache_threshold, t.cache_ttl_seconds, t.created_at`

func (c *Console) listTeams(ctx context.Context, r *http.Request) (any, error) {
	// Test teams come and go by the hundred, so the busiest and newest are enough.
	rows, err := c.rows(ctx, `SELECT `+teamColumns+`, (SELECT count(*)::int FROM api_keys k WHERE k.team_id = t.id AND k.disabled_at IS NULL) AS keys, coalesce(u.n, 0) AS requests
		FROM teams t LEFT JOIN (SELECT team_id, count(*)::int AS n FROM traces WHERE ts > now() - interval '24 hours' GROUP BY 1) u ON u.team_id = t.id::text
		WHERE strpos(t.slug, lower($1)) > 0 AND ($2 = '' OR t.id::text = $2) ORDER BY t.slug LIKE 'eval-%', coalesce(u.n, 0) DESC, t.created_at DESC LIMIT 60`, strings.TrimSpace(r.URL.Query().Get("q")), who(ctx).TeamID)
	if err != nil {
		return nil, err
	}
	for _, t := range rows {
		c.addSpend(ctx, t)
	}
	return rows, nil
}

func (c *Console) addSpend(ctx context.Context, t map[string]any) {
	lim := c.accounts()
	if u, err := lim.Usage(ctx, t["id"].(string)); err == nil {
		t["month_spend"], t["month_tokens"], t["resets_at"] = float64(u.SpentMicro)/1e6, u.Tokens, lim.PeriodEnd()
	}
}

func (c *Console) getTeam(ctx context.Context, r *http.Request) (any, error) {
	id := r.PathValue("id")
	if mine := who(ctx).TeamID; mine != "" && id != mine {
		return nil, problem("There is no such team.")
	}
	rows, err := c.rows(ctx, "SELECT "+teamColumns+" FROM teams t WHERE t.id::text = $1", id)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, problem("There is no such team.")
	}
	t := rows[0]
	c.addSpend(ctx, t)
	if k, err := ledger.KnownFor(ctx, c.Pool, id, c.accounts().Period()); err == nil {
		t["known"] = map[string]any{"reported": float64(k.Reported) / 1e6, "estimated": float64(k.Estimated) / 1e6, "unresolved": float64(k.Unresolved) / 1e6, "at_most": float64(k.AtMost) / 1e6, "calls": k.Calls}
	}
	if t["keys"], err = c.rows(ctx, `SELECT key_id, rpm, created_at, disabled_at, (SELECT max(ts) FROM traces WHERE key_id = k.key_id AND team_id = $1) AS last_used
		FROM api_keys k WHERE team_id::text = $1 ORDER BY disabled_at IS NOT NULL, created_at DESC`, id); err != nil {
		return nil, err
	}
	t["changes"], err = c.rows(ctx, "SELECT change, changed_at, who FROM team_changes WHERE team_id::text = $1 ORDER BY id DESC LIMIT 30", id)
	return t, err
}

func checkRPM(n int) error {
	if n < 1 || n > maxRPM {
		return problem(fmt.Sprintf("Requests per minute must be between 1 and %d.", maxRPM))
	}
	return nil
}

func (c *Console) createTeam(ctx context.Context, r *http.Request) (any, error) {
	var in struct {
		settings
		RPM int `json:"rpm"`
	}
	if err := body(r, &in); err != nil {
		return nil, err
	}
	t, err := in.team()
	if err == nil {
		err = checkRPM(in.RPM)
	}
	if err != nil {
		return nil, err
	}
	if in.Name == store.EvalTeam {
		return nil, problem("That name is kept for the platform's own evals.")
	}
	t, tok, err := c.Store.CreateTeam(ctx, t, in.RPM)
	if err != nil {
		return nil, taken(err)
	}
	_, err = c.Pool.Exec(ctx, "INSERT INTO team_changes (team_id, change, who) VALUES ($1, 'Team created', $2)", t.ID, who(ctx).Name)
	return map[string]string{"id": t.ID, "api_key": tok}, err
}

func taken(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return problem("Another team already has that name.")
	}
	return err
}

func (c *Console) updateTeam(ctx context.Context, r *http.Request) (any, error) {
	var in settings
	if err := body(r, &in); err != nil {
		return nil, err
	}
	next, err := in.team()
	if err != nil {
		return nil, err
	}
	err = c.onTeam(ctx, r, func(tx pgx.Tx, id string) (string, error) {
		var old store.Team
		if err := tx.QueryRow(ctx, `SELECT slug, policy, budget_micro, token_budget, hard_stop, pii_strict, blocked_topics, cache_enabled, cache_threshold::text::float8, cache_ttl_seconds FROM teams WHERE id = $1`, id).
			Scan(&old.Slug, &old.Policy, &old.BudgetMicro, &old.TokenBudget, &old.HardStop, &old.PIIStrict, &old.BlockedTopics, &old.Cache, &old.CacheThreshold, &old.CacheTTLSeconds); err != nil {
			return "", err
		}
		if next.Slug == store.EvalTeam && old.Slug != next.Slug {
			return "", problem("That name is kept for the platform's own evals.")
		}
		what := changes(old, next)
		if what == "" {
			return "", nil
		}
		_, err := tx.Exec(ctx, `UPDATE teams SET slug=$2, policy=$3, budget_micro=$4, token_budget=$5, hard_stop=$6, pii_strict=$7, blocked_topics=$8, cache_enabled=$9, cache_threshold=$10, cache_ttl_seconds=$11 WHERE id=$1`,
			id, next.Slug, next.Policy, next.BudgetMicro, next.TokenBudget, next.HardStop, next.PIIStrict, next.BlockedTopics, next.Cache, next.CacheThreshold, next.CacheTTLSeconds)
		return what, taken(err)
	})
	return map[string]bool{"ok": true}, err
}

// changes describes what an edit did, for the record.
func changes(a, b store.Team) string {
	var out []string
	add := func(what string, x, y any) {
		if x, y := fmt.Sprint(x), fmt.Sprint(y); x != y {
			out = append(out, fmt.Sprintf("%s: %s → %s", what, x, y))
		}
	}
	money := func(m int64) string {
		if m < 0 {
			return "no limit"
		}
		return "₹" + strconv.FormatFloat(float64(m)/1e6, 'f', -1, 64)
	}
	limit := func(n int64) string {
		if n < 0 {
			return "no limit"
		}
		return strconv.FormatInt(n, 10)
	}
	onOff := func(b bool) string {
		if b {
			return "on"
		}
		return "off"
	}
	list := func(x []string) string {
		if len(x) == 0 {
			return "none"
		}
		return strings.Join(x, ", ")
	}
	add("Name", a.Slug, b.Slug)
	add("Routing", a.Policy, b.Policy)
	add("Monthly budget", money(a.BudgetMicro), money(b.BudgetMicro))
	add("Monthly tokens", limit(a.TokenBudget), limit(b.TokenBudget))
	add("Stop at the limit", onOff(a.HardStop), onOff(b.HardStop))
	add("Strict privacy", onOff(a.PIIStrict), onOff(b.PIIStrict))
	add("Blocked topics", list(a.BlockedTopics), list(b.BlockedTopics))
	add("Cache", onOff(a.Cache), onOff(b.Cache))
	add("Cache certainty", a.CacheThreshold, b.CacheThreshold)
	add("Cache lifetime in seconds", a.CacheTTLSeconds, b.CacheTTLSeconds)
	return strings.Join(out, "; ")
}

// onTeam runs a change on one team at a time and records what it did.
func (c *Console) onTeam(ctx context.Context, r *http.Request, f func(tx pgx.Tx, id string) (string, error)) error {
	id := r.PathValue("id")
	if !uuid.MatchString(id) {
		return problem("There is no such team.")
	}
	return pgx.BeginFunc(ctx, c.Pool, func(tx pgx.Tx) error {
		var one int
		if err := tx.QueryRow(ctx, "SELECT 1 FROM teams WHERE id = $1 FOR UPDATE", id).Scan(&one); errors.Is(err, pgx.ErrNoRows) {
			return problem("There is no such team.")
		} else if err != nil {
			return err
		}
		what, err := f(tx, id)
		if err != nil || what == "" {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO team_changes (team_id, change, who) VALUES ($1, $2, $3)", id, what, who(ctx).Name)
		return err
	})
}

func (c *Console) addKey(ctx context.Context, r *http.Request) (any, error) {
	var in struct {
		RPM int `json:"rpm"`
	}
	if err := body(r, &in); err != nil {
		return nil, err
	}
	if err := checkRPM(in.RPM); err != nil {
		return nil, err
	}
	var key, tok string
	err := c.onTeam(ctx, r, func(tx pgx.Tx, id string) (what string, err error) {
		key, tok, err = c.Store.AddKey(ctx, tx, id, in.RPM)
		return fmt.Sprintf("Key %s created, %d requests a minute", key, in.RPM), err
	})
	return map[string]string{"key_id": key, "api_key": tok}, err
}

func (c *Console) updateKey(ctx context.Context, r *http.Request) (any, error) {
	var in struct {
		RPM     *int  `json:"rpm"`
		Enabled *bool `json:"enabled"`
	}
	if err := body(r, &in); err != nil {
		return nil, err
	}
	key := r.PathValue("key")
	err := c.onTeam(ctx, r, func(tx pgx.Tx, id string) (string, error) {
		var rpm int
		var enabled bool
		if err := tx.QueryRow(ctx, "SELECT rpm, disabled_at IS NULL FROM api_keys WHERE key_id = $1 AND team_id = $2 FOR UPDATE", key, id).Scan(&rpm, &enabled); errors.Is(err, pgx.ErrNoRows) {
			return "", problem("This team has no such key.")
		} else if err != nil {
			return "", err
		}
		var what []string
		if in.RPM != nil && *in.RPM != rpm {
			if err := checkRPM(*in.RPM); err != nil {
				return "", err
			}
			what = append(what, fmt.Sprintf("Key %s: %d → %d requests a minute", key, rpm, *in.RPM))
			rpm = *in.RPM
		}
		if in.Enabled != nil && *in.Enabled != enabled {
			enabled = *in.Enabled
			what = append(what, "Key "+key+map[bool]string{true: " turned back on", false: " turned off"}[enabled])
		}
		if len(what) == 0 {
			return "", nil
		}
		_, err := tx.Exec(ctx, "UPDATE api_keys SET rpm = $2, disabled_at = CASE WHEN $3 THEN NULL ELSE coalesce(disabled_at, now()) END WHERE key_id = $1", key, rpm, enabled)
		return strings.Join(what, "; "), err
	})
	return map[string]bool{"ok": true}, err
}
