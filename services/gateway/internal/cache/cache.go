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
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/redis/go-redis/v9"

	"tomato/gateway/internal/cpu"
	"tomato/gateway/internal/llm"
)

const (
	// Raised from 0.8 after measuring on real questions: a quarter fewer reused
	// answers, two thirds fewer wrong ones.
	DefaultThreshold = 0.9

	minCosine  = 0.7 // below this two questions are not worth judging
	looked     = 24  // close questions the rules look at; many may differ only in a name
	maxJudged  = 2
	maxChars   = 300 // longer questions are matched word for word only
	maxAnswer  = 32 << 10
	redisLimit = 60 * time.Millisecond

	// How long a request may wait to learn whether two questions are the same. A
	// hit saves far more than a quiet gateway spends on this; a busy one moves on.
	quietLimit = 500 * time.Millisecond // a repeat found saves a call that takes longer
	busyLimit  = 30 * time.Millisecond
	idBytes    = 16
	freshFor   = 50 * time.Millisecond // how often a busy scope asks Redis what is new
	pageSize   = 500
	tidyEvery  = 32 // one write in this many checks the total

	index = "cache:all" // every entry by age, so the total can be capped
)

type Cache struct {
	Redis      redis.UniversalClient
	Models     *Models // compares English; nil for word-for-word matches only
	Remote     *Remote // compares Indian languages; nil likewise
	MaxEntries int64

	memory memory
	warned atomic.Int64 // when we last complained, so an outage cannot flood the log
	pace   *pace
	paced  sync.Once
}

// Query identifies a question. Scope covers everything that shapes the answer
// except the question itself: team, model, settings and the conversation so far.
type Query struct {
	scope, id string
	text      string // empty when only a word-for-word match is safe
	vector    []byte
	marks     uint64
	coming    *pending // the vector, when the model service has to be asked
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
	return Personal(r.Messages[len(r.Messages)-1].Text())
}

// timely finds questions whose answer changes by itself.
var timely = regexp.MustCompile(`(?i)\b(?:right now|just now|currently|today|tonight|tomorrow|yesterday|latest|live score|what(?:'s| is) the (?:time|date)|this (?:hour|morning|evening|week)|aaj|abhi|kal)\b|(?:^|[\s"])(?:आज|अभी|कल|फिलहाल)(?:[\s?।"]|$)`)

const timelyTTL = time.Minute

// Life is how long an answer to this request may be reused: as the team set it, but
// only for a minute if the question is about now.
func Life(r *llm.Request, ttl time.Duration) time.Duration {
	if timely.MatchString(r.Messages[len(r.Messages)-1].Text()) {
		return min(ttl, timelyTTL)
	}
	return ttl
}

// ErrTooLarge: the answer is fine, only not worth the memory.
var ErrTooLarge = errors.New("the answer is too long to keep")

// NewQuery must be given the request after personal data has been hidden.
// Whatever else shapes routing belongs in policy.
func (c *Cache) NewQuery(team, policy string, r *llm.Request, busy bool) Query {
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
	if !plain || len(parts) != 1 || parts[0].ImageURL != nil || text == "" || utf8.RuneCountInString(text) > maxChars || strings.ContainsAny(text, "\n{}`") {
		return q
	}
	if indian(text) {
		if _, known := bar(text, DefaultThreshold); known && c.Remote != nil {
			q.text, q.marks, q.coming = text, fingerprint(text), c.Remote.ask(text, c.models(), busy)
		}
	} else if c.Models != nil {
		if v := c.Models.Embed(text); v != nil {
			q.text, q.vector, q.marks = text, v, fingerprint(text)
		}
	}
	return q
}

// Key is the same for two requests only if they ask the same thing word for word.
func (q Query) Key() string { return q.scope + ":" + q.id }

func (q Query) entry(id string) string { return "cache:e:" + q.scope + ":" + id }
func (q Query) list() string           { return "cache:q:" + q.space() }

// space keeps the two models' vectors apart: they cannot be compared.
func (q Query) space() string {
	if q.coming != nil {
		return q.scope + ":in"
	}
	return q.scope
}

// Refusal is the closest earlier question that was not good enough, and why.
type Refusal struct {
	Question string
	Why      string
	Score    float64 // how sure the model was, if it was asked
}

