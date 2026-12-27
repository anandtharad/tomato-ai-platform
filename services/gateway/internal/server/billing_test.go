package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"tomato/gateway/internal/limits"
	"tomato/gateway/internal/llm"
)

// Midnight passes between admitting a request and calling the provider. The ledger must
// name the accounts that hold it, not the ones the clock names now.
func TestALedgerRowBelongsToTheDayThatAdmittedIt(t *testing.T) {
	after := time.Date(2027, 1, 1, 0, 0, 1, 0, limits.IST)
	s := &Server{Limits: &limits.Limiter{Now: func() time.Time { return after }}}
	b := s.covering(context.Background(), limits.Ask{TeamID: "t", RequestID: "r"}, &limits.Decision{Verdict: "ok", Period: "2026-12", Day: "2026-12-31"})
	if b.row.Period != "2026-12" || b.row.Day != "2026-12-31" {
		t.Errorf("filed under %s and %s", b.row.Period, b.row.Day)
	}
	if b = s.covering(context.Background(), limits.Ask{}, nil); b.row.Day != "2027-01-01" { // Redis is down: there is no hold
		t.Errorf("filed under %s", b.row.Day)
	}
}

// away makes the first commands fail, as if Redis could not be reached.
type away struct{ left atomic.Int64 }

func (a *away) DialHook(next redis.DialHook) redis.DialHook { return next }
func (a *away) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		if a.left.Add(-1) >= 0 {
			err := &net.OpError{Op: "read", Err: errors.New("connection reset")}
			for _, c := range cmds {
				c.SetErr(err)
			}
			return err
		}
		return next(ctx, cmds)
	}
}
func (a *away) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if strings.HasPrefix(cmd.Name(), "eval") && a.left.Add(-1) >= 0 {
			err := &net.OpError{Op: "read", Err: errors.New("connection reset")}
			cmd.SetErr(err)
			return err
		}
		return next(ctx, cmd)
	}
}

func TestARefusedRequestIsNeverCharged(t *testing.T) {
	url := os.Getenv("TEST_REDIS_URL")
	if url == "" {
		t.Skip("TEST_REDIS_URL is not set")
	}
	opt, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	rdb := redis.NewClient(opt)
	defer func() { _ = rdb.Close() }()
	team := fmt.Sprintf("refused-%d", time.Now().UnixNano())
	s := &Server{Limits: &limits.Limiter{Redis: rdb, GlobalCap: -1, Now: time.Now}, closing: make(chan struct{})}
	ctx := context.Background()
	d, err := s.Limits.Admit(ctx, limits.Ask{TeamID: team, KeyID: "k", RequestID: "r1", RPM: 10, EstMicro: 500, EstTokens: 10, BudgetMicro: 1000, TokenBudget: -1, HardStop: true})
	if err != nil || d.Verdict != "ok" {
		t.Fatal(d, err)
	}
	hook := &away{}
	hook.left.Store(4)
	rdb.AddHook(hook)
	s.release(team, d, "r1")
	if s.unsettled.Load() != 1 {
		t.Error("nobody can see that something is waiting")
	}
	done := make(chan struct{})
	go func() { s.settles.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("never released")
	}
	if u, err := s.Limits.Usage(ctx, team); err != nil || u != (limits.Usage{}) {
		t.Fatalf("%+v %v", u, err)
	}
	if hook.left.Load() > 0 {
		t.Fatal("Redis was never away")
	}
}

func TestACountThatCannotBeTrueIsNotBelieved(t *testing.T) {
	cached := func(read int) *llm.PromptDetails { return &llm.PromptDetails{CachedTokens: read} }
	for _, c := range []struct {
		u     llm.Usage
		ok    bool
		total int
	}{
		{llm.Usage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120}, true, 120},
		{llm.Usage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 170}, true, 170}, // some count thinking in the total alone
		{llm.Usage{PromptTokens: 100, CompletionTokens: 20}, true, 120},
		{llm.Usage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: -5}, true, 120},
		{llm.Usage{PromptTokens: 100, CompletionTokens: 0, TotalTokens: 100, PromptTokensDetails: cached(90)}, true, 100},
		{llm.Usage{PromptTokens: 100, CompletionTokens: -1, TotalTokens: 99}, false, 0},
		{llm.Usage{PromptTokens: -3, CompletionTokens: 10, TotalTokens: 7}, false, 0},
		{llm.Usage{PromptTokens: 100, CompletionTokens: 2_000_000_000, TotalTokens: 2_000_000_100}, false, 0},
		{llm.Usage{PromptTokens: 2_000_000_000, CompletionTokens: 1}, false, 0},
		{llm.Usage{PromptTokens: 100, CompletionTokens: 1, PromptTokensDetails: cached(500)}, false, 0},
		{llm.Usage{PromptTokens: 100, CompletionTokens: 1, PromptTokensDetails: cached(-500)}, false, 0},
	} {
		got, ok := believable(c.u, 1)
		if ok != c.ok || ok && got.TotalTokens != c.total {
			t.Errorf("%+v: %v, total %d", c.u, ok, got.TotalTokens)
		}
	}
}
