package server

import (
	"cmp"
	"context"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"sync/atomic"
	"time"

	"tomato/gateway/internal/llm"
	"tomato/gateway/internal/provider"
	"tomato/gateway/internal/route"
	"tomato/gateway/internal/trace"
)

// call is one live upstream request with a watchdog on silence.
type call struct {
	model    *provider.Model
	stream   llm.Stream
	cancel   context.CancelFunc
	watchdog *time.Timer
	silent   *atomic.Bool
	idle     time.Duration
	waited   *time.Duration
	report   func(route.Result)
	agg      *llm.Aggregator
	early    []llm.Chunk // read before the response was committed
	ttft     time.Duration
	started  time.Time
	owes     int64   // already on the bill, for a reply that could not be used
	flight   *flight // others watching this reply, if any may
}

func (c *call) next() (llm.Chunk, error) {
	t := time.Now()
	chunk, err := c.stream.Next()
	*c.waited += time.Since(t)
	if err != nil {
		if c.silent.Load() {
			err = &provider.Error{Outcome: "timeout", Message: "provider went silent", Unhealthy: true, Transient: true}
		}
		if chunk.Usage != nil {
			c.agg.Add(chunk)
		}
		if c.flight != nil {
			if chunk.Usage != nil {
				c.flight.share(c.model, llm.Chunk{Usage: chunk.Usage})
			}
			if errors.Is(err, io.EOF) && c.agg.Finished(1) {
				c.flight.land()
			} else {
				c.flight.end(asProviderError(err))
			}
		}
		return chunk, err
	}
	c.watchdog.Reset(c.idle)
	c.agg.Add(chunk)
	if c.flight != nil {
		c.flight.share(c.model, chunk)
	}
	return chunk, nil
}

func (c *call) close() {
	c.watchdog.Stop()
	c.cancel()
	if c.stream != nil {
		_ = c.stream.Close()
	}
}

func asProviderError(err error) *provider.Error {
	var pe *provider.Error
	if errors.As(err, &pe) {
		return pe
	}
	if errors.Is(err, io.EOF) {
		return &provider.Error{Outcome: "truncated", Status: 502, Message: "provider ended the stream early", Unhealthy: true, Transient: true}
	}
	return &provider.Error{Outcome: "network", Message: "connection to provider failed", Unhealthy: true, Transient: true}
}

func (s *Server) ttftLimit(m *provider.Model, r *llm.Request) time.Duration {
	d := s.TTFTTimeout
	if m.ReasoningHeadroom > 2000 {
		d *= 2 // thinks before it speaks
	}
	if m.Provider.SchemaNoStream && r.ResponseFormat != nil && r.ResponseFormat.Type == "json_schema" {
		d *= 4 // the whole answer arrives at once
	}
	return d
}

// open sends the request and reads until the first chunk worth showing a user.
func (s *Server) open(ctx context.Context, m *provider.Model, r *llm.Request, report func(route.Result), waited *time.Duration, hurry bool, b *bill) (*call, *provider.Error) {
	cctx, cancel := context.WithCancel(ctx)
	c := &call{model: m, cancel: cancel, silent: new(atomic.Bool), idle: s.IdleTimeout, waited: waited,
		report: report, agg: llm.NewAggregator(), started: time.Now()}
	limit := s.ttftLimit(m, r)
	if hurry {
		limit /= 2
	}
	c.watchdog = time.AfterFunc(limit, func() { c.silent.Store(true); cancel() })
	t := time.Now()
	stream, err := s.Client.Open(cctx, m, r)
	*waited += time.Since(t)
	if err != nil {
		if c.silent.Load() {
			err = &provider.Error{Outcome: "timeout", Message: "provider sent nothing in time", Unhealthy: true, Transient: true}
		}
		c.close()
		return nil, asProviderError(err)
	}
	c.stream = stream
	for {
		chunk, err := c.next()
		if err != nil {
			if c.agg.Usage != nil { // it charged for work before it failed
				if u, ok := believable(*c.agg.Usage, r.Choices()); ok {
					c.owes = b.add(m, u, false)
				}
			}
			c.close()
			return c, asProviderError(err)
		}
		if !chunk.Meaningful() {
			// Keep-alives and role-only chunks must not extend the deadline.
			c.watchdog.Reset(max(limit-time.Since(c.started), time.Millisecond))
			c.early = append(c.early, chunk)
			continue
		}
		c.early = append(c.early, chunk)
		c.ttft = time.Since(c.started)
		return c, nil
	}
}

type outcome struct {
	call     *call
	err      *provider.Error
	allChaos bool
}

const (
	precommitLimit = 45 * time.Second
	badRequestMax  = 2
	maxRetries     = 2 // every model has already failed once by then
	maxPause       = 5 * time.Second
)

