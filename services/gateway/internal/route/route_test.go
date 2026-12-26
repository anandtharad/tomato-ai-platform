package route

import (
	"encoding/json"
	"math/rand/v2"
	"testing"
	"time"

	"tomato/gateway/internal/llm"
	"tomato/gateway/internal/prompt"
	"tomato/gateway/internal/provider"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newClock() *clock { return &clock{time.Unix(1_800_000_000, 0)} }

func send(t *testing.T, b *Breaker, r Result) {
	t.Helper()
	done, ok := b.Acquire()
	if !ok {
		t.Fatal("breaker refused a request")
	}
	done(r)
}

func TestTripsOnRatioOnlyWithEnoughSamples(t *testing.T) {
	c := newClock()
	b := NewBreaker(c.now)
	for i := range 19 { // alternating, so never 5 in a row
		send(t, b, Result(i%2))
	}
	if b.State() != Closed {
		t.Fatal("opened below the sample floor")
	}
	send(t, b, Failure)
	if b.State() != Open {
		t.Fatal("50% failures over 20 requests should open it")
	}
}

func TestTripsOnConsecutiveFailuresAtLowTraffic(t *testing.T) {
	c := newClock()
	b := NewBreaker(c.now)
	for i := range 5 {
		if b.State() != Closed {
			t.Fatalf("opened after %d failures", i)
		}
		send(t, b, Failure)
		c.t = c.t.Add(time.Minute)
	}
	c.t = c.t.Add(-time.Minute)
	if b.State() != Open {
		t.Fatal("five straight failures should open it")
	}
}

func TestRecovery(t *testing.T) {
	c := newClock()
	b := NewBreaker(c.now)
	trip := func() {
		for range 5 {
			send(t, b, Failure)
		}
	}
	trip()
	if _, ok := b.Acquire(); ok {
		t.Fatal("open breaker let a request through")
	}
	c.t = c.t.Add(7 * time.Second)
	var probes []func(Result)
	for range maxProbes {
		done, ok := b.Acquire()
		if !ok {
			t.Fatal("probe refused")
		}
		probes = append(probes, done)
	}
	if _, ok := b.Acquire(); ok {
		t.Fatal("more than three concurrent probes")
	}
	probes[0](Neutral) // a hung-up client must hand its slot back
	send(t, b, Success)
	if b.State() != HalfOpen {
		t.Fatal("closed after one success")
	}
	probes[1](Success)
	if b.State() != Closed {
		t.Fatal("two successes should close it")
	}
	probes[2](Failure) // stale result from the earlier epoch
	if b.State() != Closed {
		t.Fatal("a stale probe changed the state")
	}
	trip()
	c.t = c.t.Add(7 * time.Second)
	send(t, b, Failure)
	c.t = c.t.Add(7 * time.Second)
	if _, ok := b.Acquire(); ok {
		t.Fatal("cooldown did not double after a failed probe")
	}
}

func TestForcedAttempts(t *testing.T) {
	c := newClock()
	b := NewBreaker(c.now)
	for range 5 {
		send(t, b, Failure)
	}
	for range 50 {
		b.Force()(Failure)
	}
	if b.State() != Open || b.cooldown != baseCooldown {
		t.Fatalf("forced failures lengthened the cooldown to %v", b.cooldown)
	}
	b.Force()(Success)
	send(t, b, Success)
	if b.State() != Closed {
		t.Fatal("a forced success should start recovery early")
	}
}

func TestBreakerInvariants(t *testing.T) {
	for seed := range uint64(300) {
		r := rand.New(rand.NewPCG(seed, 1))
		c := newClock()
		b := NewBreaker(c.now)
		var pending []func(Result)
		for range 400 {
			c.t = c.t.Add(time.Duration(r.IntN(3000)) * time.Millisecond)
			if r.IntN(3) > 0 {
				if done, ok := b.Acquire(); ok {
					pending = append(pending, done)
				} else if b.state == Open && r.IntN(2) == 0 {
					pending = append(pending, b.Force())
				}
			}
			if len(pending) > 0 && r.IntN(2) == 0 {
				pending[0](Result(r.IntN(3)))
				pending = pending[1:]
			}
			if b.cooldown > maxCooldown || b.probes < 0 || (b.state == HalfOpen && b.probes > maxProbes) {
				t.Fatalf("seed %d: cooldown %v probes %d", seed, b.cooldown, b.probes)
			}
		}
		for _, d := range pending {
			d(Neutral)
		}
		// However bad its past, a healthy provider must always be let back in.
		for i := 0; b.State() != Closed; i++ {
			if i > 5 {
				t.Fatalf("seed %d: stuck %v", seed, b.State())
			}
			c.t = c.t.Add(2 * maxCooldown)
			for range 3 {
				if done, ok := b.Acquire(); ok {
					done(Success)
				}
			}
		}
	}
}

func router(t *testing.T) *Router {
	t.Helper()
	c, err := provider.Load("", "http://mock")
	if err != nil {
		t.Fatal(err)
	}
	return New(c, time.Now)
}

func ask(t *testing.T, body string) *llm.Request {
	t.Helper()
	var r llm.Request
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatal(err)
	}
	return &r
}

