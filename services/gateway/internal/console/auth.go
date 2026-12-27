package console

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Who may do what. People sign in with an email and password and hold one role:
//
//	admin    everything, including people, teams, budgets and keys
//	builder  prompts, evals and experiments; sees the rest
//	viewer   sees everything, changes nothing
//	team     sees one team's own spend, requests and settings, and writes new
//	         versions of its own prompts
//
// CONSOLE_PASSWORD, with the name "admin", always works as an admin. It is how
// the first person gets in, how scripts call, and the way back if every admin is
// locked out. Assistants cannot use it: they have keys of their own, in keys.go.
type user struct {
	ID, Email, Name, Role string
	TeamID, Team          string // for the team role
	MustChange            bool
	Scope                 string // what an assistant's key opens; see keys.go
}

const (
	cookieName  = "tomato_session"
	sessionLife = 12 * time.Hour
	minPassword = 10
	rounds      = 600_000 // PBKDF2-SHA256, as OWASP recommends; costs time but no memory
	maxLogins   = 8       // wrong passwords for one name from one address
	tryWindow   = 15 * time.Minute
)

var (
	judge   = user{Email: "judge", Name: "Judge", Role: "viewer"} // shared, so it has no password to change
	owner   = user{Email: "admin", Name: "Platform admin", Role: "admin"}
	roles   = []string{"admin", "builder", "viewer", "team"}
	email   = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)
	hashing = make(chan struct{}, 2) // so a flood of logins cannot take every core
)

type userKey struct{}

func who(ctx context.Context) user {
	u, _ := ctx.Value(userKey{}).(user)
	return u
}

// may is the whole permission table. Anything not listed is refused.
func (u user) may(method, path string) bool {
	path = strings.TrimPrefix(path, "/dashboard/")
	first := path
	if p, rest, ok := strings.Cut(path, "/"); ok && p == "api" {
		first, _, _ = strings.Cut(rest, "/")
	}
	if u.Role == "assistant" {
		return first == "mcp"
	}
	if !slices.Contains(roles, u.Role) {
		return false
	}
	if first == "me" { // one's own name and password
		return true
	}
	if u.Role == "admin" {
		return true
	}
	read := method == http.MethodGet
	switch first {
	case "overview", "traces", "teams":
		return read
	case "prompts":
		return read || u.Role == "builder" || u.Role == "team" && method == http.MethodPost && strings.HasSuffix(path, "/versions") // of their own; see mayEdit
	case "datasets", "runs", "experiments":
		return u.Role == "builder" || read && u.Role == "viewer"
	case "mcp":
		return u.Role == "builder" || u.Role == "viewer"
	case "ledger": // every team's spending
		return read && u.Role != "team"
	}
	return false
}

func hashPassword(pw string, salt []byte, n int) []byte {
	hashing <- struct{}{}
	defer func() { <-hashing }()
	k, _ := pbkdf2.Key(sha256.New, pw, salt, n, 32)
	return k
}

func newHash(pw string) string {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	e := base64.RawStdEncoding.EncodeToString
	return fmt.Sprintf("pbkdf2$%d$%s$%s", rounds, e(salt), e(hashPassword(pw, salt, rounds)))
}

func checkHash(stored, pw string) bool {
	p := strings.Split(stored, "$")
	if len(p) != 4 {
		hashPassword(pw, make([]byte, 16), rounds) // as slow for a name nobody has
		return false
	}
	n, _ := strconv.Atoi(p[1])
	salt, _ := base64.RawStdEncoding.DecodeString(p[2])
	want, _ := base64.RawStdEncoding.DecodeString(p[3])
	return n > 0 && len(want) == 32 && subtle.ConstantTimeCompare(hashPassword(pw, salt, n), want) == 1
}

func (c *Console) isOwner(pw string) bool {
	return subtle.ConstantTimeCompare([]byte(pw), []byte(c.Password)) == 1
}

