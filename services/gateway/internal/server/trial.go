package server

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"regexp"
	"time"

	cryptorand "crypto/rand"

	"tomato/gateway/internal/limits"
	"tomato/gateway/internal/llm"
	"tomato/gateway/internal/provider"
	"tomato/gateway/internal/store"
	"tomato/gateway/internal/trace"
)

const (
	maxShadows  = 20 // more than this at once and shadow calls are skipped, not queued
	shadowTeam  = "shadow-traffic"
	shadowLimit = 20 * time.Second // shutdown waits for these
)

// assign puts a request in one arm of a running A/B test. The same conversation
// or user always lands in the same arm. In arm b the model on trial goes first,
// with the usual plan behind it, so a trial cannot cost anyone an answer.
func (s *Server) assign(t *store.Team, req *llm.Request, plan []*provider.Model, rec *trace.Record) (next []*provider.Model, trial string) {
	e := s.Store.Experiment("ab", t.ID)
	if e == nil || s.Router.Catalog.Find(req.Model) != nil {
		return plan, "" // callers who name a model get that model
	}
	at := -1
	for i, m := range plan {
		if m.ID == e.Model {
			at = i
		}
	}
	if at < 0 {
		return plan, "" // it cannot serve this request, which must not count for either arm
	}
	who := req.User
	if req.Tomato != nil && req.Tomato.ConversationID != "" {
		who = req.Tomato.ConversationID
	}
	if who == "" {
		who = rec.RequestID
	}
	rec.Experiment, rec.Arm = e.Name, "a"
	if share(e.Name, who) >= e.Percent {
		return plan, ""
	}
	rec.Arm = "b"
	next = append(make([]*provider.Model, 0, len(plan)), plan[at])
	next = append(next, plan[:at]...)
	return append(next, plan[at+1:]...), "|" + e.Model // answers from the two arms are cached apart
}

// share maps a caller to 0..99, differently for each experiment.
func share(experiment, who string) int {
	h := fnv.New64a()
	_, _ = h.Write([]byte(experiment + "\x00" + who))
	x := h.Sum64()
	x ^= x >> 33 // FNV's low bits follow the last letters too closely
	x *= 0xff51afd7ed558ccd
	x ^= x >> 33
	return int(x % 100)
}

// shadow sends a copy of an answered request to a model on trial and records its
// reply, which nobody else sees. It starts after the caller has been answered,
// has its own budget, and gives way when too many run at once.
func (s *Server) shadow(t *store.Team, req *llm.Request, plan []*provider.Model, rec *trace.Record) {
	e := s.Store.Experiment("shadow", t.ID)
	if e == nil || rec.Status != http.StatusOK || rec.Partial || rec.Chaos != "" || (req.Tomato != nil && req.Tomato.Fallback != nil) || rand.IntN(100) >= e.Percent {
		return
	}
	var m *provider.Model
	for _, x := range plan {
		if x.ID == e.Model {
			m = x
		}
	}
	if m == nil || m.ID == rec.Model {
		return
	}
	select {
	case s.shadows <- struct{}{}:
	default:
		return
	}
	if rec.Experiment == "" {
		rec.Experiment, rec.Arm = e.Name, "a"
	}
	copied := *req
	copied.Stream, copied.StreamOptions, copied.Tomato = false, nil, nil
	twin := &trace.Record{RequestID: "req_" + cryptorand.Text(), Time: time.Now().UTC(), TeamID: shadowTeam, Team: shadowTeam, KeyID: "", ConversationID: rec.RequestID,
		Policy: rec.Policy, RequestedModel: m.ID, Tools: len(req.Tools) > 0, Prompt: rec.Prompt, ConfigVersion: rec.ConfigVersion, PII: rec.PII, Input: rec.Input, Experiment: e.Name, Arm: "shadow"}
	s.settles.Add(1)
	go func() {
		defer s.settles.Done()
		defer func() { <-s.shadows }()
		s.runShadow(&copied, m, twin)
	}()
}

func (s *Server) runShadow(req *llm.Request, m *provider.Model, rec *trace.Record) {
	ctx, cancel := context.WithTimeout(context.Background(), shadowLimit)
	defer cancel()
	in := req.EstimateInput()
	guess := m.CostMicroINR(llm.Usage{PromptTokens: in, CompletionTokens: defaultExpectedOutput, TotalTokens: in + defaultExpectedOutput}, s.FXInrPerUSD)
	d, err := s.Limits.Admit(ctx, limits.Ask{TeamID: shadowTeam, KeyID: shadowTeam, RequestID: rec.RequestID, RPM: 100_000, EstMicro: guess, EstTokens: in, BudgetMicro: s.ShadowMicro, TokenBudget: -1, HardStop: true})
	if err != nil || d.Verdict != "ok" {
		return // no money for experiments; real traffic is unaffected
	}
	start := time.Now()
	var waited time.Duration
	var cost int64
	out := s.execute(ctx, req, []*provider.Model{m}, nil, rec, &waited, &cost, true)
	rec.Provider, rec.Model, rec.LatencyMs = m.Provider.Name, m.ID, time.Since(start).Milliseconds()
	if c := out.call; c != nil {
		u, est := usageOf(c, req)
		cost += m.CostMicroINR(u, s.FXInrPerUSD)
		rec.Status, rec.TTFTMs, rec.UsageEstimated = 200, c.ttft.Milliseconds(), est
		rec.PromptTokens, rec.CompletionTokens = u.PromptTokens, u.CompletionTokens
		rec.Output = traceOutput(c, nil)
		c.close()
	} else {
		e := finalError(out)
		rec.Status, rec.ErrorType = e.status, e.code
	}
	rec.CostMicroINR = cost
	if err := s.Limits.Settle(ctx, shadowTeam, d.Period, rec.RequestID, cost, rec.PromptTokens+rec.CompletionTokens); err != nil {
		slog.Error("shadow spend not recorded", "micro_inr", cost, "err", err)
	}
	s.Recorder.Send(rec)
}

var requestID = regexp.MustCompile(`^req_[A-Z2-7]{10,60}$`)

// feedback takes a score for an earlier reply, for comparing arms on quality.
func (s *Server) feedback(w http.ResponseWriter, r *http.Request) {
	k := s.auth(r)
	if k == nil {
		fail(w, errAuth)
		return
	}
	var in struct {
		RequestID string   `json:"request_id"`
		Score     *float64 `json:"score"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil || !requestID.MatchString(in.RequestID) {
		fail(w, apiErr{400, "invalid_request_error", "invalid_value", "request_id must be the X-Request-Id of an earlier reply.", "request_id", 0})
		return
	}
	if in.Score == nil || *in.Score < 0 || *in.Score > 1 {
		fail(w, apiErr{400, "invalid_request_error", "invalid_value", "score must be between 0 (bad) and 1 (good).", "score", 0})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.Store.Feedback(ctx, k.Team.ID, in.RequestID, *in.Score); err != nil {
		slog.Error("feedback not stored", "err", err)
		fail(w, apiErr{503, "server_error", "store_unavailable", "The score could not be stored. Try again.", "", time.Second})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
