// Package trace ships one record per request to a Redis Stream without ever
// making a request wait.
package trace

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	Stream    = "stream:traces"
	maxLen    = 20_000 // about 40 MB; Redis also holds budgets, so the queue must stay small
	batchSize = 200
	batchWait = 20 * time.Millisecond
)

type Attempt struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Outcome  string `json:"outcome"`
	Ms       int64  `json:"ms"`
	// Set when the call was paid for, whether or not its reply was used.
	CostMicroINR int64 `json:"cost_micro_inr,omitempty"`
}

// Record is one request. Input and Output are redacted before they get here.
type Record struct {
	RequestID        string         `json:"request_id"`
	Time             time.Time      `json:"ts"`
	TeamID           string         `json:"team_id"`
	Team             string         `json:"team"`
	KeyID            string         `json:"key_id"`
	ConversationID   string         `json:"conversation_id,omitempty"`
	Policy           string         `json:"policy"`
	RequestedModel   string         `json:"requested_model"`
	Provider         string         `json:"provider"`
	Model            string         `json:"model"`
	Status           int            `json:"status"`
	ErrorType        string         `json:"error_type,omitempty"`
	Stream           bool           `json:"stream"`
	Tools            bool           `json:"tools"`
	Partial          bool           `json:"partial"`
	PromptTokens     int            `json:"prompt_tokens"`
	CompletionTokens int            `json:"completion_tokens"`
	CachedTokens     int            `json:"cached_tokens"`
	UsageEstimated   bool           `json:"usage_estimated"`
	CostMicroINR     int64          `json:"cost_micro_inr"`
	LatencyMs        int64          `json:"latency_ms"`
	TTFTMs           int64          `json:"ttft_ms"`
	OverheadUs       int64          `json:"overhead_us"`
	Fallbacks        int            `json:"fallbacks"`
	Attempts         []Attempt      `json:"attempts"`
	BreakerSkipped   []string       `json:"breaker_skipped,omitempty"`
	Chaos            string         `json:"chaos,omitempty"`
	ConfigVersion    int64          `json:"config_version"`
	Ranked           string         `json:"ranked,omitempty"` // evals, when they decided the order of models
	Prompt           string         `json:"prompt,omitempty"` // slug@version (label)
	PII              map[string]int `json:"pii,omitempty"`
	SchemaRepaired   bool           `json:"schema_repaired"`
	Cache            string         `json:"cache,omitempty"` // exact, similar, shared or miss; empty when not eligible
	CacheScore       float64        `json:"cache_score,omitempty"`
	CacheQuestion    string         `json:"cache_question,omitempty"` // the earlier question, when worded differently
	SavedMicroINR    int64          `json:"saved_micro_inr,omitempty"`
	Experiment       string         `json:"experiment,omitempty"`
	Arm              string         `json:"arm,omitempty"`      // a (as usual), b (the model on trial) or shadow
	Settings         string         `json:"settings,omitempty"` // everything else sent to the model, as JSON
	Input            string         `json:"input,omitempty"`
	Output           string         `json:"output,omitempty"`
	Strict           bool           `json:"-"` // names must be hidden in Output too
}

// HealthPrefix is where each gateway posts its Health every few seconds.
const HealthPrefix = "health:"

// Health is one gateway's view of its providers.
type Health struct {
	Gateway   string        `json:"gateway"`
	Dropped   int64         `json:"traces_dropped"`
	Inflight  int           `json:"inflight"`
	Unsettled int64         `json:"unsettled,omitempty"` // requests whose cost is not recorded yet
	Degraded  []string      `json:"degraded,omitempty"`
	Models    []ModelHealth `json:"models"`
}

type ModelHealth struct {
	Provider string  `json:"provider"`
	Model    string  `json:"model"`
	Breaker  string  `json:"breaker"`
	TTFT     float64 `json:"ttft_ms"`
}

type Recorder struct {
	redis   redis.UniversalClient
	ch      chan *Record
	done    chan struct{}
	closing chan struct{}
	Dropped atomic.Int64
}

func NewRecorder(r redis.UniversalClient, size int) *Recorder {
	return &Recorder{redis: r, ch: make(chan *Record, size), done: make(chan struct{}), closing: make(chan struct{})}
}

// Send never blocks: if the buffer is full the record is dropped and counted.
func (r *Recorder) Send(rec *Record) {
	select {
	case r.ch <- rec:
	default:
		r.Dropped.Add(1)
	}
}

// Close flushes what is buffered. No Send may follow it.
func (r *Recorder) Close() { close(r.closing); close(r.ch); <-r.done }

func (r *Recorder) Run() {
	defer close(r.done)
	for first := range r.ch {
		batch := append(make([]*Record, 0, batchSize), first)
		timer := time.NewTimer(batchWait)
	fill:
		for len(batch) < batchSize {
			select {
			case rec, ok := <-r.ch:
				if !ok {
					break fill
				}
				batch = append(batch, rec)
			case <-timer.C:
				break fill
			}
		}
		timer.Stop()
		r.flush(batch)
	}
}

// flush stores a batch, and keeps trying while Redis is away. New records wait in the
// buffer meanwhile, and are dropped only once it is full. A batch that did arrive may
// be sent twice; the store keeps one record per request.
func (r *Recorder) flush(batch []*Record) {
	for wait := 100 * time.Millisecond; ; wait = min(2*wait, 5*time.Second) {
		err := r.push(batch)
		if err == nil {
			return
		}
		select {
		case <-r.closing: // one last try was made
			r.Dropped.Add(int64(len(batch)))
			slog.Warn("records lost at shutdown", "count", len(batch), "err", err)
			return
		case <-time.After(wait):
			slog.Warn("records not queued yet", "count", len(batch), "err", err)
		}
	}
}

func (r *Recorder) push(batch []*Record) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	pipe := r.redis.Pipeline()
	for _, rec := range batch {
		b, err := json.Marshal(rec)
		if err != nil {
			continue
		}
		pipe.XAdd(ctx, &redis.XAddArgs{Stream: Stream, MaxLen: maxLen, Approx: true, Values: []any{"d", b}})
	}
	_, err := pipe.Exec(ctx)
	return err
}
