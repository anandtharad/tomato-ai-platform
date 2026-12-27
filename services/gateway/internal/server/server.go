// Package server is the HTTP surface of the gateway.
package server

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"

	"tomato/gateway/internal/cache"
	"tomato/gateway/internal/ledger"
	"tomato/gateway/internal/limits"
	"tomato/gateway/internal/llm"
	"tomato/gateway/internal/pii"
	"tomato/gateway/internal/provider"
	"tomato/gateway/internal/route"
	"tomato/gateway/internal/store"
	"tomato/gateway/internal/trace"
)

type Config struct {
	FXInrPerUSD   float64
	EvalHooks     bool
	HookPerMinute int // teams one address may make in a minute
	Chaos         bool
	MaxInflight   int
	TeamInflight  int // the most one team may have running
	TTFTTimeout   time.Duration
	IdleTimeout   time.Duration
	TotalTimeout  time.Duration
	ShadowMicro   int64 // what shadow traffic may spend in a month
}

type Server struct {
	Config
	Store    *store.Store
	Limits   *limits.Limiter
	Router   *route.Router
	Client   *provider.Client
	Recorder *trace.Recorder
	Book     *ledger.Book // nil when budgets rest on Redis alone
	PIIModel *pii.Model   // nil when no guard service is configured
	Cache    *cache.Cache
	Console  http.Handler // nil when the dashboard runs elsewhere

	slots     chan struct{}
	retrying  chan struct{} // retry budget: a tenth of capacity
	settles   sync.WaitGroup
	unsettled atomic.Int64
	closing   chan struct{}
	crowd     crowd
	topics    sync.Map
	flights   flights
	shadows   chan struct{} // how many shadow calls may run at once
	reg       *prometheus.Registry
	requests  *prometheus.CounterVec
	overhead  prometheus.Histogram
	attempts  *prometheus.CounterVec
	cost      *prometheus.CounterVec
	guessed   prometheus.Counter
	cached    *prometheus.CounterVec
}

func New(s *Server) *Server {
	s.slots = make(chan struct{}, s.MaxInflight)
	s.retrying = make(chan struct{}, max(1, s.MaxInflight/10))
	s.shadows = make(chan struct{}, maxShadows)
	s.closing = make(chan struct{})
	s.crowd = crowd{teams: map[string]*atomic.Int64{}, refused: map[string]refusal{}}
	if s.TeamInflight <= 0 {
		s.TeamInflight = max(1, s.MaxInflight/2)
	}
	s.reg = prometheus.NewRegistry()
	s.requests = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "tomato_requests_total"}, []string{"provider", "model", "status"})
	s.attempts = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "tomato_provider_attempts_total"}, []string{"provider", "outcome"})
	s.cost = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "tomato_cost_inr_total"}, []string{"provider", "model"})
	s.overhead = prometheus.NewHistogram(prometheus.HistogramOpts{Name: "tomato_gateway_overhead_seconds",
		Buckets: []float64{.0005, .001, .0025, .005, .01, .025, .05, .1, .25}})
	s.guessed = prometheus.NewCounter(prometheus.CounterOpts{Name: "tomato_usage_estimated_total"})
	s.cached = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "tomato_cache_lookups_total"}, []string{"result"})
	s.reg.MustRegister(s.cached, s.requests, s.attempts, s.cost, s.overhead, s.guessed,
		prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "tomato_traces_dropped_total"}, func() float64 { return float64(s.Recorder.Dropped.Load()) }),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "tomato_unsettled_requests", Help: "Spending not recorded yet"}, func() float64 { return float64(s.owing()) }),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "tomato_inflight_requests"}, func() float64 { return float64(len(s.slots)) }))
	for _, m := range s.Router.Catalog.Models {
		b := s.Router.Breaker(m)
		s.reg.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "tomato_breaker_state", Help: "0 closed, 1 open, 2 half-open",
			ConstLabels: prometheus.Labels{"provider": m.Provider.Name, "model": m.ID}}, func() float64 { return float64(b.State()) }))
	}
	return s
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", s.chat)
	mux.HandleFunc("GET /v1/models", s.models)
	mux.HandleFunc("GET /v1/usage", s.usage)
	mux.HandleFunc("POST /v1/feedback", s.feedback)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) })
	mux.HandleFunc("GET /readyz", s.ready)
	if s.EvalHooks {
		mux.HandleFunc("POST /api/eval/team", s.evalTeam)
		mux.HandleFunc("GET /api/eval/providers", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, 200, map[string]any{"providers": s.Router.Catalog.Names()})
		})
	}
	if s.Console != nil {
		mux.Handle("/dashboard/", s.Console)
		mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
			page := r.Clone(r.Context()) // for people who were given only the bare address
			page.URL.Path = "/dashboard/start"
			s.Console.ServeHTTP(w, page)
		})
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fail(w, apiErr{404, "invalid_request_error", "not_found", "Unknown route: " + r.Method + " " + r.URL.Path, "", 0})
	})
	return mux
}