// identify finds who is asking, from a session cookie or the platform password.
func (c *Console) identify(r *http.Request) (user, bool) {
	if r.Header.Get("Authorization") != "" {
		_, pass, basic := r.BasicAuth()
		if !basic {
			pass, _ = strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		}
		if r.URL.Path == "/dashboard/mcp" {
			u, ok := c.assistant(r.Context(), pass)
			if !ok {
				time.Sleep(300 * time.Millisecond)
			}
			return u, ok
		}
		if c.isOwner(pass) {
			return owner, true
		}
		time.Sleep(300 * time.Millisecond) // slows guessing
		return user{}, false
	}
	ck, err := r.Cookie(cookieName)
	if err != nil {
		return user{}, false
	}
	id := sha256.Sum256([]byte(ck.Value))
	u := user{}
	var userID *string
	var demo bool
	err = c.Pool.QueryRow(r.Context(), `SELECT s.user_id::text, coalesce(u.email, ''), coalesce(u.name, ''), coalesce(u.role, ''), coalesce(u.team_id::text, ''), coalesce(t.slug, ''), coalesce(u.must_change, false), s.demo
		FROM console_sessions s LEFT JOIN console_users u ON u.id = s.user_id LEFT JOIN teams t ON t.id = u.team_id
		WHERE s.id = $1 AND s.expires_at > now() AND u.disabled_at IS NULL`, id[:]).Scan(&userID, &u.Email, &u.Name, &u.Role, &u.TeamID, &u.Team, &u.MustChange, &demo)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			slog.Error("session lookup", "err", err)
		}
		return user{}, false
	}
	if demo {
		return judge, c.Demo != ""
	}
	if userID == nil { // signed in with the platform password
		return owner, true
	}
	u.ID = *userID
	return u, true
}

// guard lets a request through only if its sender may make it.
func (c *Console) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		// The browser sends the cookie by itself, so other sites must not be able
		// to make it act.
		if site := r.Header.Get("Sec-Fetch-Site"); r.Method != http.MethodGet && site != "" && site != "same-origin" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		open := !strings.HasPrefix(r.URL.Path, "/dashboard/api/") && (r.URL.Path != "/dashboard/mcp" || r.Method == http.MethodGet) // the page itself holds no data
		if open || r.URL.Path == "/dashboard/api/login" {
			next.ServeHTTP(w, r)
			return
		}
		u, ok := c.identify(r)
		if !ok {
			msg := "Sign in to continue."
			if r.URL.Path == "/dashboard/mcp" {
				msg = "This needs an assistant key. An admin can make one in the dashboard, under Assistants."
			}
			refuse(w, http.StatusUnauthorized, msg)
			return
		}
		if !u.may(r.Method, r.URL.Path) {
			refuse(w, http.StatusForbidden, "Your role does not allow this. Ask an admin.")
			return
		}
		if u.MustChange && !strings.HasPrefix(r.URL.Path, "/dashboard/api/me") {
			refuse(w, http.StatusForbidden, "Choose your own password first.")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey{}, u)))
	})
}

func refuse(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// caller is the address the nearest proxy saw; earlier entries can be made up.
func caller(r *http.Request) string {
	if f := r.Header.Get("X-Forwarded-For"); f != "" {
		return strings.TrimSpace(f[strings.LastIndex(f, ",")+1:])
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	return host
}

func (c *Console) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil || in.Password == "" || len(in.Password) > 200 {
		refuse(w, http.StatusUnprocessableEntity, "Enter your email and password.")
		return
	}
	name := strings.ToLower(strings.TrimSpace(in.Email))
	sum := sha256.Sum256([]byte(name + "\x00" + caller(r)))
	tries := fmt.Sprintf("login:%x", sum[:12])
	n, err := c.Redis.Incr(r.Context(), tries).Result()
	if err != nil {
		refuse(w, http.StatusServiceUnavailable, "Signing in is not possible just now. Try again in a moment.")
		return
	}
	if n == 1 {
		c.Redis.Expire(r.Context(), tries, tryWindow)
	}
	if n > maxLogins {
		refuse(w, http.StatusTooManyRequests, "Too many wrong passwords. Try again in 15 minutes.")
		return
	}
	var id *string
	good := false
	demo := name == judge.Email && c.Demo != ""
	if demo {
		good = subtle.ConstantTimeCompare([]byte(in.Password), []byte(c.Demo)) == 1
	} else if name == owner.Email {
		if good = c.isOwner(in.Password); !good {
			time.Sleep(300 * time.Millisecond)
		}
	} else {
		var found, hash string
		err := c.Pool.QueryRow(r.Context(), "SELECT id::text, password FROM console_users WHERE email = $1 AND disabled_at IS NULL", name).Scan(&found, &hash)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			reply(w, nil, err)
			return
		}
		good = checkHash(hash, in.Password)
		id = &found
	}
	if !good {
		refuse(w, http.StatusUnauthorized, "That email and password do not match.")
		return
	}
	c.Redis.Del(r.Context(), tries)
	secret := rand.Text() + rand.Text()
	hashed := sha256.Sum256([]byte(secret))
	if _, err := c.Pool.Exec(r.Context(), "INSERT INTO console_sessions (id, user_id, expires_at, demo) VALUES ($1, $2::uuid, $3, $4)", hashed[:], id, time.Now().Add(sessionLife), demo); err != nil {
		reply(w, nil, err)
		return
	}
	if id != nil {
		_, _ = c.Pool.Exec(r.Context(), "UPDATE console_users SET last_login = now() WHERE id = $1", *id)
	}
	c.setCookie(w, r, secret, int(sessionLife.Seconds()))
	reply(w, map[string]bool{"ok": true}, nil)
}