// Find returns a stored answer no older than ttl, or what came closest, or neither.
func (c *Cache) Find(ctx context.Context, q Query, threshold float64, ttl time.Duration, busy bool) (*Hit, *Refusal) {
	rctx, cancel := context.WithTimeout(ctx, redisLimit)
	defer cancel()
	var exact *redis.StringCmd
	var news *redis.XMessageSliceCmd
	var s *scope
	if q.vector != nil || q.coming != nil {
		s = c.memory.scope(q.space())
	}
	from, due := s.due()
	_, err := c.Redis.Pipelined(rctx, func(p redis.Pipeliner) error {
		exact = p.Get(rctx, q.entry(q.id))
		if due {
			news = p.XRangeN(rctx, q.list(), from, "+", pageSize)
		}
		return nil
	})
	if due {
		c.memory.grew(s.take(news.Val(), news.Err()))
	}
	if err != nil && !errors.Is(err, redis.Nil) {
		if last := c.warned.Load(); time.Now().Unix()-last > 10 && c.warned.CompareAndSwap(last, time.Now().Unix()) {
			slog.Warn("cache did not answer in time; treated as misses", "err", err)
		}
		return nil, nil
	}
	if a := decode(exact.Val(), ttl); a != nil {
		return &Hit{*a, "exact", 1}, nil
	}
	if s == nil {
		return nil, nil
	}
	limit := quietLimit
	if busy {
		limit = busyLimit
	}
	if q.coming != nil {
		return c.findIndian(ctx, q, s, threshold, ttl, limit)
	}
	var alike []question
	var no *Refusal
	mine := words(q.text)
	for _, f := range s.find(q.vector, q.marks, ttl, looked) {
		if f.id == q.id || slices.ContainsFunc(alike, func(a question) bool { return a.id == f.id }) {
			continue
		}
		why := differNames(q.text, f.text)
		if why == "" {
			why = differ(mine, words(f.text))
		}
		if why != "" {
			if no == nil {
				no = &Refusal{Question: f.text, Why: why}
			}
			continue
		}
		if alike = append(alike, f.question); len(alike) == maxJudged {
			break
		}
	}
	if len(alike) == 0 {
		return nil, no
	}
	type verdict struct {
		hit *Hit
		no  *Refusal
	}
	said := make(chan verdict, 1)
	go func() {
		h, no := c.judge(ctx, q, alike, ttl, threshold, time.Now().Add(limit), busy)
		said <- verdict{h, no}
	}()
	select {
	case v := <-said:
		return v.hit, v.no
	case <-time.After(limit):
		return nil, &Refusal{Question: alike[0].text, Why: TooBusy}
	}
}

// Why a candidate that passed the rules was still not used.
const (
	NotSure = "not sure enough"
	TooBusy = "no time to compare"
)

func (c *Cache) findIndian(ctx context.Context, q Query, s *scope, threshold float64, ttl, limit time.Duration) (*Hit, *Refusal) {
	v := q.coming.wait(limit)
	if v == nil {
		return nil, nil
	}
	var no *Refusal
	refuse := func(f near, why string) {
		if no == nil {
			no = &Refusal{f.text, why, math.Round(certainty(q.text, f.close)*1000) / 1000}
		}
	}
	mine := words(q.text)
	for _, f := range s.find(v, q.marks, ttl, looked) {
		if f.id == q.id {
			continue
		}
		enough, _ := bar(q.text, needed(q.text, f.text, threshold))
		if least, _ := bar(q.text, threshold); f.close < least {
			refuse(f, NotSure)
			break // the closest come first
		}
		why := differNames(q.text, f.text)
		if why == "" {
			why = differIndian(mine, words(f.text))
		}
		if why == "" && f.close < enough {
			why = NotSure
		}
		if why != "" {
			refuse(f, why)
			continue
		}
		if a := c.answer(ctx, q, f.question, ttl); a != nil {
			return &Hit{*a, "similar", math.Round(certainty(q.text, f.close)*1000) / 1000}, nil
		}
	}
	return nil, no
}

func (c *Cache) answer(ctx context.Context, q Query, f question, ttl time.Duration) *Answer {
	ctx, cancel := context.WithTimeout(ctx, redisLimit)
	defer cancel()
	raw, _ := c.Redis.Get(ctx, q.entry(f.id)).Result()
	return decode(raw, ttl)
}

