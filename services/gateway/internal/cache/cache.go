// Package cache reuses answers to questions a team has already asked: word for
// word, or in other words when a small model and a set of rules both agree the
// questions are the same. Wrong answers cost more than misses, so every doubt
// is a miss.
package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"tomato/gateway/internal/llm"
)

const (
	// Raised from 0.8 after measuring on real questions: a quarter fewer reused
	// answers, two thirds fewer wrong ones.
	DefaultThreshold = 0.9

	MaxTTL = 72 * time.Hour // answers are text, and texts are kept three days at most

	minCosine  = 0.7 // below this two questions are not worth judging
	scopeSize  = 300 // questions compared per team and setting, newest first
	maxJudged  = 2
	maxChars   = 300 // longer questions are matched word for word only
	maxAnswer  = 32 << 10
	redisLimit = 60 * time.Millisecond

	// How long a request may wait to learn whether two questions are the same. A
	// hit saves far more than a quiet gateway spends on this; a busy one moves on.
	quietLimit = 250 * time.Millisecond
	busyLimit  = 30 * time.Millisecond
	idBytes    = 16

	index = "cache:all" // every entry by age, so the total can be capped
)

type Cache struct {
	Redis      redis.UniversalClient
	Models     *Models // nil: word-for-word matches only
	MaxEntries int64
}

// Query identifies a question. Scope covers everything that shapes the answer
// except the question itself: team, model, settings and the conversation so far.
type Query struct {
	scope, id string
	text      string // empty when only a word-for-word match is safe
	vector    []byte
}

type Answer struct {
	Question  string       `json:"q"`
	Choices   []llm.Choice `json:"c"`
	Usage     llm.Usage    `json:"u"`
	Model     string       `json:"m"`
	CostMicro int64        `json:"cost"`
	At        time.Time    `json:"at"`
}

type Hit struct {
	Answer
	Kind  string  // "exact" or "similar"
	Score float64 // 1 for exact
}

// Skip says why a request must not use the cache, or returns "".
func Skip(r *llm.Request) string {
	switch {
	case r.Tomato != nil && r.Tomato.Cache == "off":
		return "off"
	case r.Tomato != nil && r.Tomato.Fallback != nil && !*r.Tomato.Fallback:
		return "pinned model" // evals measure the model, not the cache
	case len(r.Tools) > 0:
		return "tools" // tools read live data and take actions
	case r.Choices() > 1:
		return "several choices"
	case r.Temperature != nil && *r.Temperature > 0.7:
		return "temperature" // the caller wants variety
	case r.Messages[len(r.Messages)-1].Role != "user":
		return "no question"
	}
	return ""
}

// NewQuery must be given the request after personal data has been hidden.
func (c *Cache) NewQuery(team, policy string, r *llm.Request) Query {
	last := r.Messages[len(r.Messages)-1]
	b, _ := json.Marshal([]any{team, policy, r.Model, r.Messages[:len(r.Messages)-1], last.Name, r.Temperature, r.TopP, r.MaxOut(), r.StopList(), r.Seed, r.ResponseFormat})
	s := sha256.Sum256(b)
	// The team's id is in the key as well as the hash: no team can reach another's.
	q := Query{scope: team + ":" + hex.EncodeToString(s[:idBytes])}
	id := sha256.New()
	parts, _ := last.Parts()
	for _, p := range parts {
		if p.ImageURL != nil {
			id.Write([]byte("\x00image\x00" + p.ImageURL.URL))
		}
		id.Write([]byte("\x00text\x00" + strings.Join(strings.Fields(p.Text), " ")))
	}
	q.id = hex.EncodeToString(id.Sum(nil)[:idBytes])
	text := strings.TrimSpace(last.Text())
	// Only a plain question with a plain answer may match in other words. Code,
	// pasted documents and JSON extraction turn on details too fine to judge.
	plain := r.ResponseFormat == nil || r.ResponseFormat.Type == "text"
	if c.Models != nil && plain && len(parts) == 1 && parts[0].ImageURL == nil && text != "" && len(text) <= maxChars && !strings.ContainsAny(text, "\n{}`") {
		if v := c.Models.Embed(text); v != nil {
			q.text, q.vector = text, v
		}
	}
	return q
}

func (q Query) entry(id string) string { return "cache:e:" + q.scope + ":" + id }
func (q Query) list() string           { return "cache:s:" + q.scope }

