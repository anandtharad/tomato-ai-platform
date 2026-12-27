// Package limits enforces request rates and budgets in Redis.
package limits

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

//go:embed admit.lua
var admitSrc string

//go:embed settle.lua
var settleSrc string

//go:embed seed.lua
var seedSrc string

//go:embed correct.lua
var correctSrc string

var (
	admitScript   = redis.NewScript(admitSrc)
	settleScript  = redis.NewScript(settleSrc)
	seedScript    = redis.NewScript(seedSrc)
	correctScript = redis.NewScript(correctSrc)
	// IST: a team's month ends at midnight in India, not in Greenwich.
	IST = time.FixedZone("IST", 5*3600+1800)
)

const (
	holdTTL     = 5 * time.Minute // longer than the longest allowed request
	periodTTL   = 40 * 24 * time.Hour
	sendTimeout = 2 * time.Second
)

type Limiter struct {
	Redis     redis.UniversalClient
	GlobalCap int64 // micro-INR per day across all teams, -1 for none
	Now       func() time.Time

	// Books rebuilds a balance that Redis has lost. Without it, budgets are Redis's alone:
	// NoBooks says that this is so on purpose, and that the ledger will miss what is spent.
	Books   Books
	NoBooks bool

	start sync.Once
	jobs  chan *job
	warms sync.Map // Account -> *sync.Mutex: one rebuild at a time
}

type Ask struct {
	TeamID, KeyID, RequestID string
	RPM                      int
	EstMicro                 int64
	EstTokens                int
	BudgetMicro              int64 // -1 for none
	TokenBudget              int64 // -1 for none
	HardStop                 bool
}

type Decision struct {
	Verdict       string // ok, rate, budget, tokens, global
	RetryAfter    time.Duration
	RemainingReqs int
	SpentMicro    int64
	ReservedMicro int64
	Period        string // the team's month
	Day           string // the platform's day, empty if it has no cap
}

func (l *Limiter) Period() string { return l.Now().In(IST).Format("2006-01") }

// Day is the platform's day, in India.
func (l *Limiter) Day() string { return l.Now().In(IST).Format("2006-01-02") }

// PeriodEnd is when the current budget month resets.
func (l *Limiter) PeriodEnd() time.Time {
	n := l.Now().In(IST)
	return time.Date(n.Year(), n.Month()+1, 1, 0, 0, 0, 0, IST)
}

func (l *Limiter) budgetKeys(team, period string) []string {
	b := fmt.Sprintf("bud:{%s}:%s", team, period) // braces keep a team on one Redis Cluster node
	return []string{b, b + ":exp", b + ":res"}
}

func platformKeys(day string) []string {
	return []string{"day:{platform}:" + day, "day:{platform}:" + day + ":exp", "day:{platform}:" + day + ":res"}
}

// Admit holds a request's likely cost against its team's month and the platform's
// day, or says which limit it would break.
func (l *Limiter) Admit(ctx context.Context, a Ask) (Decision, error) {
	d := Decision{Period: l.Period()}
	if l.GlobalCap >= 0 {
		d.Day = l.Day()
	}
	return l.hold(ctx, a, d)
}

// Raise changes what an admitted request holds, before it costs more than was
// planned. Unless the verdict is ok, the hold is as it was.
func (l *Limiter) Raise(ctx context.Context, a Ask, d Decision, from Ask) (Decision, error) {
	got, err := l.hold(ctx, a, d)
	if err == nil && got.Verdict != "ok" && got.Verdict != "rate" {
		_, err = l.hold(ctx, from, d) // one of the two may have been raised
	}
	return got, err
}

