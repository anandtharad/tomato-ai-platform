package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"crypto/rand"

	"tomato/gateway/internal/cache"
	"tomato/gateway/internal/limits"
	"tomato/gateway/internal/llm"
	"tomato/gateway/internal/pii"
	"tomato/gateway/internal/prompt"
	"tomato/gateway/internal/provider"
	"tomato/gateway/internal/route"
	"tomato/gateway/internal/schema"
	"tomato/gateway/internal/store"
	"tomato/gateway/internal/trace"
)

const (
	quietInflight = 8 // up to this many requests at once, the cache may take its time
)

var safeID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	id := "req_" + rand.Text()
	w.Header().Set("X-Request-Id", id)
	if cid := r.Header.Get("X-Request-Id"); safeID.MatchString(cid) {
		w.Header().Set("X-Client-Request-Id", cid)
	}
	key := s.auth(r)
	if key == nil {
		fail(w, errAuth)
		return
	}
	// From here every request is recorded, refused ones too.
	rec := &trace.Record{RequestID: id, Time: start.UTC(), TeamID: key.Team.ID, Team: key.Team.Slug, KeyID: key.ID, Policy: key.Team.Policy,
		ConfigVersion: s.Store.Version()}
	var waited time.Duration // time spent on providers, not on us
	defer func() {
		rec.LatencyMs = time.Since(start).Milliseconds()
		if rec.OverheadUs == 0 {
			rec.OverheadUs = (time.Since(start) - waited).Microseconds()
		}
		s.overhead.Observe(float64(rec.OverheadUs) / 1e6)
		s.requests.WithLabelValues(rec.Provider, rec.Model, strconv.Itoa(rec.Status)).Inc()
		s.Recorder.Send(rec)
	}()
	reject := func(e apiErr) {
		rec.Status, rec.ErrorType = e.status, e.code
		fail(w, e)
	}
	if wait := s.crowd.wait(key.ID, key.RPM); wait > 0 {
		reject(overRate(w, key, wait))
		return
	}
	leave, ok := s.crowd.enter(key.Team.ID, s.TeamInflight)
	if !ok {
		reject(apiErr{429, "rate_limit_error", "too_many_at_once", fmt.Sprintf("Your team already has %d requests running, the most one team may have.", s.TeamInflight), "", time.Second})
		return
	}
	defer leave()
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		reject(apiErr{429, "rate_limit_error", "gateway_overloaded", "The gateway is at capacity. Retry shortly.", "", time.Second})
		return
	}
	var req llm.Request
	promptUsed := ""
	var scores prompt.Scores
	fill := func(q *llm.Request) *apiErr {
		if q.Tomato == nil || q.Tomato.Prompt == nil {
			return nil
		}
		ref := q.Tomato.Prompt
		label := ref.Label
		if label == "" {
			label = "production"
		}
		v, err := s.Store.Prompt(r.Context(), key.Team, ref.Slug, label, ref.Version)
		if err == nil {
			err = v.Apply(q, ref.Variables)
		}
		if err != nil {
			return &apiErr{400, "invalid_request_error", "invalid_prompt", err.Error(), "tomato.prompt", 0}
		}
		promptUsed = fmt.Sprintf("%s@%d", v.Slug, v.Version)
		scores = s.Store.Scores(v.Slug, v.Version)
		if ref.Version == 0 {
			promptUsed += " (" + label + ")"
		}
		w.Header().Set("X-Tomato-Prompt", promptUsed)
		return nil
	}
	if e := decode(w, r, &req, fill); e != nil {
		reject(*e)
		return
	}
	policy := key.Team.Policy
	for _, p := range []string{r.Header.Get("X-Tomato-Policy"), extPolicy(&req)} {
		if p == "" {
			continue
		}
		if !route.Policies[p] {
			reject(apiErr{400, "invalid_request_error", "invalid_policy", "Policy must be cheapest, fastest or best.", "tomato.policy", 0})
			return
		}
		policy = p
	}
	rec.Policy, rec.Stream, rec.Tools, rec.Prompt = policy, req.Stream, len(req.Tools) > 0, promptUsed
	// Everything after this line, traces included, sees placeholders only.
	vault := pii.NewVault()
	rec.Strict = key.Team.PIIStrict || (req.Tomato != nil && req.Tomato.PII == "strict")
	if rec.Strict {
		found, err := s.modelPII(r.Context(), &req)
		if err != nil {
			slog.Error("strict PII check failed", "request_id", id, "err", err)
			reject(apiErr{503, "server_error", "pii_check_unavailable", "Strict PII checking is unavailable, so the request was not sent.", "", 2 * time.Second})
			return
		}
		vault.Add(found)
	}
	if err := vault.RedactRequest(&req); err != nil {
		reject(apiErr{400, "invalid_request_error", "invalid_value", "messages could not be read", "messages", 0})
		return
	}
	checker, err := schema.For(req.ResponseFormat)
	if err != nil {
		reject(apiErr{400, "invalid_request_error", "invalid_json_schema", "The JSON schema could not be used: " + err.Error(), "response_format.json_schema.schema", 0})
		return
	}
	if !vault.Empty() {
		rec.PII = vault.Counts()
		w.Header().Set("X-Tomato-PII-Redacted", countList(rec.PII))
	}
	rec.Input, rec.Settings = traceInput(req.Messages), settings(&req)
	if req.Tomato != nil && safeID.MatchString(req.Tomato.ConversationID) {
		rec.ConversationID = req.Tomato.ConversationID
	}
	rec.RequestedModel = pii.NewVault().Redact(req.Model[:min(len(req.Model), 100)])
	restore := req.Tomato != nil && req.Tomato.RestorePII && !vault.Empty()

	if t := s.blockedTopic(key.Team.BlockedTopics, req.Messages); t != "" {
		reject(apiErr{403, "content_policy_violation", "blocked_topic", fmt.Sprintf("Your team's content policy blocks this topic: %s.", t), "messages", 0})
		return
	}
	plan, measured := s.Router.Plan(&req, policy, scores)
	if measured {
		rec.Ranked = "evals"
		w.Header().Set("X-Tomato-Ranked-By", rec.Ranked)
	}
	if len(plan) == 0 {
		reject(apiErr{400, "invalid_request_error", "unsupported_combination", "No configured model supports this combination of images, n, tools and response_format.", "", 0})
		return
	}
	if req.Tomato != nil && req.Tomato.Fallback != nil && !*req.Tomato.Fallback {
		if m := s.Router.Catalog.Find(req.Model); m == nil || plan[0] != m {
			reject(apiErr{400, "invalid_request_error", "model_unavailable", "With fallback off, model must be one this gateway serves and it must support the request.", "model", 0})
			return
		}
		plan = plan[:1]
	}
	trial := ""
	if plan, trial = s.assign(key.Team, &req, plan, rec); rec.Experiment != "" {
		w.Header().Set("X-Tomato-Experiment", rec.Experiment+":"+rec.Arm)
	}
	rec.Why.Models = s.options(plan, scores)
	chaos := map[string]bool{}
	if h := r.Header.Get("X-Tomato-Chaos"); s.Chaos && h != "" {
		chaos = parseChaos(h)
		rec.Chaos = pii.NewVault().Redact(h[:min(len(h), 200)])
	}

	dec, held, e := s.admit(r.Context(), w, key, id, &req, plan)
	if e != nil {
		reject(*e)
		return
	}
	bill := s.covering(r.Context(), held, dec)
	var tokens int
	defer func() {
		if bill.end(); bill.calls == 0 {
			bill.free(tokens)
		}
		if dec != nil {
			s.settle(key.Team.ID, *dec, id, bill.owed, max(tokens, bill.used)) // calls that came to nothing were paid for too
		}
	}()

	scope := policy + trial
	if rec.Strict { // an answer kept without the strict check must not be given out with it
		scope += "|strict"
	}
	remember, hit, question := s.lookup(r.Context(), w, key.Team, scope, &req, rec)
	if hit != nil {
		tokens = hit.Usage.TotalTokens // counted for the team, though nothing is spent
		sent := hit.Choices
		if restore {
			sent = restoreChoices(vault, sent)
		}
		s.replyFromCache(w, r, &req, hit, sent, rec, policy, start)
		return
	}

	upstream := r.Context()
	var fl *flight
	if question != "" {
		var lead bool
		if fl, lead = s.flights.join(question); lead {
			// Others may come to depend on this reply, so our caller hanging up
			// must not end it.
			defer s.flights.leave(question, fl)
			upstream = context.WithoutCancel(upstream)
		} else {
			done, used := s.watch(w, r, &req, fl, rec, policy, start, &waited, vault, restore)
			fl.unwatch()
			if done {
				tokens = used
				return
			}
			fl = nil // the shared reply failed, so ask for our own
		}
	}
	ctx, cancel := context.WithTimeout(upstream, s.TotalTimeout)
	defer cancel()
	if fl != nil {
		defer context.AfterFunc(r.Context(), func() {
			if fl.abandon() {
				cancel()
			}
		})()
	}
	// JSON cannot be repaired once sent, so a checked reply is held until it is right.
	whole := !req.Stream || checker != nil
	out := s.execute(ctx, &req, plan, chaos, rec, &waited, bill, whole)
	var prior llm.Usage
	var choices []llm.Choice
	if out.call != nil && whole {
		var problem string
		if out, choices, prior, problem = s.checked(ctx, &req, plan, chaos, rec, &waited, bill, checker, vault, out); problem != "" {
			tokens = prior.TotalTokens
			rec.PromptTokens, rec.CompletionTokens, rec.CostMicroINR = prior.PromptTokens, prior.CompletionTokens, bill.owed
			setAttemptHeaders(w, rec, policy)
			w.Header().Set("X-Tomato-Cost-Inr", strconv.FormatFloat(inr(bill.owed), 'f', -1, 64)) // refused, but paid for
			reject(apiErr{422, "invalid_response_error", "schema_validation_failed", "The model's reply did not match the JSON schema, even after one repair attempt:\n" + problem, "response_format", 0})
			return
		}
	}
	rec.Fallbacks = max(0, len(rec.Attempts)-1)
	if rec.SchemaRepaired && rec.Fallbacks > 0 {
		rec.Fallbacks-- // the repair call is not a fallback
	}
	setAttemptHeaders(w, rec, policy)
	if out.call == nil {
		rec.CostMicroINR = bill.owed
		if r.Context().Err() != nil {
			rec.Status, rec.ErrorType = 499, "client_closed_request"
			return
		}
		reject(finalError(out))
		return
	}
	c := out.call
	defer c.close()
	if fl != nil {
		if whole {
			fl.share(c.model, replayed(choices)...)
			u, _ := usageOf(c, &req)
			fl.share(c.model, llm.Chunk{Usage: &u})
			fl.land()
		} else {
			fl.share(c.model, c.early...)
			c.flight = fl
		}
	}
	rec.Provider, rec.Model, rec.TTFTMs = c.model.Provider.Name, c.model.ID, c.ttft.Milliseconds()
	overhead := time.Since(start) - waited
	w.Header().Set("X-Tomato-Provider", rec.Provider)
	w.Header().Set("X-Tomato-Model", rec.Model)
	w.Header().Set("X-Tomato-Overhead-Ms", fmt.Sprintf("%.2f", float64(overhead.Microseconds())/1000))

	account := func() llm.Usage {
		u, est := usageOf(c, &req)
		if est {
			s.guessed.Inc()
		}
		paid(rec, bill.add(c.model, u, est))
		u = addUsage(prior, u)
		tokens = u.TotalTokens
		rec.PromptTokens, rec.CompletionTokens, rec.UsageEstimated, rec.CostMicroINR = u.PromptTokens, u.CompletionTokens, est, bill.owed
		rec.CachedTokens, _ = u.Cached()
		return u
	}
	reply := replyMeta{ID: "chatcmpl-" + strings.TrimPrefix(id, "req_"), Created: start.Unix(), Model: rec.Model}
	rec.Status = 200
	defer func() {
		rec.Output = s.recorded(rec, c, choices)
		if !rec.Strict || rec.Output == traceText(c, choices) {
			remember(c, choices) // with nothing hidden in it
		}
		s.shadow(key.Team, &req, plan, rec)
	}()
	if req.Stream {
		if whole {
			c.replay(choices)
		}
		var rs *pii.Restorer
		if restore {
			rs = vault.Restorer()
		}
		s.stream(w, r, &req, c, rec, reply, account, rs)
		return
	}
	c.report(route.Success)
	u := account()
	sent := choices
	if restore {
		sent = restoreChoices(vault, choices)
	}
	writeJSON(w, 200, map[string]any{"id": reply.ID, "object": "chat.completion", "created": reply.Created, "model": reply.Model,
		"choices": sent, "usage": u, "x_tomato": s.extra(rec)})
}

