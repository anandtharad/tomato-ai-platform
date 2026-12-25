package limits

import (
	"context"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func limiter(t *testing.T) *Limiter {
	t.Helper()
	url := os.Getenv("TEST_REDIS_URL")
	if url == "" {
		t.Skip("TEST_REDIS_URL not set")
	}
	opt, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	r := redis.NewClient(opt)
	t.Cleanup(func() { _ = r.Close() })
	return &Limiter{Redis: r, GlobalCap: -1, Now: time.Now}
}

func ask(team, id string) Ask {
	return Ask{TeamID: team, KeyID: "k", RequestID: id, RPM: 100000, EstMicro: 100, EstTokens: 10, BudgetMicro: 1000, TokenBudget: -1, HardStop: true}
}

func team(t *testing.T) string { return fmt.Sprintf("%s-%d", t.Name(), time.Now().UnixNano()) }

func admit(t *testing.T, l *Limiter, a Ask) Decision {
	t.Helper()
	d, err := l.Admit(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func settle(t *testing.T, l *Limiter, tm, id string, micro int64) {
	t.Helper()
	if err := l.Settle(context.Background(), tm, l.Period(), id, micro, 10); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentRequestsCannotOverrunBudget(t *testing.T) {
	l, tm := limiter(t), team(t)
	var ok atomic.Int32
	var wg sync.WaitGroup
	for i := range 200 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if d, err := l.Admit(context.Background(), ask(tm, fmt.Sprint(i))); err == nil && d.Verdict == "ok" {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 10 { // budget 1000, 100 each
		t.Fatalf("admitted %d, want 10", ok.Load())
	}
}

func TestSettleReplacesEstimate(t *testing.T) {
	l, tm := limiter(t), team(t)
	admit(t, l, ask(tm, "a"))
	settle(t, l, tm, "a", 37)
	u, _ := l.Usage(context.Background(), tm)
	if u != (Usage{SpentMicro: 37, ReservedMicro: 0, Tokens: 10, Requests: 1}) {
		t.Fatalf("%+v", u)
	}
}

func TestTinyBudgetStillWorksThenStops(t *testing.T) {
	l, tm := limiter(t), team(t)
	a := ask(tm, "a")
	a.BudgetMicro = 20 // smaller than one estimate
	if v := admit(t, l, a).Verdict; v != "ok" {
		t.Fatal("first request refused:", v)
	}
	settle(t, l, tm, "a", 25)
	a.RequestID = "b"
	if v := admit(t, l, a).Verdict; v != "budget" {
		t.Fatal("spent budget not enforced:", v)
	}
	a.TeamID, a.BudgetMicro = tm+"zero", 0
	if v := admit(t, l, a).Verdict; v != "budget" {
		t.Fatal("zero budget not enforced:", v)
	}
	a.TeamID, a.BudgetMicro, a.TokenBudget = tm+"tok", -1, 0
	if v := admit(t, l, a).Verdict; v != "tokens" {
		t.Fatal("token budget not enforced:", v)
	}
}

func TestCrashedReservationIsReleased(t *testing.T) {
	l, tm := limiter(t), team(t)
	ctx := context.Background()
	for i := range 10 {
		admit(t, l, ask(tm, fmt.Sprint(i)))
	}
	if admit(t, l, ask(tm, "x")).Verdict != "budget" {
		t.Fatal("setup: budget should be fully reserved")
	}
	for i := range 10 { // as if five minutes had passed with no settlement
		l.Redis.ZAdd(ctx, l.budgetKeys(tm, l.Period())[1], redis.Z{Score: 1, Member: fmt.Sprint(i)})
	}
	if d := admit(t, l, ask(tm, "y")); d.Verdict != "ok" || d.ReservedMicro != 100 {
		t.Fatalf("holds leaked: %+v", d)
	}
}

func TestRateIsExact(t *testing.T) {
	l, tm := limiter(t), team(t)
	n := 0
	var last Decision
	for i := range 20 {
		a := ask(tm, fmt.Sprint(i))
		a.RPM, a.EstMicro = 7, 0
		if last = admit(t, l, a); last.Verdict == "ok" {
			n++
		}
	}
	if n != 7 || last.Verdict != "rate" || last.RetryAfter <= 55*time.Second || last.RetryAfter > time.Minute {
		t.Fatalf("allowed %d, last %+v", n, last)
	}
}

func TestPlatformCap(t *testing.T) {
	l, tm := limiter(t), team(t)
	now := time.Now().AddDate(0, 0, int(time.Now().UnixNano()%100000)+400) // a day nobody else has spent on
	l.Now = func() time.Time { return now }
	l.GlobalCap = 50
	if v := admit(t, l, ask(tm, "a")).Verdict; v != "ok" {
		t.Fatal(v)
	}
	settle(t, l, tm, "a", 60)
	if v := admit(t, l, ask(tm+"other", "b")).Verdict; v != "global" {
		t.Fatal("our own spending must count at once:", v)
	}
	other := &Limiter{Redis: l.Redis, GlobalCap: 50, Now: l.Now}
	if v := admit(t, other, ask(tm+"other", "b")).Verdict; v != "global" {
		t.Fatal("another gateway must see it:", v)
	}
}

func TestScriptsSurviveARedisRestart(t *testing.T) {
	l, tm := limiter(t), team(t)
	admit(t, l, ask(tm, "a"))
	if err := l.Redis.ScriptFlush(context.Background()).Err(); err != nil {
		t.Fatal(err)
	}
	settle(t, l, tm, "a", 5)
	if u, _ := l.Usage(context.Background(), tm); u.SpentMicro != 5 || u.ReservedMicro != 0 {
		t.Fatalf("%+v", u)
	}
}

func TestPeriodIsIndian(t *testing.T) {
	l := &Limiter{Now: func() time.Time { return time.Date(2026, 12, 31, 19, 0, 0, 0, time.UTC) }}
	if l.Period() != "2027-01" || !l.PeriodEnd().Equal(time.Date(2027, 1, 31, 18, 30, 0, 0, time.UTC)) {
		t.Fatal(l.Period(), l.PeriodEnd().UTC())
	}
}

// One operation is a whole request: admit, then settle.
func BenchmarkRequest(b *testing.B) {
	url := os.Getenv("TEST_REDIS_URL")
	if url == "" {
		b.Skip("TEST_REDIS_URL not set")
	}
	opt, _ := redis.ParseURL(url)
	l := &Limiter{Redis: redis.NewClient(opt), GlobalCap: -1, Now: time.Now}
	var n atomic.Int64
	run := fmt.Sprint(time.Now().UnixNano())
	b.SetParallelism(256)
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			i := n.Add(1)
			a := ask(fmt.Sprint(run, "-", i%200), fmt.Sprint(i))
			a.BudgetMicro = 1e12
			if _, err := l.Admit(context.Background(), a); err != nil {
				b.Error(err)
			}
			if err := l.Settle(context.Background(), a.TeamID, l.Period(), a.RequestID, 5, 10); err != nil {
				b.Error(err)
			}
		}
	})
}