func TestPolicies(t *testing.T) {
	r := router(t)
	auto := ask(t, `{"model":"auto","messages":[{"role":"user","content":"hi"}]}`)
	for policy, want := range map[string]string{"cheapest": "claude-haiku-5-5", "fastest": "openai/gpt-oss-20b", "best": "claude-sonnet-5-6"} {
		plan, _ := r.Plan(auto, policy, nil)
		if plan[0].ID != want {
			t.Errorf("%s picked %s, want %s", policy, plan[0].ID, want)
		}
		seen := map[string]bool{}
		for _, m := range plan[:5] {
			seen[m.Provider.Name] = true
		}
		if len(seen) != 5 {
			t.Errorf("%s: first five attempts cover only %v", policy, seen)
		}
		if seen["openrouter"] || !plan[len(plan)-1].Provider.Backup {
			t.Errorf("%s: the backup provider is not last", policy)
		}
	}
	pinned := ask(t, `{"model":"gemini-helium","messages":[{"role":"user","content":"hi"}]}`)
	if got := first(r.Plan(pinned, "cheapest", nil)).ID; got != "gemini-helium" {
		t.Errorf("pinned model ignored, got %s", got)
	}
	image := ask(t, `{"model":"auto","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://x/y.png"}}]}]}`)
	for _, m := range all(r.Plan(image, "fastest", nil)) {
		if !m.Vision {
			t.Errorf("%s cannot see images", m.ID)
		}
	}
}

func TestFastestFollowsMeasurements(t *testing.T) {
	r := router(t)
	auto := ask(t, `{"model":"auto","messages":[{"role":"user","content":"hi"}]}`)
	before := first(r.Plan(auto, "fastest", nil))
	for range 15 {
		r.ObserveTTFT(before, 9*time.Second)
	}
	if first(r.Plan(auto, "fastest", nil)) == before {
		t.Fatal("a slow model kept first place")
	}
}

func all(p []*provider.Model, _ bool) []*provider.Model { return p }
func first(p []*provider.Model, _ bool) *provider.Model { return p[0] }

// What was measured on a prompt decides the order; the policy says what matters.
func TestPlanUsesWhatWasMeasured(t *testing.T) {
	for _, k := range []string{"GROQ_API_KEY", "GOOGLE_API_KEY", "OPENROUTER_API_KEY"} {
		t.Setenv(k, "x")
	}
	c, err := provider.Load("", "")
	if err != nil {
		t.Fatal(err)
	}
	clk := newClock()
	r := New(c, clk.now)
	req := &llm.Request{Model: "auto", Messages: []llm.Message{{Role: "user", Content: json.RawMessage(`"hi"`)}}}
	score := func(right int, cost int64) prompt.Score {
		return prompt.Score{Cases: 20, Correct: right, Cost: cost, At: clk.t}
	}
	measured := prompt.Scores{
		"openai/gpt-oss-20b":    score(10, 100), // cheapest by price, and wrong half the time
		"openai/gpt-oss-120b":   score(18, 300),
		"gemini-3.1-flash-lite": score(19, 700),
		"gemini-3.5-flash-lite": score(20, 900),
	}
	names := func(policy string, s prompt.Scores) (out []string, by bool) {
		plan, by := r.Plan(req, policy, s)
		for _, m := range plan {
			out = append(out, m.ID)
		}
		return out, by
	}
	usual, by := names("cheapest", nil)
	if by || usual[0] != "openai/gpt-oss-20b" {
		t.Fatalf("with no scores the list price decides: %v", usual)
	}
	got, by := names("cheapest", measured)
	if !by || got[0] != "openai/gpt-oss-120b" || got[1] != "gemini-3.1-flash-lite" {
		t.Errorf("cheapest per right answer among the good ones, then another provider: %v", got)
	}
	if n := len(got); got[n-1] != "nvidia/nemotron-3.5-super-vl:free" || got[n-2] != "openai/gpt-oss-20b" {
		t.Errorf("a model known to do it badly comes after the untested, and the free backup is last: %v", got)
	}
	if len(got) != len(usual) {
		t.Errorf("no model may be lost: %v", got)
	}
	if got, _ := names("best", measured); got[0] != "gemini-3.5-flash-lite" || got[1] != "openai/gpt-oss-120b" {
		t.Errorf("best: %v", got)
	}
	if got, _ := names("fastest", measured); got[0] != "openai/gpt-oss-120b" {
		t.Errorf("fastest of the good ones: %v", got)
	}
	thin := prompt.Scores{"gemini-3.5-flash-lite": {Cases: 19, Correct: 19, At: clk.t}, "gemini-helium": {Cases: 50, Correct: 50, At: clk.t.Add(-31 * 24 * time.Hour)}}
	if got, by := names("cheapest", thin); by || got[0] != usual[0] {
		t.Errorf("few cases or an old test decide nothing: %v", got)
	}
	none := prompt.Scores{"openai/gpt-oss-20b": score(0, 10)}
	if got, _ := names("cheapest", none); got[0] == "openai/gpt-oss-20b" {
		t.Errorf("a model that got nothing right must not come first: %v", got)
	}
	req.Model = "openai/gpt-oss-20b"
	if got, _ := names("cheapest", measured); got[0] != req.Model || got[1] != "openai/gpt-oss-120b" {
		t.Errorf("a named model still comes first, and the scores choose its stand-ins: %v", got)
	}
}