const optionsKept = 5 // models noted with each request; the rest were hardly going to be asked

// options notes what was known of the models when their order was decided.
func (s *Server) options(plan []*provider.Model, scores prompt.Scores) []trace.Choice {
	out := make([]trace.Choice, 0, optionsKept)
	for _, m := range plan[:min(len(plan), optionsKept)] {
		c := trace.Choice{Model: m.ID, State: s.Router.Breaker(m).State().String(), Price: int64(m.BlendedPrice() * s.FXInrPerUSD * 1e6), TTFT: int(s.Router.TTFT(m))}
		if right, cases, ok := s.Router.Tested(m, scores); ok {
			c.Right, c.Cases = right, cases
		}
		out = append(out, c)
	}
	return out
}

// lookup consults the cache. The function it returns stores the answer a model
// goes on to give, if that answer is fit to be reused.
func (s *Server) lookup(ctx context.Context, w http.ResponseWriter, t *store.Team, policy string, req *llm.Request, rec *trace.Record) (remember func(*call, []llm.Choice), hit *cache.Hit, question string) {
	skip := func(*call, []llm.Choice) {}
	// A chaos test is about providers, so it must reach them.
	why := cache.Skip(req)
	switch {
	case s.Cache == nil || !t.Cache:
		why = "off for the team"
	case rec.Chaos != "":
		why = "chaos"
	}
	if why != "" {
		rec.Why.CacheSkip = why
		s.cached.WithLabelValues("skip: " + why).Inc()
		w.Header().Set("X-Tomato-Cache-Skip", why)
		w.Header().Set("X-Tomato-Cache", "skip")
		return skip, nil, ""
	}
	ttl := cache.Life(req, time.Duration(t.CacheTTLSeconds)*time.Second)
	busy := len(s.slots) > quietInflight
	q := s.Cache.NewQuery(t.ID, policy, req, busy)
	hit, no := s.Cache.Find(ctx, q, t.CacheThreshold, ttl, busy)
	if hit != nil {
		s.cached.WithLabelValues(hit.Kind).Inc()
		return skip, hit, ""
	}
	if no != nil {
		rec.Why.Closest, rec.Why.Refused, rec.Why.Sure = no.Question, no.Why, no.Score
	}
	rec.Cache = "miss"
	s.cached.WithLabelValues("miss").Inc()
	w.Header().Set("X-Tomato-Cache", "miss")
	return func(c *call, choices []llm.Choice) {
		if choices == nil {
			choices = c.agg.Result()
		}
		if rec.Status != 200 || rec.Partial || !reusable(choices) {
			return
		}
		if m := s.Router.Catalog.Find(req.Model); m != nil && m != c.model {
			return // a stand-in answered for the model that was asked for
		}
		a := cache.Answer{Choices: choices, Model: rec.Model, CostMicro: rec.CostMicroINR, At: time.Now(),
			Usage: llm.Usage{PromptTokens: rec.PromptTokens, CompletionTokens: rec.CompletionTokens, TotalTokens: rec.PromptTokens + rec.CompletionTokens}}
		s.settles.Add(1)
		go func() {
			defer s.settles.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			err := s.Cache.Keep(ctx, q, a, ttl)
			switch {
			case errors.Is(err, cache.ErrTooLarge):
				s.cached.WithLabelValues("too_large").Inc()
			case err != nil:
				slog.Warn("answer not cached", "err", err)
			}
		}()
	}, nil, q.Key()
}

