// Package limits enforces request rates and budgets in Redis.
package limits

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

//go:embed admit.lua
var admitSrc string

//go:embed settle.lua
var settleSrc string

var (
	admitScript  = redis.NewScript(admitSrc)
	settleScript = redis.NewScript(settleSrc)
	// IST: a team's month ends at midnight in India, not in Greenwich.
	IST = time.FixedZone("IST", 5*3600+1800)
)

const (
	reservationTTL = 5 * time.Minute // longer than the longest allowed request
	periodTTL      = 40 * 24 * time.Hour
	sendTimeout    = 2 * time.Second
	globalFor      = time.Second // how long a reading of the platform total is trusted
)

type Limiter struct {
	Redis     redis.UniversalClient
	GlobalCap int64 // micro-INR per day across all teams, -1 for none
	Now       func() time.Time

	start sync.Once
	jobs  chan *job

	mu     sync.Mutex
	total  int64 // platform spend today, as last read plus what we added since
	day    string
	readAt time.Time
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
	Period        string
}

func (l *Limiter) Period() string { return l.Now().In(IST).Format("2006-01") }

func (l *Limiter) globalKey() string { return "spend:global:" + l.Now().In(IST).Format("2006-01-02") }

// overCap checks the platform's daily cap. It is one number for every team, so
// reading it for each request would tie all teams to one Redis. Reading it once a
// second instead means spending can pass the cap by about a second's worth.
func (l *Limiter) overCap(ctx context.Context) (bool, error) {
	if l.GlobalCap < 0 {
		return false, nil
	}
	key := l.globalKey()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.day != key || time.Since(l.readAt) > globalFor {
		n, err := l.Redis.Get(ctx, key).Int64()
		if err != nil && !errors.Is(err, redis.Nil) {
			return false, err
		}
		l.total, l.day, l.readAt = n, key, time.Now()
	}
	return l.total >= l.GlobalCap, nil
}

// PeriodEnd is when the current budget month resets.
func (l *Limiter) PeriodEnd() time.Time {
	n := l.Now().In(IST)
	return time.Date(n.Year(), n.Month()+1, 1, 0, 0, 0, 0, IST)
}

func (l *Limiter) budgetKeys(team, period string) []string {
	b := fmt.Sprintf("bud:{%s}:%s", team, period) // braces keep a team on one Redis Cluster node
	return []string{b, b + ":exp", b + ":res"}
}

func (l *Limiter) Admit(ctx context.Context, a Ask) (Decision, error) {
	d := Decision{Period: l.Period()}
	hard := 0
	if a.HardStop {
		hard = 1
	}
	if over, err := l.overCap(ctx); err != nil {
		return d, err
	} else if over {
		d.Verdict = "global"
		return d, nil
	}
	keys := append([]string{"rl:{" + a.TeamID + "}:" + a.KeyID}, l.budgetKeys(a.TeamID, d.Period)...)
	raw, err := l.run(ctx, admitScript, keys, a.RPM, a.RequestID, a.EstMicro, a.EstTokens, a.BudgetMicro,
		a.TokenBudget, hard, reservationTTL.Milliseconds(), int(periodTTL.Seconds()))
	if err != nil {
		return d, err
	}
	v, _ := raw.([]any)
	if len(v) != 5 {
		return d, fmt.Errorf("admit: unexpected reply %v", raw)
	}
	var n [5]int64
	for i := 1; i < 5; i++ {
		n[i], _ = v[i].(int64)
	}
	d.Verdict, _ = v[0].(string)
	d.RetryAfter, d.RemainingReqs = time.Duration(n[1])*time.Millisecond, int(n[2])
	d.SpentMicro, d.ReservedMicro = n[3], n[4]
	return d, nil
}

// Settle swaps the reservation for the actual cost. Call once per admitted request.
func (l *Limiter) Settle(ctx context.Context, team, period, requestID string, micro int64, tokens int) error {
	if micro > 0 {
		key := l.globalKey()
		l.mu.Lock()
		if l.day == key {
			l.total += micro
		}
		l.mu.Unlock()
		_, err := l.Redis.Pipelined(ctx, func(p redis.Pipeliner) error {
			p.IncrBy(ctx, key, micro)
			p.Expire(ctx, key, 48*time.Hour)
			return nil
		})
		if err != nil {
			slog.Error("platform total not updated", "micro_inr", micro, "err", err)
		}
	}
	_, err := l.run(ctx, settleScript, l.budgetKeys(team, period), requestID, micro, tokens, int(periodTTL.Seconds()))
	return err
}

type Usage struct {
	SpentMicro, ReservedMicro, Tokens, Requests int64
}

func (l *Limiter) Usage(ctx context.Context, team string) (Usage, error) {
	m, err := l.Redis.HGetAll(ctx, l.budgetKeys(team, l.Period())[0]).Result()
	n := func(k string) int64 { v, _ := strconv.ParseInt(m[k], 10, 64); return v }
	return Usage{n("spent"), n("reserved"), n("tok"), n("requests")}, err
}
