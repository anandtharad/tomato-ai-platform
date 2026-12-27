// Package store holds control-plane configuration. Requests only ever read the
// in-memory snapshot, so Postgres can be down without failing traffic.
package store

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"tomato/gateway/internal/prompt"
)

//go:embed schema.sql
var schema string

// EvalTeam runs evals, so it may use every team's prompts. Its key is made for each
// run and revoked after, and nobody else can take the name.
const EvalTeam = "evals"

// MaxCacheTTL: cached answers are text, and texts are kept three days at most.
const MaxCacheTTL = 72 * time.Hour

type Team struct {
	ID, Slug, Policy string
	BudgetMicro      int64
	TokenBudget      int64
	HardStop         bool
	PIIStrict        bool
	BlockedTopics    []string
	Cache            bool
	CacheThreshold   float64
	CacheTTLSeconds  int
}

type Key struct {
	ID   string
	RPM  int
	Team *Team
	hash []byte
}

// Experiment tries a model on live traffic; see the experiments table.
type Experiment struct {
	Name, Kind, TeamID, Model string
	Percent                   int
}

type Snapshot struct {
	Version int64
	trials  []Experiment
	keys    map[string]*Key
	prompts map[string]*prompt.Prompt
}

type Store struct {
	pool   *pgxpool.Pool
	pepper []byte
	snap   atomic.Pointer[Snapshot]
	mu     sync.Mutex // one reload at a time

	fresh   atomic.Int64 // when the database last answered, in Unix seconds
	checks  sync.Mutex   // how many unknown keys were looked up in this second
	checked time.Time
	left    int
}

// dial opens connections that notice when the other end is gone. A database that is
// moved or loses its network says no goodbye, and by default a query on the old
// connection waits a quarter of an hour.
func dial(ctx context.Context, network, addr string) (net.Conn, error) {
	d := net.Dialer{Timeout: 5 * time.Second, KeepAliveConfig: net.KeepAliveConfig{Enable: true, Idle: 10 * time.Second, Interval: 5 * time.Second, Count: 3},
		Control: func(_, _ string, c syscall.RawConn) error {
			return c.Control(func(fd uintptr) { limitUnanswered(fd, 15*time.Second) })
		}}
	return d.DialContext(ctx, network, addr)
}

func Open(ctx context.Context, url, pepper string) (*Store, error) {
	if len(pepper) < 32 {
		return nil, errors.New("KEY_PEPPER must be at least 32 characters")
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.DialFunc = dial
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	s := &Store{pool: pool, pepper: []byte(pepper)}
	// The lock stops two replicas migrating at once.
	if _, err = pool.Exec(ctx, "BEGIN; SELECT pg_advisory_xact_lock(7061); "+schema+"; COMMIT;"); err != nil {
		return nil, err
	}
	return s, s.Reload(ctx)
}

// Pool is shared with the embedded console.
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

func (s *Store) Close() { s.pool.Close() }

func (s *Store) Version() int64 { return s.snap.Load().Version }

func (s *Store) Reload(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reloadLocked(ctx)
}

func (s *Store) reloadLocked(ctx context.Context) error {
	// Repeatable read: the version, teams and keys must describe one moment.
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		next := &Snapshot{keys: map[string]*Key{}, prompts: map[string]*prompt.Prompt{}}
		if err := tx.QueryRow(ctx, "SELECT version FROM config_version").Scan(&next.Version); err != nil {
			return err
		}
		teams := map[string]*Team{}
		rows, err := tx.Query(ctx, "SELECT id::text, slug, policy, budget_micro, token_budget, hard_stop, blocked_topics, pii_strict, cache_enabled, cache_threshold::float8, cache_ttl_seconds FROM teams")
		if err != nil {
			return err
		}
		for rows.Next() {
			t := &Team{}
			if err := rows.Scan(&t.ID, &t.Slug, &t.Policy, &t.BudgetMicro, &t.TokenBudget, &t.HardStop, &t.BlockedTopics, &t.PIIStrict, &t.Cache, &t.CacheThreshold, &t.CacheTTLSeconds); err != nil {
				return err
			}
			teams[t.ID] = t
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, "SELECT key_id, team_id::text, secret_hmac, rpm FROM api_keys WHERE disabled_at IS NULL")
		if err != nil {
			return err
		}
		for rows.Next() {
			k, team := &Key{}, ""
			if err := rows.Scan(&k.ID, &team, &k.hash, &k.RPM); err != nil {
				return err
			}
			k.Team = teams[team]
			next.keys[k.ID] = k
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, "SELECT name, kind, coalesce(team_id::text, ''), model, percent FROM experiments WHERE stopped_at IS NULL ORDER BY name")
		if err != nil {
			return err
		}
		if next.trials, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Experiment]); err != nil {
			return err
		}
		if err := loadPrompts(ctx, tx, next.prompts); err != nil {
			return err
		}
		s.snap.Store(next)
		return nil
	})
}