// watch answers from a reply another request is already receiving. It reports
// false, having written nothing, if that reply fails before it can be used.
func (s *Server) watch(w http.ResponseWriter, r *http.Request, req *llm.Request, fl *flight, rec *trace.Record, policy string, start time.Time, waited *time.Duration, vault *pii.Vault, restore bool) (done bool, tokens int) {
	t := time.Now()
	m := fl.takeoff(r.Context())
	*waited += time.Since(t)
	if m == nil {
		if r.Context().Err() != nil {
			rec.Status, rec.ErrorType = 499, "client_closed_request"
			return true, 0
		}
		return false, 0
	}
	c := cachedCall()
	c.stream, c.model, c.waited = &watcher{ctx: r.Context(), fl: fl}, m, waited
	defer c.close()
	if !req.Stream && s.finish(c, req) != nil && r.Context().Err() == nil {
		return false, 0
	}
	rec.Provider, rec.Model, rec.Cache = "cache", m.ID, "shared"
	rec.Attempts = []trace.Attempt{{Provider: m.Provider.Name, Model: m.ID, Outcome: "shared", Ms: time.Since(t).Milliseconds()}}
	rec.TTFTMs = time.Since(t).Milliseconds()
	s.cached.WithLabelValues("shared").Inc()
	setAttemptHeaders(w, rec, policy)
	h := w.Header()
	h.Set("X-Tomato-Provider", rec.Provider)
	h.Set("X-Tomato-Model", rec.Model)
	h.Set("X-Tomato-Cache", "hit-shared")
	h.Set("X-Tomato-Overhead-Ms", fmt.Sprintf("%.2f", float64((time.Since(start)-*waited).Microseconds())/1000))
	meta := replyMeta{ID: "chatcmpl-" + strings.TrimPrefix(rec.RequestID, "req_"), Created: start.Unix(), Model: rec.Model}
	account := func() llm.Usage {
		u, est := usageOf(c, req)
		rec.PromptTokens, rec.CompletionTokens, rec.UsageEstimated = u.PromptTokens, u.CompletionTokens, est
		rec.SavedMicroINR = m.CostMicroINR(u, s.FXInrPerUSD)
		return u
	}
	rec.Status = 200
	defer func() { rec.Output = s.recorded(rec, c, nil) }()
	if req.Stream {
		var rs *pii.Restorer
		if restore {
			rs = vault.Restorer()
		}
		s.stream(w, r, req, c, rec, meta, account, rs)
		return true, rec.PromptTokens + rec.CompletionTokens
	}
	if r.Context().Err() != nil {
		rec.Status, rec.ErrorType = 499, "client_closed_request"
		return true, 0
	}
	u, choices := account(), c.agg.Result()
	if restore {
		choices = restoreChoices(vault, choices)
	}
	writeJSON(w, 200, map[string]any{"id": meta.ID, "object": "chat.completion", "created": meta.Created, "model": meta.Model,
		"choices": choices, "usage": u, "x_tomato": s.extra(rec)})
	return true, u.TotalTokens
}