// Find returns a stored answer no older than ttl, or nil.
func (c *Cache) Find(ctx context.Context, q Query, threshold float64, ttl time.Duration, busy bool) *Hit {
	rctx, cancel := context.WithTimeout(ctx, redisLimit)
	defer cancel()
	var exact *redis.StringCmd
	var near *redis.StringSliceCmd
	_, err := c.Redis.Pipelined(rctx, func(p redis.Pipeliner) error {
		exact = p.Get(rctx, q.entry(q.id))
		if q.vector != nil {
			near = p.LRange(rctx, q.list(), 0, scopeSize-1)
		}
		return nil
	})
	if err != nil && !errors.Is(err, redis.Nil) {
		slog.Warn("cache unavailable; treated as a miss", "err", err)
		return nil
	}
	if a := decode(exact.Val(), ttl); a != nil {
		return &Hit{*a, "exact", 1}
	}
	if near == nil {
		return nil
	}
	type candidate struct {
		id     string
		cosine float64
	}
	var found []candidate
	seen := map[string]bool{}
	for _, raw := range near.Val() {
		if len(raw) <= idBytes || seen[raw[:idBytes]] {
			continue
		}
		seen[raw[:idBytes]] = true
		if s := Similarity(q.vector, []byte(raw[idBytes:])); s >= minCosine {
			found = append(found, candidate{hex.EncodeToString([]byte(raw[:idBytes])), s})
		}
	}
	if len(found) == 0 {
		return nil
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].cosine > found[j].cosine })
	found = found[:min(len(found), 8)]
	keys := make([]string, len(found))
	for i, f := range found {
		keys[i] = q.entry(f.id)
	}
	raws, err := c.Redis.MGet(rctx, keys...).Result()
	if err != nil {
		return nil
	}
	var alike []*Answer
	for _, raw := range raws {
		s, _ := raw.(string)
		a := decode(s, ttl)
		if a == nil || Differ(q.text, a.Question) != "" {
			continue
		}
		if alike = append(alike, a); len(alike) == maxJudged {
			break
		}
	}
	if len(alike) == 0 {
		return nil
	}
	limit := quietLimit
	if busy {
		limit = busyLimit
	}
	verdict := make(chan *Hit, 1)
	go func() { verdict <- c.judge(q.text, alike, threshold, time.Now().Add(limit)) }()
	select {
	case h := <-verdict:
		return h
	case <-time.After(limit):
		return nil
	}
}

func (c *Cache) judge(question string, alike []*Answer, threshold float64, deadline time.Time) *Hit {
	for _, a := range alike {
		if time.Now().After(deadline) {
			return nil
		}
		p, err := c.Models.Same(question, a.Question, threshold)
		if errors.Is(err, errBusy) {
			return nil
		}
		if err == nil && p >= threshold {
			return &Hit{*a, "similar", math.Round(p*1000) / 1000}
		}
	}
	return nil
}

func unix(t time.Time) string { return strconv.FormatInt(t.Unix(), 10) }

func decode(raw string, ttl time.Duration) *Answer {
	a := &Answer{}
	if raw == "" || json.Unmarshal([]byte(raw), a) != nil || time.Since(a.At) > ttl {
		return nil
	}
	return a
}

// Keep stores an answer. Only complete, ordinary answers should be passed in.
func (c *Cache) Keep(ctx context.Context, q Query, a Answer, ttl time.Duration) error {
	a.Question = q.text
	b, err := json.Marshal(a)
	if err != nil || len(b) > maxAnswer {
		return err
	}
	id, _ := hex.DecodeString(q.id)
	var total *redis.IntCmd
	_, err = c.Redis.Pipelined(ctx, func(p redis.Pipeliner) error {
		p.Set(ctx, q.entry(q.id), b, ttl)
		if q.vector != nil {
			p.LPush(ctx, q.list(), append(id, q.vector...))
			p.LTrim(ctx, q.list(), 0, scopeSize-1)
			p.Expire(ctx, q.list(), ttl)
		}
		p.ZAdd(ctx, index, redis.Z{Score: float64(a.At.Add(ttl).Unix()), Member: q.entry(q.id)})
		p.ZRemRangeByScore(ctx, index, "-inf", "("+unix(time.Now()))
		total = p.ZCard(ctx, index)
		return nil
	})
	if err != nil {
		return err
	}
	if over := total.Val() - c.MaxEntries; over > 0 {
		old, err := c.Redis.ZPopMin(ctx, index, over).Result()
		if err != nil || len(old) == 0 {
			return err
		}
		keys := make([]string, 0, len(old))
		for _, z := range old {
			if k, ok := z.Member.(string); ok {
				keys = append(keys, k)
			}
		}
		return c.Redis.Del(ctx, keys...).Err()
	}
	return nil
}