func loadPrompts(ctx context.Context, tx pgx.Tx, into map[string]*prompt.Prompt) error {
	rows, err := tx.Query(ctx, "SELECT slug, version, body FROM prompt_versions")
	if err != nil {
		return err
	}
	for rows.Next() {
		v := &prompt.Version{}
		var slug string
		var n int
		if err := rows.Scan(&slug, &n, v); err != nil {
			return err
		}
		v.Slug, v.Version = slug, n
		if into[slug] == nil {
			into[slug] = &prompt.Prompt{Versions: map[int]*prompt.Version{}, Labels: map[string]int{}}
		}
		into[slug].Versions[n] = v
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, "SELECT slug, label, version FROM prompt_labels")
	if err != nil {
		return err
	}
	for rows.Next() {
		var slug, label string
		var n int
		if err := rows.Scan(&slug, &label, &n); err != nil {
			return err
		}
		into[slug].Labels[label] = n
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, "SELECT slug, team_id::text FROM prompt_owners")
	if err != nil {
		return err
	}
	for rows.Next() {
		var slug, team string
		if err := rows.Scan(&slug, &team); err != nil {
			return err
		}
		if into[slug] != nil {
			into[slug].Team = team
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, "SELECT slug, version, model, cases, correct, p50_ms, cost_micro, measured_at FROM prompt_scores")
	if err != nil {
		return err
	}
	for rows.Next() {
		var slug, model string
		var n int
		var x prompt.Score
		if err := rows.Scan(&slug, &n, &model, &x.Cases, &x.Correct, &x.P50, &x.Cost, &x.At); err != nil {
			return err
		}
		if p := into[slug]; p != nil {
			if p.Scores == nil {
				p.Scores = map[int]prompt.Scores{}
			}
			if p.Scores[n] == nil {
				p.Scores[n] = prompt.Scores{}
			}
			p.Scores[n][model] = x
		}
	}
	return rows.Err()
}

// Scores is how each model did on a prompt version, if that has been tested.
func (s *Store) Scores(slug string, version int) prompt.Scores {
	if p := s.snap.Load().prompts[slug]; p != nil {
		return p.Scores[version]
	}
	return nil
}

// Experiment returns the running experiment of a kind for a team. One made for
// the team wins over one for every team.
func (s *Store) Experiment(kind, team string) *Experiment {
	var found *Experiment
	trials := s.snap.Load().trials
	for i, e := range trials {
		if e.Kind == kind && (e.TeamID == team || e.TeamID == "" && found == nil) {
			found = &trials[i]
		}
	}
	return found
}

// Feedback records how good a reply was, from 0 to 1. A second score replaces the
// first, but only from the same team.
func (s *Store) Feedback(ctx context.Context, team, request string, score float64) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO feedback (request_id, team_id, score) VALUES ($1, $2, $3)
		ON CONFLICT (request_id) DO UPDATE SET score = $3, created_at = now() WHERE feedback.team_id = $2`, request, team, score)
	return err
}

// Prompt finds a version by number, or by label when n is 0. If it is missing,
// the database is checked once: it may have been saved a moment ago.
func (s *Store) Prompt(ctx context.Context, t *Team, slug, label string, n int) (*prompt.Version, error) {
	v, err := s.lookup(t, slug, label, n)
	if err != nil {
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		if s.refresh(ctx) == nil {
			return s.lookup(t, slug, label, n)
		}
	}
	return v, err
}

func (s *Store) lookup(t *Team, slug, label string, n int) (*prompt.Version, error) {
	p := s.snap.Load().prompts[slug]
	if p == nil || p.Team != "" && p.Team != t.ID && t.Slug != EvalTeam {
		return nil, fmt.Errorf("there is no prompt named %q", slug)
	}
	if n == 0 {
		if n = p.Labels[label]; n == 0 {
			return nil, fmt.Errorf("prompt %q has no version labelled %q", slug, label)
		}
	}
	if v := p.Versions[n]; v != nil {
		return v, nil
	}
	return nil, fmt.Errorf("prompt %q has no version %d", slug, n)
}

// IssueKey makes a key for an internal team, creating the team if needed.
// The caller revokes it when done.
func (s *Store) IssueKey(ctx context.Context, slug string, budgetMicro int64, rpm int) (id, token string, err error) {
	id, secret, err := newKey()
	if err != nil {
		return "", "", err
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var team string
		if err := tx.QueryRow(ctx, `INSERT INTO teams (slug, budget_micro) VALUES ($1, $2)
			ON CONFLICT (slug) DO UPDATE SET budget_micro = $2 RETURNING id::text`, slug, budgetMicro).Scan(&team); err != nil {
			return err
		}
		// A crash can leave a key nobody holds the secret to.
		if _, err := tx.Exec(ctx, "DELETE FROM api_keys WHERE team_id = $1 AND created_at < now() - interval '12 hours'", team); err != nil {
			return err
		}
		return s.insertKey(ctx, tx, id, team, secret, rpm)
	})
	return id, keyToken(id, secret), err
}

func (s *Store) RevokeKey(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM api_keys WHERE key_id = $1", id)
	return err
}

// Watch reloads on every change notification, and polls in case one is missed.
func (s *Store) Watch(ctx context.Context) {
	for ctx.Err() == nil {
		if err := s.listen(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("config watch interrupted; serving last snapshot", "err", err)
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
		}
	}
}

func (s *Store) listen(ctx context.Context) error {
	short := func() (context.Context, context.CancelFunc) { return context.WithTimeout(ctx, 5*time.Second) }
	first, done := short()
	defer done()
	conn, err := s.pool.Acquire(first)
	if err != nil {
		return err
	}
	raw := conn.Hijack() // a waiting connection must not go back to the pool
	defer func() {
		bye, done := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer done()
		_ = raw.Close(bye)
	}()
	if _, err = raw.Exec(first, "LISTEN tomato_config"); err != nil {
		return err
	}
	for {
		look, done := short()
		err := s.refresh(look)
		done()
		if err != nil {
			return err
		}
		wait, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, err = raw.WaitForNotification(wait)
		expired := wait.Err() != nil && ctx.Err() == nil
		cancel()
		if err != nil && !expired {
			return err
		}
		if raw.IsClosed() {
			return errors.New("notification connection closed")
		}
	}
}

// Stale reports that the database has not answered for a while. Teams, keys and prompts
// are still served from memory.
func (s *Store) Stale() bool { return time.Now().Unix()-s.fresh.Load() > 30 }

// refresh reloads only if the stored version moved past ours.
func (s *Store) refresh(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var v int64
	if err := s.pool.QueryRow(ctx, "SELECT version FROM config_version").Scan(&v); err != nil {
		return err
	}
	s.fresh.Store(time.Now().Unix())
	if v == s.Version() {
		return nil
	}
	return s.reloadLocked(ctx)
}

func (s *Store) hash(secret string) []byte {
	h := hmac.New(sha256.New, s.pepper)
	h.Write([]byte(secret))
	return h.Sum(nil)
}

// Authenticate resolves "tmt_live_<id>_<secret>". A well-formed but unknown key
// triggers one version check, because another replica may have just created it.
func (s *Store) Authenticate(ctx context.Context, token string) *Key {
	rest, ok := strings.CutPrefix(token, "tmt_live_")
	id, secret, ok2 := strings.Cut(rest, "_")
	if !ok || !ok2 || len(id) != 12 || len(secret) != 32 {
		return nil
	}
	k := s.snap.Load().keys[id]
	if k == nil {
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		// Made-up keys must not turn into a stream of database reads. A real new one is
		// announced to every gateway anyway; this only covers a missed announcement.
		s.checks.Lock()
		if now := time.Now(); now.Sub(s.checked) > time.Second {
			s.checked, s.left = now, checksPerSecond
		}
		s.left--
		spent := s.left < 0
		s.checks.Unlock()
		if spent || s.refresh(ctx) != nil {
			return nil
		}
		if k = s.snap.Load().keys[id]; k == nil {
			return nil
		}
	}
	if !hmac.Equal(k.hash, s.hash(secret)) {
		return nil
	}
	return k
}

const checksPerSecond = 20

const base62 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

func randomSecret(n int) (string, error) {
	b := make([]byte, n)
	for i := range b {
		x, err := rand.Int(rand.Reader, big.NewInt(int64(len(base62))))
		if err != nil {
			return "", err
		}
		b[i] = base62[x.Int64()]
	}
	return string(b), nil
}

// CreateTeam makes a team and its first key.
func (s *Store) CreateTeam(ctx context.Context, t Team, rpm int) (Team, string, error) {
	id, secret, err := newKey()
	if err != nil {
		return t, "", err
	}
	if t.Slug == "" {
		t.Slug = "eval-" + id
	}
	if t.BlockedTopics == nil {
		t.BlockedTopics = []string{}
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO teams (slug, policy, budget_micro, token_budget, hard_stop, blocked_topics, pii_strict, cache_enabled, cache_threshold, cache_ttl_seconds)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING id::text`,
			t.Slug, t.Policy, t.BudgetMicro, t.TokenBudget, t.HardStop, t.BlockedTopics, t.PIIStrict, t.Cache, t.CacheThreshold, t.CacheTTLSeconds).Scan(&t.ID); err != nil {
			return err
		}
		return s.insertKey(ctx, tx, id, t.ID, secret, rpm)
	})
	if err != nil {
		return t, "", err
	}
	// The team exists now, and this is the only time its key can be shown, so a failed
	// reload must not hide it. The change is announced, and every gateway tries again.
	if err := s.Reload(ctx); err != nil {
		slog.Warn("a new team is not in memory yet", "team", t.Slug, "err", err)
	}
	return t, keyToken(id, secret), nil
}

// AddKey gives a team another key. The token is shown once and never stored.
func (s *Store) AddKey(ctx context.Context, tx pgx.Tx, team string, rpm int) (id, tok string, err error) {
	id, secret, err := newKey()
	if err != nil {
		return "", "", err
	}
	return id, keyToken(id, secret), s.insertKey(ctx, tx, id, team, secret, rpm)
}

func (s *Store) insertKey(ctx context.Context, tx pgx.Tx, id, team, secret string, rpm int) error {
	_, err := tx.Exec(ctx, "INSERT INTO api_keys (key_id, team_id, secret_hmac, rpm) VALUES ($1,$2,$3,$4)", id, team, s.hash(secret), rpm)
	return err
}

func newKey() (id, secret string, err error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	secret, err = randomSecret(32)
	return hex.EncodeToString(b), secret, err
}

func keyToken(id, secret string) string { return "tmt_live_" + id + "_" + secret }