// reusable: one finished, non-empty answer with no refusal, no tool call and no
// personal data the model came up with itself.
func reusable(choices []llm.Choice) bool {
	if len(choices) != 1 || choices[0].FinishReason != "stop" {
		return false
	}
	m := choices[0].Message
	return m.Content != nil && strings.TrimSpace(*m.Content) != "" && m.Refusal == nil && len(m.ToolCalls) == 0 &&
		pii.NewVault().Redact(*m.Content) == *m.Content
}

func (s *Server) replyFromCache(w http.ResponseWriter, r *http.Request, req *llm.Request, hit *cache.Hit, sent []llm.Choice, rec *trace.Record, policy string, start time.Time) {
	rec.Status, rec.Provider, rec.Model, rec.Cache, rec.CacheScore, rec.SavedMicroINR = 200, "cache", hit.Model, hit.Kind, hit.Score, hit.CostMicro
	rec.PromptTokens, rec.CompletionTokens = hit.Usage.PromptTokens, hit.Usage.CompletionTokens
	if hit.Kind == "similar" {
		rec.CacheQuestion = hit.Question
	}
	rec.Attempts = []trace.Attempt{}
	setAttemptHeaders(w, rec, policy)
	h := w.Header()
	h.Set("X-Tomato-Provider", rec.Provider)
	h.Set("X-Tomato-Model", rec.Model)
	h.Set("X-Tomato-Cache", "hit-"+hit.Kind)
	h.Set("X-Tomato-Cache-Score", strconv.FormatFloat(hit.Score, 'f', -1, 64))
	h.Set("X-Tomato-Cache-Age", strconv.Itoa(int(time.Since(hit.At).Seconds())))
	h.Set("X-Tomato-Overhead-Ms", fmt.Sprintf("%.2f", float64(time.Since(start).Microseconds())/1000))
	meta := replyMeta{ID: "chatcmpl-" + strings.TrimPrefix(rec.RequestID, "req_"), Created: start.Unix(), Model: rec.Model}
	c := cachedCall()
	if req.Stream {
		c.replay(sent)
		for _, ch := range c.early {
			c.agg.Add(ch) // so the stream knows the answer is complete
		}
		s.stream(w, r, req, c, rec, meta, func() llm.Usage { return hit.Usage }, nil)
	} else {
		writeJSON(w, 200, map[string]any{"id": meta.ID, "object": "chat.completion", "created": meta.Created, "model": meta.Model,
			"choices": sent, "usage": hit.Usage, "x_tomato": s.extra(rec)})
	}
	rec.Output = s.recorded(rec, c, hit.Choices) // the stored form, with placeholders
}