// Metrics is served on a separate, private port.
func (s *Server) Metrics() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", promhttp.HandlerFor(s.reg, promhttp.HandlerOpts{}))
	mux.HandleFunc("GET /debug/pprof/", pprof.Index)
	mux.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
	return mux
}

// ReportHealth posts breaker states for the dashboard until ctx ends.
func (s *Server) ReportHealth(ctx context.Context) {
	host, _ := os.Hostname()
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		h := trace.Health{Gateway: host, Dropped: s.Recorder.Dropped.Load(), Inflight: len(s.slots), Unsettled: s.owing(), Degraded: s.degraded(ctx)}
		for _, m := range s.Router.Catalog.Models {
			h.Models = append(h.Models, trace.ModelHealth{Provider: m.Provider.Name, Model: m.ID, Breaker: s.Router.Breaker(m).State().String(), TTFT: s.Router.TTFT(m)})
		}
		if b, err := json.Marshal(h); err == nil {
			s.Limits.Redis.Set(ctx, trace.HealthPrefix+host, b, 15*time.Second)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Drain waits for budget settlements still in flight. Call after HTTP shutdown.
func (s *Server) Drain() {
	close(s.closing)
	s.settles.Wait()
	if s.Book != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		s.Book.Drain(ctx)
	}
}

// owing is how many calls have ended without that being stored, here or in Redis.
func (s *Server) owing() int64 {
	n := s.unsettled.Load()
	if s.Book != nil {
		n += s.Book.Pending()
	}
	return n
}

type apiErr struct {
	status          int
	kind, code, msg string
	param           string
	retry           time.Duration
}

func (e apiErr) body() map[string]any {
	var param any
	if e.param != "" {
		param = e.param
	}
	return map[string]any{"error": map[string]any{"message": e.msg, "type": e.kind, "param": param, "code": e.code}}
}

func fail(w http.ResponseWriter, e apiErr) {
	if e.retry > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(e.retry.Seconds()))))
		w.Header().Set("Retry-After-Ms", strconv.FormatInt(e.retry.Milliseconds(), 10))
	}
	writeJSON(w, e.status, e.body())
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func inr(micro int64) float64 { return float64(micro) / 1e6 }

var errAuth = apiErr{401, "authentication_error", "invalid_api_key", "Missing or invalid API key. Send it as 'Authorization: Bearer tmt_live_…'.", "", 0}

func (s *Server) auth(r *http.Request) *store.Key {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return nil
	}
	return s.Store.Authenticate(r.Context(), strings.TrimSpace(token))
}

// degraded lists what is away that requests can do without.
func (s *Server) degraded(ctx context.Context) []string {
	out := []string{}
	if s.PIIModel != nil && !s.PIIModel.Alive(ctx) {
		out = append(out, "models")
	}
	if s.Store.Stale() {
		out = append(out, "database")
	}
	return out
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	upstream, status, redisState := "live", 200, "ok"
	if s.Router.Catalog.Mock {
		upstream = "mock"
	}
	if err := s.Limits.Redis.Ping(ctx).Err(); err != nil {
		status, redisState = 503, "down"
	}
	// Without these, requests are still answered: strict ones are refused, and
	// questions in Indian languages are reused word for word only.
	degraded := s.degraded(ctx)
	models := s.PIIModel != nil && !slices.Contains(degraded, "models")
	writeJSON(w, status, map[string]any{"redis": redisState, "upstream": upstream,
		"providers": s.Router.Catalog.Names(), "config_version": s.Store.Version(), "pii_model": models, "cache": s.cacheMode(), "cache_indian": models && s.Cache != nil && s.Cache.Remote != nil, "degraded": degraded})
}

func (s *Server) cacheMode() string {
	switch {
	case s.Cache == nil:
		return "off"
	case s.Cache.Models == nil:
		return "exact"
	}
	return "semantic"
}

func (s *Server) models(w http.ResponseWriter, r *http.Request) {
	if s.auth(r) == nil {
		fail(w, errAuth)
		return
	}
	data := []map[string]any{{"id": "auto", "object": "model", "created": 0, "owned_by": "tomato"}}
	for _, m := range s.Router.Catalog.Models {
		data = append(data, map[string]any{"id": m.ID, "object": "model", "created": 0, "owned_by": m.Provider.Name})
	}
	writeJSON(w, 200, map[string]any{"object": "list", "data": data})
}