func (l *Limiter) hold(ctx context.Context, a Ask, d Decision) (Decision, error) {
	ledger := ""
	if l.Books != nil {
		ledger = "1"
	} else if l.NoBooks {
		ledger = "0"
	}
	type answer struct {
		n   [5]int64
		v   string
		err error
	}
	once := func(keys []string, rpm int, budget, tokens int64, hard bool) (r answer) {
		stop := 0
		if hard {
			stop = 1
		}
		raw, err := l.run(ctx, admitScript, keys, rpm, a.RequestID, a.EstMicro, a.EstTokens, budget, tokens, stop,
			holdTTL.Milliseconds(), int(periodTTL.Seconds()), ledger)
		v, _ := raw.([]any)
		if err != nil || len(v) != 5 {
			r.err = errors.Join(err, errors.New("budget script gave no answer"))
			return r
		}
		for i := 1; i < 5; i++ {
			r.n[i], _ = v[i].(int64)
		}
		r.v, _ = v[0].(string)
		return r
	}
	ask := func(of Account, keys []string, rpm int, budget, tokens int64, hard bool) answer {
		r := once(keys, rpm, budget, tokens, hard)
		if r.v == "cold" {
			if err := l.warm(ctx, of); err != nil {
				return answer{err: fmt.Errorf("the balance could not be rebuilt: %w", err)}
			}
			if r = once(keys, rpm, budget, tokens, hard); r.v == "cold" {
				r.err = errors.New("the balance was lost again")
			}
		}
		return r
	}
	// Both are asked at once, so they travel to Redis together.
	platform := make(chan answer, 1)
	if d.Day != "" {
		go func() {
			platform <- ask(Account{TeamID: platformTeam, Day: d.Day}, platformKeys(d.Day), 0, l.GlobalCap, -1, true)
		}()
	} else {
		platform <- answer{v: "ok"}
	}
	team := ask(Account{TeamID: a.TeamID, Period: d.Period}, append(l.budgetKeys(a.TeamID, d.Period), "rl:{"+a.TeamID+"}:"+a.KeyID), a.RPM, a.BudgetMicro, a.TokenBudget, a.HardStop)
	all := <-platform
	d.Verdict, d.RetryAfter, d.RemainingReqs = team.v, time.Duration(team.n[1])*time.Millisecond, int(team.n[2])
	d.SpentMicro, d.ReservedMicro = team.n[3], team.n[4]
	if d.Verdict == "ok" && all.v == "budget" {
		d.Verdict = "global"
	}
	return d, errors.Join(team.err, all.err)
}

// Release gives back whatever a refused request may hold.
func (l *Limiter) Release(ctx context.Context, team string, d Decision, requestID string) error {
	return l.settle(ctx, team, d, requestID, 0, 0, 0)
}

// Settle swaps the hold for the actual cost. Repeating it is harmless.
func (l *Limiter) Settle(ctx context.Context, team string, d Decision, requestID string, micro int64, tokens int) error {
	return l.settle(ctx, team, d, requestID, micro, tokens, 1)
}

func (l *Limiter) settle(ctx context.Context, team string, d Decision, requestID string, micro int64, tokens, count int) error {
	one := func(keys []string) error {
		_, err := l.run(ctx, settleScript, keys, requestID, micro, tokens, int(periodTTL.Seconds()), count)
		return err
	}
	platform := make(chan error, 1)
	if d.Day != "" {
		go func() { platform <- one(platformKeys(d.Day)) }()
	} else {
		platform <- nil
	}
	return errors.Join(one(l.budgetKeys(team, d.Period)), <-platform)
}

type Usage struct {
	SpentMicro, ReservedMicro, Tokens, Requests int64
}

// sweep closes holds that have expired, as the next request would.
func (l *Limiter) sweep(ctx context.Context, keys []string) {
	if n, err := l.Redis.ZCount(ctx, keys[1], "-inf", strconv.FormatInt(time.Now().UnixMilli(), 10)).Result(); err == nil && n > 0 {
		sweep := "usage:sweep" // held and released in one go; the script does the rest
		if _, err := l.run(ctx, admitScript, keys, 0, sweep, 0, 0, -1, -1, 0, holdTTL.Milliseconds(), int(periodTTL.Seconds()), ""); err == nil {
			_, _ = l.run(ctx, settleScript, keys, sweep, 0, 0, int(periodTTL.Seconds()), 0)
		}
	}
}

// Usage also closes holds that have expired, so a quiet team's figures settle too.
func (l *Limiter) Usage(ctx context.Context, team string) (Usage, error) {
	keys := l.budgetKeys(team, l.Period())
	l.sweep(ctx, keys)
	m, err := l.Redis.HGetAll(ctx, keys[0]).Result()
	if err == nil && l.Books != nil && m["led"] == "" { // forgotten, or never known
		if l.warm(ctx, Account{TeamID: team, Period: l.Period()}) == nil {
			m, err = l.Redis.HGetAll(ctx, keys[0]).Result()
		}
	}
	n := func(k string) int64 { v, _ := strconv.ParseInt(m[k], 10, 64); return v }
	return Usage{n("spent"), n("reserved"), n("tok"), n("requests")}, err
}