func extPolicy(r *llm.Request) string {
	if r.Tomato == nil {
		return ""
	}
	return r.Tomato.Policy
}

type replyMeta struct {
	ID      string
	Created int64
	Model   string
}

func (s *Server) extra(rec *trace.Record) map[string]any {
	return map[string]any{"request_id": rec.RequestID, "provider": rec.Provider, "policy": rec.Policy, "attempts": rec.Attempts,
		"fallbacks": rec.Fallbacks, "cost_inr": inr(rec.CostMicroINR), "usage_estimated": rec.UsageEstimated, "prompt": rec.Prompt, "experiment": rec.Experiment, "arm": rec.Arm, "latency_ms": time.Since(rec.Time).Milliseconds(),
		"guardrails": map[string]any{"pii_redacted": rec.PII, "schema_repaired": rec.SchemaRepaired}, "cache": map[string]any{"result": rec.Cache, "score": rec.CacheScore, "saved_inr": inr(rec.SavedMicroINR)}}
}

func setAttemptHeaders(w http.ResponseWriter, rec *trace.Record, policy string) {
	parts := make([]string, len(rec.Attempts))
	for i, a := range rec.Attempts {
		parts[i] = a.Provider + ":" + a.Outcome
	}
	h := w.Header()
	h.Set("X-Tomato-Policy", policy)
	h.Set("X-Tomato-Attempts", strings.Join(parts, ";"))
	h.Set("X-Tomato-Fallbacks", strconv.Itoa(rec.Fallbacks))
	if len(rec.BreakerSkipped) > 0 {
		h.Set("X-Tomato-Breaker-Skipped", strings.Join(rec.BreakerSkipped, ";"))
	}
}