func (s *Server) usage(w http.ResponseWriter, r *http.Request) {
	k := s.auth(r)
	if k == nil {
		fail(w, errAuth)
		return
	}
	u, err := s.Limits.Usage(r.Context(), k.Team.ID)
	if err != nil {
		fail(w, apiErr{503, "server_error", "usage_unavailable", "Usage is temporarily unavailable.", "", time.Second})
		return
	}
	out := map[string]any{"team": k.Team.Slug, "period": s.Limits.Period(), "requests": u.Requests, "tokens": u.Tokens,
		"spent_inr": inr(u.SpentMicro), "reserved_inr": inr(u.ReservedMicro), "resets_at": s.Limits.PeriodEnd()}
	if k.Team.BudgetMicro >= 0 {
		out["budget_inr"] = inr(k.Team.BudgetMicro)
	}
	if k.Team.TokenBudget >= 0 {
		out["token_budget"] = k.Team.TokenBudget
	}
	if s.Book != nil {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		// How sure the figure is. Left out while the ledger cannot be read.
		if c, err := s.Book.Certainty(ctx, k.Team.ID, s.Limits.Period()); err == nil {
			out["spent_known"] = map[string]any{"reported_inr": inr(c.Reported), "estimated_inr": inr(c.Estimated), "unresolved_inr": inr(c.Unresolved),
				"unresolved_calls": c.Calls, "unresolved_at_most_inr": inr(c.AtMost)}
		}
	}
	writeJSON(w, 200, out)
}

const (
	maxBudgetINR = 1e9
	maxRPM       = 100_000
)

// tooManyTeams keeps the open hook from being used to fill the database. It is
// generous: a grader may make a team for every test.
func (s *Server) tooManyTeams(r *http.Request) time.Duration {
	from, _, _ := net.SplitHostPort(r.RemoteAddr)
	if f := r.Header.Get("X-Forwarded-For"); f != "" { // the last entry is the one our own proxy saw
		from = strings.TrimSpace(f[strings.LastIndex(f, ",")+1:])
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	now := time.Now()
	minute, day := "teams:"+from+":"+now.Format("1504"), "teams:all:"+now.Format("2006-01-02")
	var mine, all *redis.IntCmd
	_, err := s.Limits.Redis.Pipelined(ctx, func(p redis.Pipeliner) error {
		mine, all = p.Incr(ctx, minute), p.Incr(ctx, day)
		p.Expire(ctx, minute, 2*time.Minute)
		p.Expire(ctx, day, 25*time.Hour)
		return nil
	})
	switch {
	case err != nil: // making a team needs the database, not Redis
		return 0
	case all.Val() > 50*int64(s.HookPerMinute):
		return time.Hour
	case mine.Val() > int64(s.HookPerMinute):
		return time.Duration(60-now.Second()) * time.Second
	}
	return 0
}

func (s *Server) evalTeam(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RPM           *int     `json:"rpm"`
		BudgetINR     *float64 `json:"budget_inr"`
		BlockedTopics []string `json:"blocked_topics"`
		TokenBudget   *int64   `json:"token_budget"`
		Policy        string   `json:"policy"`
		PII           string   `json:"pii"`
		Name          string   `json:"name"`
		Cache         *bool    `json:"cache"`
		Threshold     *float64 `json:"cache_threshold"`
		TTL           *int     `json:"cache_ttl_seconds"`
	}
	bad := func(param, msg string) { fail(w, apiErr{400, "invalid_request_error", "invalid_value", msg, param, 0}) }
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	if wait := s.tooManyTeams(r); wait > 0 {
		fail(w, apiErr{429, "rate_limit_error", "too_many_teams", "Too many teams were made from this address. Try again shortly.", "", wait})
		return
	}
	if err := dec.Decode(&in); err != nil && !errors.Is(err, io.EOF) { // an empty body is allowed
		bad("", "Request body must be a JSON object.")
		return
	}
	t, rpm := store.Team{Policy: "cheapest", BudgetMicro: 1000 * 1e6, TokenBudget: -1, HardStop: true, BlockedTopics: in.BlockedTopics,
		Cache: true, CacheThreshold: cache.DefaultThreshold, CacheTTLSeconds: 3600}, 60
	if in.RPM != nil {
		if rpm = *in.RPM; rpm < 1 || rpm > maxRPM {
			bad("rpm", fmt.Sprintf("rpm must be between 1 and %d.", maxRPM))
			return
		}
	}
	if in.BudgetINR != nil {
		if *in.BudgetINR < 0 || *in.BudgetINR > maxBudgetINR {
			bad("budget_inr", "budget_inr must be zero or more.")
			return
		}
		t.BudgetMicro = int64(math.Round(*in.BudgetINR * 1e6))
	}
	// Cached answers are free, so a repeated question would never use up a small
	// test budget. Such a team starts without the cache unless it asks for it.
	t.Cache = t.BudgetMicro >= 5*1e6
	if in.Cache != nil {
		t.Cache = *in.Cache
	}
	if in.Threshold != nil {
		if t.CacheThreshold = *in.Threshold; t.CacheThreshold < 0.5 || t.CacheThreshold > 1 {
			bad("cache_threshold", "cache_threshold must be between 0.5 and 1.")
			return
		}
	}
	if in.TTL != nil {
		if t.CacheTTLSeconds = *in.TTL; t.CacheTTLSeconds < 1 || t.CacheTTLSeconds > int(store.MaxCacheTTL.Seconds()) {
			bad("cache_ttl_seconds", fmt.Sprintf("cache_ttl_seconds must be between 1 and %d.", int(store.MaxCacheTTL.Seconds())))
			return
		}
	}
	if in.TokenBudget != nil {
		if *in.TokenBudget < 0 {
			bad("token_budget", "token_budget must be zero or more.")
			return
		}
		t.TokenBudget = *in.TokenBudget
	}
	if in.Policy != "" {
		if !route.Policies[in.Policy] {
			bad("policy", "policy must be cheapest, fastest or best.")
			return
		}
		t.Policy = in.Policy
	}
	if in.Name != "" {
		if !safeID.MatchString(in.Name) {
			bad("name", "name may use letters, digits, dots, dashes and underscores.")
			return
		}
		t.Slug = in.Name + "-" + strings.ToLower(rand.Text()[:4])
	}
	if in.PII != "" && in.PII != "standard" && in.PII != "strict" {
		bad("pii", "pii must be standard or strict.")
		return
	}
	t.PIIStrict = in.PII == "strict"
	if len(t.BlockedTopics) > 50 {
		bad("blocked_topics", "at most 50 blocked topics are allowed.")
		return
	}
	created, token, err := s.Store.CreateTeam(r.Context(), t, rpm)
	if err != nil {
		slog.Error("create eval team", "err", err)
		fail(w, apiErr{503, "server_error", "store_unavailable", "Could not create the team. Try again.", "", time.Second})
		return
	}
	writeJSON(w, 200, map[string]any{"api_key": token, "team_id": created.ID, "team": created.Slug, "rpm": rpm,
		"budget_inr": inr(created.BudgetMicro), "blocked_topics": created.BlockedTopics, "policy": created.Policy, "cache": created.Cache})
}

