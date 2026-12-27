package ledger_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"tomato/gateway/internal/ledger"
	"tomato/gateway/internal/limits"
	"tomato/gateway/internal/store"
)

type rig struct {
	t     *testing.T
	pool  *pgxpool.Pool
	redis *redis.Client
	book  *ledger.Book
	lim   *limits.Limiter
	team  string
	now   time.Time
}

func setup(t *testing.T) *rig {
	t.Helper()
	db, rd := os.Getenv("TEST_DATABASE_URL"), os.Getenv("TEST_REDIS_URL")
	if db == "" || rd == "" {
		t.Skip("TEST_DATABASE_URL and TEST_REDIS_URL are not set")
	}
	ctx := context.Background()
	st, err := store.Open(ctx, db, strings.Repeat("x", 32))
	if err != nil {
		t.Fatal(err)
	}
	opt, err := redis.ParseURL(rd)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, pool: st.Pool(), redis: redis.NewClient(opt), team: fmt.Sprintf("%s-%d", t.Name(), time.Now().UnixNano()),
		// A day of its own, so that tests do not see each other's spending on the platform.
		now: time.Now().AddDate(1, 0, rand.IntN(3_000_000))}
	r.book = ledger.New(st.Pool())
	r.lim = r.limiter()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		r.book.Drain(ctx)
		_ = r.redis.Close()
		st.Close()
	})
	return r
}

func (r *rig) limiter() *limits.Limiter {
	return &limits.Limiter{Redis: r.redis, GlobalCap: 1e12, Now: func() time.Time { return r.now }, Books: r.book}
}

func (r *rig) row(id string, n int, held int64) ledger.Row {
	return ledger.Row{ID: fmt.Sprintf("%s-%s:%d", r.team, id, n), RequestID: r.team + "-" + id, TeamID: r.team, Period: r.lim.Period(), Day: r.lim.Day(), Kind: ledger.Call, Provider: "p", Model: "m",
		HeldMicro: held, HeldTokens: held / 10, At: time.Now()}
}

func (r *rig) ask(id string, est int64) limits.Ask {
	return limits.Ask{TeamID: r.team, KeyID: "k", RequestID: r.team + "-" + id, RPM: 1e6, EstMicro: est, EstTokens: int(est / 10), BudgetMicro: 1000, TokenBudget: -1, HardStop: true}
}

func (r *rig) admit(id string, est int64) limits.Decision {
	r.t.Helper()
	d, err := r.lim.Admit(context.Background(), r.ask(id, est))
	if err != nil {
		r.t.Fatal(err)
	}
	return d
}

func (r *rig) open(x ledger.Row) {
	r.t.Helper()
	if err := r.book.Open(context.Background(), x); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) shut(x ledger.Row, state string, micro int64) {
	x.State, x.ChargedMicro, x.Tokens = state, micro, micro/10
	r.book.Close(x)
}