// admit applies rate limit and budgets. A nil Decision means Redis was down and
// the request was let through because its team has no hard budget.
func (s *Server) admit(ctx context.Context, w http.ResponseWriter, key *store.Key, id string, req *llm.Request, plan []*provider.Model) (*limits.Decision, limits.Ask, *apiErr) {
	t := key.Team
	// Enough for the first choice. Anything dearer raises the hold when its turn comes.
	guess := likely(plan[0], req)
	ask := limits.Ask{TeamID: t.ID, KeyID: key.ID, RequestID: id, RPM: key.RPM, EstMicro: plan[0].CostMicroINR(guess, s.FXInrPerUSD),
		EstTokens: guess.TotalTokens, BudgetMicro: t.BudgetMicro, TokenBudget: t.TokenBudget, HardStop: t.HardStop}
	rctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	d, err := s.Limits.Admit(rctx, ask)
	if err != nil || d.Verdict != "ok" {
		s.release(t.ID, d, id) // one of the two budgets may hold it
	}
	if err != nil {
		slog.Error("limits unavailable", "err", err)
		if (t.HardStop && (t.BudgetMicro >= 0 || t.TokenBudget >= 0)) || s.Limits.GlobalCap >= 0 {
			return nil, ask, &apiErr{503, "server_error", "budget_unavailable", "Budgets cannot be checked right now, so the request was not sent.", "", time.Second}
		}
		return nil, ask, nil
	}
	h := w.Header()
	h.Set("X-RateLimit-Limit-Requests", strconv.Itoa(key.RPM))
	h.Set("X-RateLimit-Remaining-Requests", strconv.Itoa(d.RemainingReqs))
	if t.BudgetMicro >= 0 {
		h.Set("X-Tomato-Budget-Remaining-Inr", fmt.Sprintf("%.4f", inr(max(0, t.BudgetMicro-d.SpentMicro))))
	}
	untilReset := time.Until(s.Limits.PeriodEnd())
	switch d.Verdict {
	case "ok":
		return &d, ask, nil
	case "rate":
		s.crowd.refuse(key.ID, key.RPM, d.RetryAfter)
		e := overRate(w, key, d.RetryAfter)
		return nil, ask, &e
	case "budget":
		return nil, ask, &apiErr{429, "budget_exceeded", "budget_exceeded", fmt.Sprintf("Team budget of ₹%.4f for %s is used up or fully reserved (spent ₹%.4f).", inr(t.BudgetMicro), d.Period, inr(d.SpentMicro)), "", untilReset}
	case "tokens":
		return nil, ask, &apiErr{429, "budget_exceeded", "token_budget_exceeded", fmt.Sprintf("Team budget of %d tokens for %s is used up or fully reserved.", t.TokenBudget, d.Period), "", untilReset}
	case "global":
		return nil, ask, &apiErr{429, "budget_exceeded", "platform_spend_cap", "The platform's daily spend cap has been reached.", "", time.Hour}
	}
	return nil, ask, &apiErr{500, "server_error", "internal_error", "Unexpected limiter reply.", "", 0}
}