func (c *Console) setCookie(w http.ResponseWriter, r *http.Request, value string, age int) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: value, Path: "/dashboard/", MaxAge: age, HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"})
}

func (c *Console) logout(w http.ResponseWriter, r *http.Request) {
	if ck, err := r.Cookie(cookieName); err == nil {
		id := sha256.Sum256([]byte(ck.Value))
		_, _ = c.Pool.Exec(r.Context(), "DELETE FROM console_sessions WHERE id = $1", id[:])
	}
	c.setCookie(w, r, "", -1)
	reply(w, map[string]bool{"ok": true}, nil)
}

func (c *Console) authRoutes(mux *http.ServeMux, handle func(string, func(context.Context, *http.Request) (any, error))) {
	mux.HandleFunc("POST /dashboard/api/login", c.login)
	mux.HandleFunc("POST /dashboard/api/me/logout", c.logout)
	handle("GET /dashboard/api/me", func(ctx context.Context, _ *http.Request) (any, error) {
		u := who(ctx)
		can := []string{}
		for _, area := range []string{"people", "teams", "prompts", "runs", "experiments", "keys"} {
			if u.may(http.MethodPost, "/dashboard/api/"+area) {
				can = append(can, area)
			}
		}
		if u.Role == "team" {
			can = append(can, "own prompts")
		}
		sees := []string{}
		for _, area := range []string{"overview", "traces", "teams", "prompts", "runs", "experiments", "people"} {
			if u.may(http.MethodGet, "/dashboard/api/"+area) {
				sees = append(sees, area)
			}
		}
		if u.may(http.MethodPost, "/dashboard/mcp") {
			sees = append(sees, "mcp")
		}
		return map[string]any{"email": u.Email, "name": u.Name, "role": u.Role, "team": u.Team, "must_change": u.MustChange, "own_password": u.ID != "", "can": can, "sees": sees, "agent": c.Agent}, nil
	})
	handle("POST /dashboard/api/me/password", c.changePassword)
	handle("GET /dashboard/api/people", func(ctx context.Context, _ *http.Request) (any, error) {
		return c.rows(ctx, `SELECT u.id::text, u.email, u.name, u.role, t.slug AS team, u.must_change, u.disabled_at, u.last_login, u.created_at
			FROM console_users u LEFT JOIN teams t ON t.id = u.team_id ORDER BY u.disabled_at IS NOT NULL, u.name`)
	})
	handle("POST /dashboard/api/people", c.addPerson)
	handle("PUT /dashboard/api/people/{id}", c.editPerson)
	handle("POST /dashboard/api/people/{id}/reset", c.resetPerson)
}

func goodPassword(pw string) error {
	if len([]rune(pw)) < minPassword || len(pw) > 200 {
		return problem(fmt.Sprintf("Use at least %d characters.", minPassword))
	}
	return nil
}

func (c *Console) changePassword(ctx context.Context, r *http.Request) (any, error) {
	var in struct {
		Old string `json:"old"`
		New string `json:"new"`
	}
	if err := body(r, &in); err != nil {
		return nil, err
	}
	u := who(ctx)
	if u.ID == "" {
		return nil, problem("The platform password is set where the platform is hosted, as CONSOLE_PASSWORD.")
	}
	if err := goodPassword(in.New); err != nil {
		return nil, err
	}
	var hash string
	if err := c.Pool.QueryRow(ctx, "SELECT password FROM console_users WHERE id = $1", u.ID).Scan(&hash); err != nil {
		return nil, err
	}
	if !checkHash(hash, in.Old) {
		return nil, problem("Your current password is not right.")
	}
	if in.New == in.Old {
		return nil, problem("Choose a password you have not used here before.")
	}
	keep := [32]byte{}
	if ck, err := r.Cookie(cookieName); err == nil {
		keep = sha256.Sum256([]byte(ck.Value))
	}
	if _, err := c.Pool.Exec(ctx, "UPDATE console_users SET password = $2, must_change = false WHERE id = $1", u.ID, newHash(in.New)); err != nil {
		return nil, err
	}
	// Anyone else signed in as this person is out.
	_, err := c.Pool.Exec(ctx, "DELETE FROM console_sessions WHERE user_id = $1 AND id <> $2", u.ID, keep[:])
	return map[string]bool{"ok": true}, err
}