// execute walks the plan until a provider answers. Falling back is preferred to
// retrying; only when every candidate has failed does it back off and go again.
// With whole set the reply is read to the end here, so it can fall back even
// after a mid-response failure.
func (s *Server) execute(ctx context.Context, r *llm.Request, plan []*provider.Model, chaos map[string]bool, rec *trace.Record, waited *time.Duration, b *bill, whole bool) outcome {
	deadline := time.Now().Add(precommitLimit)
	var last *provider.Error
	type again struct {
		m     *provider.Model
		after time.Duration
	}
	var retry []again
	var resting []*provider.Model
	badRequests, live := 0, 0
	hurry := len(plan) > 1 // be impatient while untried models remain, patient on the last round

	try := func(m *provider.Model, done func(route.Result)) (*call, bool) {
		start := time.Now()
		if b.cover != nil && !b.cover(m, r) {
			done(route.Neutral)
			last = errNotCovered
			s.note(rec, m, last.Outcome, start)
			return nil, false // a cheaper model may still fit
		}
		if e := b.record(ctx, m, r); e != nil {
			done(route.Neutral)
			slog.Error("not called, because the ledger cannot be written", "request_id", rec.RequestID, "err", e)
			last = errNoLedger
			s.note(rec, m, last.Outcome, start)
			return nil, true // no other model could be paid for either
		}
		c, err := s.open(ctx, m, r, done, waited, hurry, b)
		if err == nil && whole {
			err = s.finish(c, r)
			if err != nil {
				u, guessed := usageOf(c, r)
				c.owes = b.add(m, u, guessed)
				c.close()
			}
		}
		if err == nil {
			s.note(rec, m, "ok", start)
			s.Router.ObserveTTFT(m, c.ttft)
			return c, true
		}
		if ctx.Err() != nil {
			b.end()
			done(route.Neutral)
			last = err
			return nil, true
		}
		b.failed(err) // unless its usage was known, and is on the bill already
		if err.Unhealthy {
			done(route.Failure)
		} else {
			done(route.Neutral)
		}
		s.note(rec, m, err.Outcome, start)
		if c != nil {
			paid(rec, c.owes)
		}
		last = err
		if err.Status == 400 || err.Status == 413 || err.Status == 422 {
			// Could be one provider's quirk; two in a row means the request is wrong.
			badRequests++
		}
		if err.Transient {
			retry = append(retry, again{m, err.RetryAfter})
		}
		return nil, badRequests >= badRequestMax || time.Now().After(deadline)
	}

	for _, m := range plan {
		if chaos[m.Provider.Name] {
			s.note(rec, m, "chaos", time.Now()) // never reaches the breaker
			continue
		}
		live++
		done, ok := s.Router.Breaker(m).Acquire()
		if !ok {
			rec.BreakerSkipped = append(rec.BreakerSkipped, m.Key())
			resting = append(resting, m)
			continue
		}
		if c, stop := try(m, done); stop {
			return outcome{call: c, err: last}
		}
	}
	if live == 0 {
		return outcome{allChaos: true}
	}
	for _, m := range resting {
		if c, stop := try(m, s.Router.Breaker(m).Force()); stop {
			return outcome{call: c, err: last}
		}
	}
	select {
	case s.retrying <- struct{}{}:
		defer func() { <-s.retrying }()
	default:
		return outcome{err: last}
	}
	hurry = false
	// Those that asked for a longer rest than anyone would wait are left alone.
	retry = slices.DeleteFunc(retry, func(a again) bool { return a.after > maxPause })
	slices.SortStableFunc(retry, func(a, b again) int { return cmp.Compare(a.after, b.after) })
	for i, a := range append([]again(nil), retry[:min(len(retry), maxRetries)]...) {
		m := a.m
		pause := 250 * time.Millisecond << i
		pause = max(pause/2, a.after) + rand.N(pause/2)
		t := time.Now()
		select {
		case <-ctx.Done():
			return outcome{err: last}
		case <-time.After(pause):
		}
		*waited += time.Since(t)
		if c, stop := try(m, s.Router.Breaker(m).Force()); stop {
			return outcome{call: c, err: last}
		}
	}
	return outcome{err: last}
}

// errNotCovered: the call was not made, because the budget could not hold its cost.
var errNotCovered = &provider.Error{Outcome: "over_budget", Status: http.StatusTooManyRequests, Message: "not enough budget left for this model"}

// errNoLedger: the call was not made, because it could not be written down first.
var errNoLedger = &provider.Error{Outcome: "no_ledger", Status: http.StatusServiceUnavailable, Message: "the spending ledger cannot be written", Refused: true}

// finish reads a call to its end.
func (s *Server) finish(c *call, r *llm.Request) *provider.Error {
	for {
		_, err := c.next()
		if errors.Is(err, io.EOF) && c.agg.Finished(r.Choices()) {
			return nil
		}
		if err != nil {
			return asProviderError(err)
		}
	}
}

func (s *Server) note(rec *trace.Record, m *provider.Model, result string, start time.Time) {
	rec.Attempts = append(rec.Attempts, trace.Attempt{Provider: m.Provider.Name, Model: m.ID, Outcome: result, Ms: time.Since(start).Milliseconds()})
	s.attempts.WithLabelValues(m.Provider.Name, result).Inc()
}

const mostInput = 4_000_000 // tokens; no model here reads as many

// believable checks a provider's count before anybody is charged for it. A negative one
// would give money back.
func believable(u llm.Usage, choices int) (llm.Usage, bool) {
	read, write := u.Cached()
	if u.PromptTokens < 0 || u.PromptTokens > mostInput || u.CompletionTokens < 0 || u.CompletionTokens > 2*mostOutput*max(1, choices) || read < 0 || write < 0 || read+write > u.PromptTokens {
		return u, false
	}
	if sum := u.PromptTokens + u.CompletionTokens; u.TotalTokens < sum || u.TotalTokens > sum+mostOutput {
		u.TotalTokens = sum
	}
	return u, true
}

// usageOf returns the provider's own count, or an estimate flagged as one.
func usageOf(c *call, r *llm.Request) (u llm.Usage, estimated bool) {
	if c.agg.Usage != nil && c.agg.Usage.PromptTokens > 0 {
		if u, ok := believable(*c.agg.Usage, r.Choices()); ok {
			return u, false
		}
		slog.Error("a provider's count of tokens cannot be true, so the text was counted", "model", c.model.ID, "prompt", c.agg.Usage.PromptTokens, "completion", c.agg.Usage.CompletionTokens)
	}
	in, out := r.EstimateInput(), c.agg.EstimateOutput()
	return llm.Usage{PromptTokens: in, CompletionTokens: out, TotalTokens: in + out}, true
}
