package limits

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// Account is one balance: a team's month, or the platform's day.
type Account struct{ TeamID, Period, Day string }

const platformTeam = "platform"

func (l *Limiter) keys(a Account) []string {
	if a.Day != "" {
		return platformKeys(a.Day)
	}
	return l.budgetKeys(a.TeamID, a.Period)
}

// Balance is what an account has spent, and what is running against it.
type Balance struct {
	Micro, Tokens, Requests int64
	Holds                   []Hold
}

type Hold struct {
	RequestID     string
	Micro, Tokens int64
	Age           time.Duration
}

// Books is the account that survives Redis. kept is what Redis still has, if anything.
type Books interface {
	Rebuild(ctx context.Context, a Account, kept Balance) (Balance, error)
}

// warm gives Redis a balance it does not have. Of many requests that find it missing, one
// reads the ledger and the others wait for it.
func (l *Limiter) warm(ctx context.Context, a Account) error {
	m, _ := l.warms.LoadOrStore(a, new(sync.Mutex))
	turn := m.(*sync.Mutex)
	turn.Lock()
	defer turn.Unlock()
	keys := l.keys(a)
	kept, led, _, err := l.read(ctx, keys[0])
	if err != nil || led {
		return err
	}
	b, err := l.Books.Rebuild(ctx, a, kept)
	if err != nil {
		return err
	}
	args := []any{b.Micro, b.Tokens, int(periodTTL.Seconds()), b.Requests}
	for _, h := range b.Holds {
		args = append(args, h.RequestID, h.Micro, h.Tokens, max(time.Second, holdTTL-h.Age).Milliseconds())
	}
	_, err = l.run(ctx, seedScript, keys, args...)
	return err
}

func (l *Limiter) read(ctx context.Context, key string) (b Balance, led, idle bool, err error) {
	v, err := l.Redis.HMGet(ctx, key, "spent", "tok", "reserved", "reserved_tok", "led").Result()
	if err != nil {
		return b, false, false, err
	}
	n := func(i int) int64 { s, _ := v[i].(string); x, _ := strconv.ParseInt(s, 10, 64); return x }
	return Balance{Micro: n(0), Tokens: n(1)}, v[4] != nil, n(2) == 0 && n(3) == 0, nil
}

// Look reads a balance. It is quiet when nothing is running against it, neither money nor
// tokens, and when Redis does not know it at all there is nothing to compare. Holds that
// have expired are closed first: a team that is refused for them sends nothing that would.
func (l *Limiter) Look(ctx context.Context, a Account) (b Balance, quiet bool, err error) {
	keys := l.keys(a)
	l.sweep(ctx, keys)
	b, led, idle, err := l.read(ctx, keys[0])
	return b, led && idle, err
}

// Correct sets a balance to what the ledger says, unless it has moved since it was read.
func (l *Limiter) Correct(ctx context.Context, a Account, read, want Balance) (bool, error) {
	n, err := correctScript.Run(ctx, l.Redis, l.keys(a)[:1], read.Micro, read.Tokens, want.Micro, want.Tokens).Int()
	if err == redis.Nil {
		err = nil
	}
	return n == 1, err
}