type person struct {
	Name    string `json:"name"`
	Email   string `json:"email"`
	Role    string `json:"role"`
	Team    string `json:"team"`
	Enabled *bool  `json:"enabled"`
}

func (c *Console) checkPerson(ctx context.Context, p *person) (team *string, err error) {
	p.Email, p.Name = strings.ToLower(strings.TrimSpace(p.Email)), strings.TrimSpace(p.Name)
	switch {
	case !email.MatchString(p.Email) || len(p.Email) > 200:
		return nil, problem("Enter a full email address.")
	case p.Name == "" || len(p.Name) > 100:
		return nil, problem("Enter a name.")
	case !slices.Contains(roles, p.Role):
		return nil, problem("Choose a role.")
	case p.Role != "team":
		return nil, nil
	}
	var id string
	if err := c.Pool.QueryRow(ctx, "SELECT id::text FROM teams WHERE slug = $1", strings.TrimSpace(p.Team)).Scan(&id); errors.Is(err, pgx.ErrNoRows) {
		return nil, problem("A team member needs a team. There is no team with that name.")
	} else if err != nil {
		return nil, err
	}
	return &id, nil
}

func emailTaken(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return problem("Someone already signs in with that email.")
	}
	return err
}

func (c *Console) addPerson(ctx context.Context, r *http.Request) (any, error) {
	var in person
	if err := body(r, &in); err != nil {
		return nil, err
	}
	team, err := c.checkPerson(ctx, &in)
	if err != nil {
		return nil, err
	}
	first := rand.Text()[:14]
	_, err = c.Pool.Exec(ctx, "INSERT INTO console_users (email, name, role, team_id, password, must_change) VALUES ($1,$2,$3,$4::uuid,$5,true)", in.Email, in.Name, in.Role, team, newHash(first))
	return map[string]string{"email": in.Email, "password": first}, emailTaken(err)
}

func (c *Console) editPerson(ctx context.Context, r *http.Request) (any, error) {
	var in person
	if err := body(r, &in); err != nil {
		return nil, err
	}
	id := r.PathValue("id")
	if !uuid.MatchString(id) {
		return nil, problem("There is no such person.")
	}
	if id == who(ctx).ID && (in.Role != "admin" || in.Enabled != nil && !*in.Enabled) {
		return nil, problem("You cannot take away your own access. Ask another admin.")
	}
	team, err := c.checkPerson(ctx, &in)
	if err != nil {
		return nil, err
	}
	tag, err := c.Pool.Exec(ctx, `UPDATE console_users SET email=$2, name=$3, role=$4, team_id=$5::uuid,
		disabled_at = CASE WHEN $6 THEN NULL ELSE coalesce(disabled_at, now()) END WHERE id=$1`, id, in.Email, in.Name, in.Role, team, in.Enabled == nil || *in.Enabled)
	if err != nil {
		return nil, emailTaken(err)
	}
	if tag.RowsAffected() == 0 {
		return nil, problem("There is no such person.")
	}
	return map[string]bool{"ok": true}, nil // the role is read afresh on every request
}

func (c *Console) resetPerson(ctx context.Context, r *http.Request) (any, error) {
	id := r.PathValue("id")
	if !uuid.MatchString(id) {
		return nil, problem("There is no such person.")
	}
	first := rand.Text()[:14]
	var addr string
	err := c.Pool.QueryRow(ctx, "UPDATE console_users SET password = $2, must_change = true WHERE id = $1 RETURNING email", id, newHash(first)).Scan(&addr)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, problem("There is no such person.")
	}
	if err == nil {
		_, err = c.Pool.Exec(ctx, "DELETE FROM console_sessions WHERE user_id = $1", id)
	}
	return map[string]string{"email": addr, "password": first}, err
}
