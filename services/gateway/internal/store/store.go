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
	"log/slog"
	"math/big"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var schema string

type Team struct {
	ID, Slug, Policy string
	BudgetMicro      int64
	TokenBudget      int64
	HardStop         bool
	PIIStrict        bool
	BlockedTopics    []string
}

type Key struct {
	ID   string
	RPM  int
	Team *Team
	hash []byte
}

type Snapshot struct {
	Version int64
	keys    map[string]*Key
}

type Store struct {
	pool   *pgxpool.Pool
	pepper []byte
	snap   atomic.Pointer[Snapshot]
	mu     sync.Mutex // one reload at a time
}

func Open(ctx context.Context, url, pepper string) (*Store, error) {
	if len(pepper) < 32 {
		return nil, errors.New("KEY_PEPPER must be at least 32 characters")
	}
	pool, err := pgxpool.New(ctx, url)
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
		next := &Snapshot{keys: map[string]*Key{}}
		if err := tx.QueryRow(ctx, "SELECT version FROM config_version").Scan(&next.Version); err != nil {
			return err
		}
		teams := map[string]*Team{}
		rows, err := tx.Query(ctx, "SELECT id::text, slug, policy, budget_micro, token_budget, hard_stop, blocked_topics, pii_strict FROM teams")
		if err != nil {
			return err
		}
		for rows.Next() {
			t := &Team{}
			if err := rows.Scan(&t.ID, &t.Slug, &t.Policy, &t.BudgetMicro, &t.TokenBudget, &t.HardStop, &t.BlockedTopics, &t.PIIStrict); err != nil {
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
		s.snap.Store(next)
		return nil
	})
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
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	raw := conn.Hijack() // a waiting connection must not go back to the pool
	defer raw.Close(context.WithoutCancel(ctx))
	if _, err = raw.Exec(ctx, "LISTEN tomato_config"); err != nil {
		return err
	}
	for {
		if err := s.refresh(ctx); err != nil {
			return err
		}
		wait, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, err := raw.WaitForNotification(wait)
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

// refresh reloads only if the stored version moved past ours.
func (s *Store) refresh(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var v int64
	if err := s.pool.QueryRow(ctx, "SELECT version FROM config_version").Scan(&v); err != nil {
		return err
	}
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
		if s.refresh(ctx) != nil {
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

// CreateTeam stores a team with one key and returns the only copy of the token.
func (s *Store) CreateTeam(ctx context.Context, t Team, rpm int) (Team, string, error) {
	idb := make([]byte, 6)
	if _, err := rand.Read(idb); err != nil {
		return t, "", err
	}
	id := hex.EncodeToString(idb)
	secret, err := randomSecret(32)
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
		if err := tx.QueryRow(ctx, `INSERT INTO teams (slug, policy, budget_micro, token_budget, hard_stop, blocked_topics, pii_strict)
			VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING id::text`,
			t.Slug, t.Policy, t.BudgetMicro, t.TokenBudget, t.HardStop, t.BlockedTopics, t.PIIStrict).Scan(&t.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "INSERT INTO api_keys (key_id, team_id, secret_hmac, rpm) VALUES ($1,$2,$3,$4)", id, t.ID, s.hash(secret), rpm)
		return err
	})
	if err != nil {
		return t, "", err
	}
	return t, "tmt_live_" + id + "_" + secret, s.Reload(ctx)
}