func overRate(w http.ResponseWriter, key *store.Key, wait time.Duration) apiErr {
	h := w.Header()
	h.Set("X-RateLimit-Limit-Requests", strconv.Itoa(key.RPM))
	h.Set("X-RateLimit-Remaining-Requests", "0")
	h.Set("X-RateLimit-Reset-Requests", wait.String())
	return apiErr{429, "rate_limit_error", "rate_limit_exceeded", fmt.Sprintf("Rate limit reached: %d requests per minute for this key. Retry in %s.", key.RPM, wait.Round(time.Millisecond)), "", wait}
}

func finalError(o outcome) apiErr {
	switch {
	case o.allChaos:
		return apiErr{503, "server_error", "all_providers_unavailable", "Every provider is failing for this request (X-Tomato-Chaos).", "", 0}
	case o.err == nil:
		return apiErr{503, "server_error", "all_providers_unavailable", "No provider is available.", "", 5 * time.Second}
	case o.err.Status == 400 || o.err.Status == 413 || o.err.Status == 422:
		return apiErr{o.err.Status, "invalid_request_error", "provider_rejected_request", o.err.Message, "", 0}
	case o.err.Outcome == "bad_json":
		return apiErr{422, "invalid_response_error", "schema_validation_failed", "The model's reply did not match the JSON schema.", "response_format", 0}
	case o.err == errNoLedger:
		return apiErr{503, "server_error", "ledger_unavailable", "Spending cannot be recorded right now, so the request was not sent. Answers from the cache still work.", "", 2 * time.Second}
	case o.err == errNotCovered:
		return apiErr{429, "budget_exceeded", "budget_exceeded", "What is left of the budget does not cover the models that could still answer.", "", 0}
	case o.err.Status == 429:
		return apiErr{429, "rate_limit_error", "providers_rate_limited", "Every provider is rate limiting us.", "", max(o.err.RetryAfter, time.Second)}
	case o.err.Outcome == "timeout":
		return apiErr{504, "server_error", "provider_timeout", "Every provider timed out.", "", 0}
	}
	return apiErr{502, "server_error", "provider_error", "Every provider failed. Last error: " + o.err.Outcome + ".", "", time.Second}
}