func (r *rig) settle(id string, d limits.Decision, micro int64) {
	r.t.Helper()
	if err := r.lim.Settle(context.Background(), r.team, d, r.team+"-"+id, micro, int(micro/10)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) stored() {
	r.t.Helper()
	for i := 0; r.book.Pending() > 0; i++ {
		if i > 500 {
			r.t.Fatal("rows were never stored")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// total is what the ledger says, by plain arithmetic.
func (r *rig) total() (n int64) {
	r.t.Helper()
	if err := r.pool.QueryRow(context.Background(), "SELECT coalesce(sum(charged_micro), 0)::bigint FROM ledger WHERE team_id = $1", r.team).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func (r *rig) spent() limits.Usage {
	r.t.Helper()
	u, err := r.lim.Usage(context.Background(), r.team)
	if err != nil {
		r.t.Fatal(err)
	}
	return u
}

func redisZ(score float64, member string) redis.Z { return redis.Z{Score: score, Member: member} }

func (r *rig) wipe() {
	r.t.Helper()
	keys, _ := r.redis.Keys(context.Background(), "*{"+r.team+"}*").Result()
	keys = append(keys, "day:{platform}:"+r.lim.Day(), "day:{platform}:"+r.lim.Day()+":exp", "day:{platform}:"+r.lim.Day()+":res")
	if err := r.redis.Del(context.Background(), keys...).Err(); err != nil {
		r.t.Fatal(err)
	}
}

func TestARowIsThereBeforeTheCall(t *testing.T) {
	r := setup(t)
	x := r.row("a", 1, 100)
	r.open(x)
	var state string
	if err := r.pool.QueryRow(context.Background(), "SELECT state FROM ledger WHERE id = $1", x.ID).Scan(&state); err != nil || state != "open" {
		t.Fatal(state, err)
	}
}

func TestClosingAgainChangesNothing(t *testing.T) {
	r := setup(t)
	x := r.row("a", 1, 100)
	r.open(x)
	for _, micro := range []int64{40, 40, 90} {
		r.shut(x, ledger.Settled, micro)
		r.stored()
	}
	r.shut(x, ledger.Unresolved, 0)
	r.stored()
	if n := r.total(); n != 40 {
		t.Fatalf("charged %d", n)
	}
	// An unresolved call may still be cleared up, once.
	y := r.row("b", 1, 100)
	r.shut(y, ledger.Unresolved, 100) // whose opening was never stored
	r.stored()
	r.open(y) // and turns up late
	r.shut(y, ledger.Settled, 30)
	r.stored()
	r.shut(y, ledger.Settled, 70)
	r.stored()
	if n := r.total(); n != 70 {
		t.Fatalf("charged %d", n)
	}
}

func TestTheAccountCannotBeRewritten(t *testing.T) {
	r := setup(t)
	x := r.row("a", 1, 100)
	r.open(x)
	r.shut(x, ledger.Settled, 40)
	r.stored()
	for _, q := range []string{"UPDATE ledger SET charged_micro = 0 WHERE id = $1", "UPDATE ledger SET state = 'open' WHERE id = $1", "UPDATE ledger SET team_id = 'x' WHERE id = $1", "DELETE FROM ledger WHERE id = $1"} {
		if _, err := r.pool.Exec(context.Background(), q, x.ID); err == nil {
			t.Errorf("allowed: %s", q)
		}
	}
	if r.total() != 40 {
		t.Error("the account changed")
	}
}

func TestManyAtOnceShareCommits(t *testing.T) {
	r := setup(t)
	var wg sync.WaitGroup
	for i := range 800 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			x := r.row(fmt.Sprint(i), 1, 100)
			if err := r.book.Open(context.Background(), x); err != nil {
				t.Error(err)
			}
			r.shut(x, ledger.Settled, 7)
		}()
	}
	wg.Wait()
	r.stored()
	if n := r.total(); n != 5600 {
		t.Fatalf("charged %d", n)
	}
}

func TestALostRedisGetsItsBalanceBack(t *testing.T) {
	r := setup(t)
	for i := range 4 { // ₹0.0009 of ₹0.001
		id := fmt.Sprint(i)
		d := r.admit(id, 225)
		x := r.row(id, 1, 225)
		r.open(x)
		r.shut(x, ledger.Settled, 225)
		r.settle(id, d, 225)
	}
	running := r.admit("running", 60)
	x := r.row("running", 1, 60)
	r.open(x)
	r.stored()
	before := r.spent()
	r.wipe()
	if after := r.spent(); after != before { // whoever only looks must not see an empty account either
		t.Fatalf("before %+v, after %+v", before, after)
	}
	r.wipe()
	if d := r.admit("greedy", 50); d.Verdict != "budget" { // 900 spent, 60 running, 50 asked for
		t.Fatalf("a request got in on a forgotten budget: %+v", d)
	}
	if after := r.spent(); after != before {
		t.Fatalf("before %+v, after %+v", before, after)
	}
	r.shut(x, ledger.Settled, 55)
	r.settle("running", running, 55)
	r.stored()
	if u := r.spent(); u.SpentMicro != 955 || u.ReservedMicro != 0 || r.total() != 955 {
		t.Fatalf("%+v, ledger %d", u, r.total())
	}
}

// Of a crowd that arrives right after the loss, no more get in than the budget allows.
func TestACrowdAfterALossCannotOverspend(t *testing.T) {
	r := setup(t)
	d := r.admit("a", 700)
	x := r.row("a", 1, 700)
	r.open(x)
	r.shut(x, ledger.Settled, 700)
	r.settle("a", d, 700)
	r.stored()
	r.wipe()
	other := r.limiter() // a second gateway
	var in atomic.Int64
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l := r.lim
			if i%2 == 1 {
				l = other
			}
			if d, err := l.Admit(context.Background(), r.ask("c"+fmt.Sprint(i), 100)); err != nil {
				t.Error(err)
			} else if d.Verdict == "ok" {
				in.Add(1)
			}
		}()
	}
	wg.Wait()
	if in.Load() != 3 {
		t.Fatalf("%d got in, 3 fit", in.Load())
	}
}

func TestABalanceFromBeforeTheLedgerIsBroughtIn(t *testing.T) {
	r := setup(t)
	old := &limits.Limiter{Redis: r.redis, GlobalCap: 1e12, Now: r.lim.Now}
	d, err := old.Admit(context.Background(), r.ask("old", 400))
	if err != nil || d.Verdict != "ok" {
		t.Fatal(d, err)
	}
	if err := old.Settle(context.Background(), r.team, d, r.team+"-old", 400, 40); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 20 { // two gateways start at once
		wg.Add(1)
		go func() {
			defer wg.Done()
			l := r.limiter()
			if _, err := l.Admit(context.Background(), r.ask(fmt.Sprint(i), 1)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := r.total(); n != 400 {
		t.Fatalf("the ledger has %d of the 400 spent before", n)
	}
	var day int64
	_ = r.pool.QueryRow(context.Background(), "SELECT sum(charged_micro)::bigint FROM ledger WHERE day = $1", r.lim.Day()).Scan(&day)
	if day != 400 {
		t.Fatalf("the platform's day has %d", day)
	}
}

func (r *rig) check(k *ledger.Checker) (mine int) {
	r.t.Helper()
	got, err := k.Run(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	for _, d := range got {
		if d.TeamID == r.team {
			mine++
		}
	}
	return mine
}

func TestAnOldCopyOfRedisIsCorrected(t *testing.T) {
	r := setup(t)
	d := r.admit("a", 500)
	x := r.row("a", 1, 500)
	r.open(x)
	r.shut(x, ledger.Settled, 500)
	r.settle("a", d, 500)
	r.stored()
	key := "bud:{" + r.team + "}:" + r.lim.Period()
	r.redis.HSet(context.Background(), key, "spent", 100) // as it was a while ago
	k := &ledger.Checker{Pool: r.pool, Limits: r.lim}

	busy := r.admit("busy", 10)
	if r.check(k)+r.check(k) != 0 {
		t.Fatal("corrected while a request was running")
	}
	r.settle("busy", busy, 0)
	if r.check(k) != 0 || r.spent().SpentMicro != 100 {
		t.Fatal("corrected at first sight")
	}
	if r.check(k) != 1 || r.spent().SpentMicro != 500 {
		t.Fatalf("not corrected: %+v", r.spent())
	}
}

func TestCallsOfADeadGatewayAreCharged(t *testing.T) {
	r := setup(t)
	x := r.row("dead", 1, 100)
	x.At = time.Now().Add(-11 * time.Minute)
	young := r.row("alive", 1, 100)
	r.open(x)
	r.open(young)
	k := &ledger.Checker{Pool: r.pool, Limits: r.lim}
	if _, err := k.Abandoned(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := r.total(); n != 100 {
		t.Fatalf("charged %d", n)
	}
	r.shut(x, ledger.Settled, 35) // it was only cut off, and comes back
	r.stored()
	if n := r.total(); n != 35 {
		t.Fatalf("charged %d", n)
	}
}

// proxy stands between us and Postgres, and can cut the line.
func proxy(t *testing.T, raw string) (string, *atomic.Bool) {
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	target, cut := u.Host, new(atomic.Bool)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			down, err := ln.Accept()
			if err != nil {
				return
			}
			up, err := net.Dial("tcp", target)
			if cut.Load() || err != nil {
				_ = down.Close()
				continue
			}
			for _, p := range [][2]net.Conn{{up, down}, {down, up}} {
				go func() {
					buf := make([]byte, 32<<10)
					for {
						n, err := p[0].Read(buf)
						if err != nil || cut.Load() {
							_, _ = p[0].Close(), p[1].Close()
							return
						}
						if _, err = p[1].Write(buf[:n]); err != nil && !errors.Is(err, io.EOF) {
							return
						}
					}
				}()
			}
		}
	}()
	u.Host = ln.Addr().String()
	return u.String(), cut
}

func TestNothingIsLostWhilePostgresIsAway(t *testing.T) {
	r := setup(t)
	addr, cut := proxy(t, os.Getenv("TEST_DATABASE_URL"))
	pool, err := pgxpool.New(context.Background(), addr)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	b := ledger.New(pool)
	x, y := r.row("a", 1, 100), r.row("b", 1, 100)
	if err := b.Open(context.Background(), x); err != nil {
		t.Fatal(err)
	}
	cut.Store(true)
	x.State, x.ChargedMicro = ledger.Settled, 42 // it ended while the line was down
	b.Close(x)
	time.Sleep(150 * time.Millisecond)
	at := time.Now()
	if err := b.Open(context.Background(), y); !errors.Is(err, ledger.ErrAway) {
		t.Fatalf("a call was allowed that is written nowhere: %v", err)
	}
	if took := time.Since(at); took > 3500*time.Millisecond {
		t.Errorf("it took %v to say so", took)
	}
	y.State = ledger.Released
	b.Close(y)
	cut.Store(false)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	b.Drain(ctx)
	if n := r.total(); n != 42 || b.Pending() != 0 {
		t.Fatalf("charged %d, %d still waiting", n, b.Pending())
	}
}

// Requests come and go, some with a fallback, some never ending because their gateway
// died; and Redis is wiped at any moment. When everything is quiet again, Redis, the
// ledger and our own tally agree to the last unit.
func TestAnyOrderOfTroubleEndsInTheSameBalance(t *testing.T) {
	r := setup(t)
	seed := uint64(time.Now().UnixNano())
	g := rand.New(rand.NewPCG(seed, 1))
	t.Logf("seed %d", seed)
	for round := range 12 {
		r.team = fmt.Sprintf("mix-%d-%d", seed, round)
		r.now = r.now.AddDate(0, 0, 1)
		type request struct {
			id    string
			d     limits.Decision
			calls []ledger.Row
			cost  int64
		}
		var running []*request
		var tally int64
		wipes := 0
		for step := range 60 {
			switch n := g.IntN(100); {
			case n < 45: // a request arrives, and makes its first call
				q := &request{id: fmt.Sprint(step)}
				if q.d = r.admit(q.id, 20); q.d.Verdict != "ok" {
					continue
				}
				x := r.row(q.id, 1, 20)
				r.open(x)
				q.calls = append(q.calls, x)
				running = append(running, q)
			case n < 60 && len(running) > 0: // its provider fails after some work, and another is asked
				q := running[g.IntN(len(running))]
				paid := g.Int64N(8)
				r.shut(q.calls[len(q.calls)-1], ledger.Settled, paid)
				q.cost, tally = q.cost+paid, tally+paid
				x := r.row(q.id, len(q.calls)+1, 20)
				r.open(x)
				q.calls = append(q.calls, x)
			case n < 92 && len(running) > 0: // it ends
				i := g.IntN(len(running))
				q := running[i]
				running = append(running[:i:i], running[i+1:]...)
				paid := 1 + g.Int64N(20)
				last := q.calls[len(q.calls)-1]
				if g.IntN(2) == 0 { // the two stores are told in either order
					r.shut(last, ledger.Settled, paid)
					r.settle(q.id, q.d, q.cost+paid)
				} else {
					r.settle(q.id, q.d, q.cost+paid)
					r.shut(last, ledger.Settled, paid)
				}
				tally += paid
			case n >= 92:
				r.wipe()
				wipes++
			}
		}
		for _, q := range running { // the rest end too
			r.shut(q.calls[len(q.calls)-1], ledger.Settled, 5)
			r.settle(q.id, q.d, q.cost+5)
			tally += 5
		}
		r.stored()
		if n := r.total(); n != tally {
			t.Fatalf("round %d: the ledger has %d, and %d was spent", round, n, tally)
		}
		// Holds of requests that ended just as Redis was wiped run out by themselves; here
		// they are ended by hand, as five minutes are too long for a test.
		key := "bud:{" + r.team + "}:" + r.lim.Period()
		if r.redis.HExists(context.Background(), key, "led").Val() {
			r.redis.HSet(context.Background(), key, "reserved", 0, "reserved_tok", 0)
			r.redis.Del(context.Background(), key+":exp", key+":res")
		}
		k := &ledger.Checker{Pool: r.pool, Limits: r.lim}
		r.check(k)
		r.check(k)
		r.admit("last", 0) // makes Redis know the balance, should it have been wiped last
		if u := r.spent(); u.SpentMicro != tally {
			t.Fatalf("round %d, %d wipes: Redis has %d, and %d was spent", round, wipes, u.SpentMicro, tally)
		}
	}
}
