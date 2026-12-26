package console

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Assistants connect to the MCP server with a key of their own. It opens nothing
// else, lasts a limited time, can be cancelled alone, and is stored only as a hash.
const (
	keyStart   = "tmt_mcp_"
	maxKeyLife = 365 // days
)

// Tools that show totals only, never the text of a request or a prompt.
var numberTools = []string{"spend_report", "budget_status", "platform_health", "get_experiment"}

// assistant finds whose key this is.
func (c *Console) assistant(ctx context.Context, token string) (user, bool) {
	id, secret, ok := strings.Cut(strings.TrimPrefix(token, keyStart), "_")
	if !ok || !strings.HasPrefix(token, keyStart) {
		return user{}, false
	}
	var hash []byte
	u := user{Role: "assistant"}
	err := c.Pool.QueryRow(ctx, "SELECT hash, name, scope FROM assistant_keys WHERE id = $1 AND revoked_at IS NULL AND expires_at > now()", id).Scan(&hash, &u.Name, &u.Scope)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			slog.Error("assistant key lookup", "err", err)
		}
		return user{}, false
	}
	got := sha256.Sum256([]byte(secret))
	if subtle.ConstantTimeCompare(got[:], hash) != 1 {
		return user{}, false
	}
	_, _ = c.Pool.Exec(ctx, "UPDATE assistant_keys SET last_used = now() WHERE id = $1 AND (last_used IS NULL OR last_used < now() - interval '1 minute')", id)
	return u, true
}

// allowed is the list of tools this person or assistant may use.
func (u user) allowed(all []tool) []tool {
	if u.Scope != "numbers" {
		return all
	}
	return slices.DeleteFunc(all, func(t tool) bool { return !slices.Contains(numberTools, t.Name) })
}

func (c *Console) keyRoutes(handle func(string, func(context.Context, *http.Request) (any, error))) {
	handle("GET /dashboard/api/keys", func(ctx context.Context, _ *http.Request) (any, error) {
		return c.rows(ctx, "SELECT id, name, scope, created_by, created_at, expires_at, last_used, revoked_at, revoked_by FROM assistant_keys ORDER BY revoked_at IS NOT NULL, created_at DESC LIMIT 100")
	})
	handle("POST /dashboard/api/keys", func(ctx context.Context, r *http.Request) (any, error) {
		in := struct {
			Name  string `json:"name"`
			Scope string `json:"scope"`
			Days  int    `json:"days"`
		}{Scope: "all", Days: 90}
		if err := body(r, &in); err != nil {
			return nil, err
		}
		in.Name = strings.TrimSpace(in.Name)
		switch {
		case in.Name == "" || len(in.Name) > 60:
			return nil, problem("Give the key a name of up to 60 characters, such as whose assistant it is for.")
		case in.Scope != "all" && in.Scope != "numbers":
			return nil, problem("Choose all or numbers.")
		case in.Days < 1 || in.Days > maxKeyLife:
			return nil, problem("A key can last from 1 to 365 days.")
		}
		id, secret := strings.ToLower(rand.Text()[:10]), rand.Text()
		hash := sha256.Sum256([]byte(secret))
		_, err := c.Pool.Exec(ctx, "INSERT INTO assistant_keys (id, hash, name, scope, created_by, expires_at) VALUES ($1,$2,$3,$4,$5,$6)", id, hash[:], in.Name, in.Scope, who(ctx).Name, time.Now().AddDate(0, 0, in.Days))
		return map[string]string{"id": id, "key": keyStart + id + "_" + secret}, err
	})
	// A new secret for the same key; the old one stops at once.
	handle("POST /dashboard/api/keys/{id}/rotate", func(ctx context.Context, r *http.Request) (any, error) {
		id, secret := r.PathValue("id"), rand.Text()
		hash := sha256.Sum256([]byte(secret))
		tag, err := c.Pool.Exec(ctx, "UPDATE assistant_keys SET hash = $2, last_used = NULL WHERE id = $1 AND revoked_at IS NULL AND expires_at > now()", id, hash[:])
		if err == nil && tag.RowsAffected() == 0 {
			err = problem("That key has ended. Make a new one.")
		}
		return map[string]string{"id": id, "key": keyStart + id + "_" + secret}, err
	})
	handle("POST /dashboard/api/keys/{id}/cancel", func(ctx context.Context, r *http.Request) (any, error) {
		_, err := c.Pool.Exec(ctx, "UPDATE assistant_keys SET revoked_at = now(), revoked_by = $2 WHERE id = $1 AND revoked_at IS NULL", r.PathValue("id"), who(ctx).Name)
		return map[string]bool{"ok": true}, err
	})
}