var null = json.RawMessage("null")

type chunkFrame struct {
	ID      string            `json:"id"`
	Object  string            `json:"object"`
	Created int64             `json:"created"`
	Model   string            `json:"model"`
	Choices []llm.ChunkChoice `json:"choices"`
	Usage   any               `json:"usage,omitempty"`
	Extra   any               `json:"x_tomato,omitempty"`
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request, req *llm.Request, c *call, rec *trace.Record, meta replyMeta, account func() llm.Usage, restorer *pii.Restorer) {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	rc := http.NewResponseController(w)
	begin := time.Now()
	waitedBefore := *c.waited
	head := time.Since(rec.Time) - *c.waited
	includeUsage := req.StreamOptions != nil && req.StreamOptions.IncludeUsage

	var buf bytes.Buffer // reused: a long reply has thousands of chunks
	enc := json.NewEncoder(&buf)
	var deadline time.Time
	send := func(v any) error {
		buf.Reset()
		buf.WriteString("data: ")
		if err := enc.Encode(v); err != nil { // ends with a newline
			return err
		}
		buf.WriteByte('\n')
		if now := time.Now(); deadline.Sub(now) < 20*time.Second {
			deadline = now.Add(30 * time.Second)
			_ = rc.SetWriteDeadline(deadline)
		}
		if _, err := w.Write(buf.Bytes()); err != nil {
			return err
		}
		return rc.Flush()
	}
	frame := func(choices []llm.ChunkChoice) chunkFrame {
		f := chunkFrame{ID: meta.ID, Object: "chat.completion.chunk", Created: meta.Created, Model: meta.Model, Choices: choices}
		if includeUsage {
			f.Usage = null
		}
		return f
	}
	started := map[int]bool{}
	emit := func(ch llm.Chunk) error {
		keep := ch.Choices[:0:0]
		for _, x := range ch.Choices {
			d := x.Delta
			d.Role = ""
			if !started[x.Index] {
				d.Role, started[x.Index] = "assistant", true
			} else if x.FinishReason == nil && d.Content == nil && d.Refusal == nil && len(d.ToolCalls) == 0 {
				continue
			}
			if restorer != nil {
				restoreDelta(restorer, x.Index, &d, x.FinishReason != nil)
			}
			x.Delta = d
			keep = append(keep, x)
		}
		if len(keep) == 0 {
			return nil
		}
		return send(frame(keep))
	}

	var err error
	for _, ch := range c.early {
		if err = emit(ch); err != nil {
			break
		}
	}
	clientGone := err != nil
	for err == nil {
		var ch llm.Chunk
		if ch, err = c.next(); err != nil {
			break
		}
		if err = emit(ch); err != nil {
			clientGone = true
		}
	}
	clientGone = clientGone || r.Context().Err() != nil
	if clientGone && c.flight != nil && !c.flight.abandon() {
		for err = nil; err == nil; { // read on for those still watching
			_, err = c.next()
		}
	}
	rec.OverheadUs = (head + time.Since(begin) - (*c.waited - waitedBefore)).Microseconds()
	u := account()
	switch {
	case clientGone:
		c.report(route.Neutral)
		rec.Partial, rec.Status, rec.ErrorType = true, 499, "client_closed_request"
		return
	case errors.Is(err, io.EOF) && c.agg.Finished(req.Choices()):
		c.report(route.Success)
		if includeUsage {
			f := frame([]llm.ChunkChoice{})
			f.Usage, f.Extra = u, s.extra(rec)
			_ = send(f)
		}
	default:
		// Bytes are already out, so another provider cannot take over.
		pe := asProviderError(err)
		c.report(route.Failure)
		rec.Partial, rec.ErrorType = true, "provider_stream_interrupted"
		rec.Attempts[len(rec.Attempts)-1].Outcome = "interrupted_" + pe.Outcome
		_ = send(apiErr{502, "server_error", "provider_stream_interrupted", "The provider failed part-way through the response. Retry the request.", "", 0}.body())
	}
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
	_ = rc.Flush()
}