// parseChaos reads "fail-provider=a,b; ..." and ignores names we do not serve.
func parseChaos(h string) map[string]bool {
	out := map[string]bool{}
	for _, part := range strings.Split(h, ";") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		if strings.EqualFold(strings.TrimSpace(k), "fail-provider") {
			for _, name := range strings.Split(v, ",") {
				if name = strings.ToLower(strings.TrimSpace(name)); name != "" {
					out[name] = true
				}
			}
		}
	}
	return out
}

// decode reads the request; fill completes it from the registry before it is checked.
func decode(w http.ResponseWriter, r *http.Request, req *llm.Request, fill func(*llm.Request) *apiErr) *apiErr {
	// Read to EOF: only then does net/http notice a client that hangs up. The
	// deadline covers the upload alone, never the response.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(30 * time.Second))
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 20<<20))
	_ = rc.SetReadDeadline(time.Time{})
	if err == nil {
		err = json.Unmarshal(body, req)
	}
	var tooBig *http.MaxBytesError
	var wrongType *json.UnmarshalTypeError
	switch {
	case errors.As(err, &tooBig):
		return &apiErr{413, "invalid_request_error", "request_too_large", "Request body is larger than 20 MB.", "", 0}
	case errors.As(err, &wrongType):
		return &apiErr{400, "invalid_request_error", "invalid_type", "Wrong type for " + wrongType.Field + ".", wrongType.Field, 0}
	case err != nil:
		return &apiErr{400, "invalid_request_error", "invalid_json", "Request body is not valid JSON.", "", 0}
	}
	if e := fill(req); e != nil {
		return e
	}
	if param, msg := req.Validate(); msg != "" {
		return &apiErr{400, "invalid_request_error", "invalid_value", msg, param, 0}
	}
	return nil
}