func (c *Cache) judge(ctx context.Context, q Query, alike []question, ttl time.Duration, threshold float64, deadline time.Time, busy bool) (*Hit, *Refusal) {
	var no *Refusal
	for _, f := range alike {
		if time.Now().After(deadline) {
			return nil, &Refusal{Question: f.text, Why: TooBusy}
		}
		done, ok := c.models().start(busy)
		if !ok {
			return nil, &Refusal{Question: f.text, Why: TooBusy}
		}
		sure := needed(q.text, f.text, threshold)
		p, err := c.Models.Same(q.text, f.text, sure)
		done()
		if errors.Is(err, errBusy) {
			return nil, &Refusal{Question: f.text, Why: TooBusy}
		}
		if err != nil || p < sure {
			if no == nil && err == nil {
				no = &Refusal{f.text, NotSure, math.Round(p*1000) / 1000}
			}
			continue
		}
		if a := c.answer(ctx, q, f, ttl); a != nil {
			return &Hit{*a, "similar", math.Round(p*1000) / 1000}, nil
		}
	}
	return nil, no
}

// due reports whether to ask Redis for questions other gateways have added, and
// from where to read.
func (s *scope) due() (from string, yes bool) {
	if s == nil {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loading || (!s.more && time.Since(s.checked) < freshFor) {
		return "", false
	}
	s.loading = true
	if s.last == "-" {
		return "-", true
	}
	return "(" + s.last, true
}

// take adds what Redis returned and says how many that was.
func (s *scope) take(news []redis.XMessage, err error) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loading, s.checked = false, time.Now()
	if err != nil {
		return 0
	}
	before := len(s.questions)
	for _, m := range news {
		s.last = m.ID
		id, _ := m.Values["i"].(string)
		text, _ := m.Values["q"].(string)
		vector, _ := m.Values["v"].(string)
		ms, _, _ := strings.Cut(m.ID, "-")
		at, _ := strconv.ParseInt(ms, 10, 64)
		s.add(question{id, text, fingerprint(text), time.UnixMilli(at)}, []byte(vector))
	}
	s.more = len(news) == pageSize
	return len(s.questions) - before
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
	if q.coming != nil {
		q.vector = q.coming.wait(remoteLimit)
	}
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	if len(b) > maxAnswer {
		return ErrTooLarge
	}
	var total *redis.IntCmd
	tidy := rand.IntN(tidyEvery) == 0
	_, err = c.Redis.Pipelined(ctx, func(p redis.Pipeliner) error {
		p.Set(ctx, q.entry(q.id), b, ttl)
		if q.vector != nil {
			p.XAdd(ctx, &redis.XAddArgs{Stream: q.list(), MaxLen: scopeSize, Approx: true, Values: []any{"i", q.id, "q", q.text, "v", q.vector}})
			p.Expire(ctx, q.list(), ttl)
			p.ZAdd(ctx, index, redis.Z{Score: float64(a.At.Add(ttl).Unix()), Member: q.list()})
		}
		p.ZAdd(ctx, index, redis.Z{Score: float64(a.At.Add(ttl).Unix()), Member: q.entry(q.id)})
		if tidy {
			p.ZRemRangeByScore(ctx, index, "-inf", "("+unix(time.Now()))
			total = p.ZCard(ctx, index)
		}
		return nil
	})
	if err != nil || !tidy {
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

func (c *Cache) models() *pace {
	c.paced.Do(func() { c.pace = newPace(cpu.Allowed(), cpu.Threads()) })
	return c.pace
}

// KeepWarm uses the question models now and then. Their weights are read from disk as
// needed, and after a quiet spell a small host takes them out of memory: the first
// question then took longer than anybody would wait, and was missed.
func (c *Cache) KeepWarm(ctx context.Context, every time.Duration) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
		done, ok := c.models().start(true)
		if !ok {
			continue // in use, so warm already
		}
		if c.Models != nil {
			_, _ = c.Models.Same("How do I cancel an order?", "How can I cancel my order?", 0)
		}
		done()
		if c.Remote != nil {
			rctx, cancel := context.WithTimeout(ctx, remoteLimit)
			_, _ = c.Remote.embed(rctx, "मेरा ऑर्डर कैसे रद्द करूँ?")
			cancel()
		}
	}
}
