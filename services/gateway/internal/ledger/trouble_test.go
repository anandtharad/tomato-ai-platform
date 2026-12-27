package ledger_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/url"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"tomato/gateway/internal/ledger"
	"tomato/gateway/internal/limits"
)

// Between admitting a request and correcting a balance there are six steps in two stores.
// Each test here breaks one of the gaps between them.

// deaf stands between us and Postgres. What we say arrives, and once mute is set what it
// answers does not: it has done as asked, and we cannot know.
func deaf(t *testing.T, raw string) (string, *atomic.Bool) {
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	target, mute := u.Host, new(atomic.Bool)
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
			if err != nil {
				_ = down.Close()
				continue
			}
			for _, p := range []struct {
				from, to net.Conn
				answers  bool
			}{{down, up, false}, {up, down, true}} {
				go func() {
					buf := make([]byte, 32<<10)
					for {
						n, err := p.from.Read(buf)
						if err != nil || p.answers && mute.Load() {
							_, _ = p.from.Close(), p.to.Close()
							return
						}
						if _, err := p.to.Write(buf[:n]); err != nil {
							return
						}
					}
				}()
			}
		}
	}()
	u.Host = ln.Addr().String()
	return u.String(), mute
}

func (r *rig) state(id string) (state string, charged int64) {
	r.t.Helper()
	if err := r.pool.QueryRow(context.Background(), "SELECT state, charged_micro FROM ledger WHERE id = $1", id).Scan(&state, &charged); err != nil {
		r.t.Fatal(id, err)
	}
	return state, charged
}

func TestAnAcknowledgementThatIsLost(t *testing.T) {
	r := setup(t)
	addr, mute := deaf(t, os.Getenv("TEST_DATABASE_URL"))
	pool, err := pgxpool.New(context.Background(), addr)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	b := ledger.New(pool)
	if err := b.Open(context.Background(), r.row("warm", 1, 1)); err != nil { // so that the statement is known
		t.Fatal(err)
	}
	mute.Store(true)
	x := r.row("a", 1, 100)
	if err := b.Open(context.Background(), x); !errors.Is(err, ledger.ErrAway) {
		t.Fatalf("the call was allowed: %v", err)
	}
	if s, _ := r.state(x.ID); s != ledger.Open {
		t.Fatalf("the test did not do what it says: the row is %q", s)
	}
	mute.Store(false)
	x.State = ledger.Released // it was never called
	b.Close(x)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	b.Drain(ctx)
	if s, n := r.state(x.ID); s != ledger.Released || n != 0 {
		t.Fatalf("%s, charged %d", s, n)
	}
}

// Writers lose their connections again and again, before and after their commits.
func TestWritersThatFailInTurn(t *testing.T) {
	r := setup(t)
	name := fmt.Sprintf("storm-%d", time.Now().UnixNano())
	cfg, err := pgxpool.ParseConfig(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["application_name"] = name
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	b := ledger.New(pool)
	stop := make(chan struct{})
	var killed atomic.Int64
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(400 * time.Millisecond):
				tag, _ := r.pool.Exec(context.Background(), "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE application_name = $1 ORDER BY random() LIMIT 1", name)
				killed.Add(tag.RowsAffected())
			}
		}
	}()
	var want atomic.Int64
	var wg sync.WaitGroup
	for i := range 600 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			time.Sleep(time.Duration(i) * 5 * time.Millisecond)
			x := r.row(fmt.Sprint(i), 1, 100)
			if b.Open(context.Background(), x) != nil {
				x.State = ledger.Released
				b.Close(x)
				return
			}
			want.Add(7)
			x.State, x.ChargedMicro = ledger.Settled, 7
			b.Close(x)
		}()
	}
	wg.Wait()
	close(stop)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	b.Drain(ctx)
	var rows, open int
	_ = r.pool.QueryRow(context.Background(), "SELECT count(*), count(*) FILTER (WHERE state = 'open') FROM ledger WHERE team_id = $1", r.team).Scan(&rows, &open)
	t.Logf("%d connections were cut; %d of 600 calls were allowed", killed.Load(), want.Load()/7)
	if killed.Load() < 4 || want.Load() < 7*50 || rows != 600 || open != 0 || r.total() != want.Load() {
		t.Fatalf("%d rows, %d open, charged %d of %d", rows, open, r.total(), want.Load())
	}
}

// spend makes one settled call that both stores know of.
func (r *rig) spend(id string, micro int64) { r.t.Helper(); r.spendAt(id, micro, time.Now()) }

// raw is what Redis has, without the tidying up that asking politely brings.
func (r *rig) raw() (n int64) {
	r.t.Helper()
	n, err := r.redis.HGet(context.Background(), r.key(), "spent").Int64()
	if err != nil {
		r.t.Fatal(err)
	}
	return n
}

// longAgo makes every row of the team an old one, so that nothing about it has moved.
func (r *rig) longAgo() {
	r.t.Helper()
	err := pgx.BeginFunc(context.Background(), r.pool, func(tx pgx.Tx) error {
		for _, q := range []string{"ALTER TABLE ledger DISABLE TRIGGER ledger_guard", "UPDATE ledger SET opened_at = now() - interval '2 hours', closed_at = CASE WHEN closed_at IS NOT NULL THEN now() - interval '2 hours' END WHERE team_id = '" + r.team + "'", "ALTER TABLE ledger ENABLE TRIGGER ledger_guard"} {
			if _, err := tx.Exec(context.Background(), q); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) spendAt(id string, micro int64, at time.Time) {
	r.t.Helper()
	d := r.admit(id, micro)
	x := r.row(id, 1, micro)
	x.At = at
	r.open(x)
	r.shut(x, ledger.Settled, micro)
	r.settle(id, d, micro)
	r.stored()
}

func (r *rig) key() string { return "bud:{" + r.team + "}:" + r.lim.Period() }

func TestTwoCheckersAtOnceCorrectOnce(t *testing.T) {
	r := setup(t)
	r.spend("a", 500)
	a := &ledger.Checker{Pool: r.pool, Limits: r.lim}
	b := &ledger.Checker{Pool: r.pool, Limits: r.limiter()}
	for round := range 15 {
		r.redis.HSet(context.Background(), r.key(), "spent", 100+round)
		if r.check(a)+r.check(b) != 0 {
			t.Fatal("corrected at first sight")
		}
		var fixed atomic.Int64
		var wg sync.WaitGroup
		for _, k := range []*ledger.Checker{a, b} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				got, err := k.Run(context.Background())
				if err != nil {
					t.Error(err)
				}
				for _, d := range got {
					if d.TeamID == r.team && d.Fixed {
						fixed.Add(1)
					}
				}
			}()
		}
		wg.Wait()
		if fixed.Load() != 1 || r.spent().SpentMicro != 500 {
			t.Fatalf("round %d: corrected %d times, %d spent", round, fixed.Load(), r.spent().SpentMicro)
		}
		r.check(a)
		r.check(b) // both see that all is well, and forget
	}
}

// A console that dies while it checks leaves either the old balance or the right one.
func TestACheckerThatDiesHalfWay(t *testing.T) {
	r := setup(t)
	r.spend("a", 500)
	for round := range 25 {
		r.redis.HSet(context.Background(), r.key(), "spent", 100)
		k := &ledger.Checker{Pool: r.pool, Limits: r.lim}
		r.check(k)
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(rand.IntN(6000))*time.Microsecond)
		_, _ = k.Run(ctx)
		cancel()
		if n := r.spent().SpentMicro; n != 100 && n != 500 {
			t.Fatalf("round %d: half a correction, %d", round, n)
		}
		next := &ledger.Checker{Pool: r.pool, Limits: r.lim} // which knows nothing of the first
		r.check(next)
		r.check(next)
		if n := r.spent().SpentMicro; n != 500 {
			t.Fatalf("round %d: %d after a restart", round, n)
		}
	}
}

func TestTokensAloneKeepAnAccountBusy(t *testing.T) {
	r := setup(t)
	r.spend("a", 500)
	k := &ledger.Checker{Pool: r.pool, Limits: r.lim}
	ask := r.ask("free", 0) // a free model: it costs tokens and no money
	ask.EstTokens = 50
	d, err := r.lim.Admit(context.Background(), ask)
	if err != nil || d.Verdict != "ok" {
		t.Fatal(d, err)
	}
	r.redis.HSet(context.Background(), r.key(), "tok", 1)
	if r.check(k)+r.check(k)+r.check(k) != 0 {
		t.Fatal("corrected while tokens were held")
	}
	r.settle("free", d, 0)
	if r.check(k)+r.check(k) != 1 || r.spent().Tokens != 50 {
		t.Fatalf("not corrected afterwards: %+v", r.spent())
	}
}

// Postgres was away for an hour, and a call from before it is stored only now.
func TestAnEndingThatIsStoredLate(t *testing.T) {
	r := setup(t)
	r.spend("a", 100)
	x := r.row("late", 1, 300)
	x.At = time.Now().Add(-time.Hour)
	r.open(x)
	r.longAgo()
	k := &ledger.Checker{Pool: r.pool, Limits: r.lim}
	r.check(k) // the first check looks at everything; those after it at what has moved
	r.shut(x, ledger.Settled, 200)
	r.stored()
	if n := r.check(k) + r.check(k); n != 1 || r.spent().SpentMicro != 300 {
		t.Fatalf("corrected %d times: %+v", n, r.spent())
	}
}

// A request was refused, and its hold could not be given back. When the hold runs out it
// is charged, and the team is over its budget for nothing. It sends no more calls, so
// nothing about it moves; it must be found all the same.
func TestAHoldLeftBehindDoesNotLockATeamOut(t *testing.T) {
	r := setup(t)
	r.spend("a", 400)
	if d := r.admit("refused", 600); d.Verdict != "ok" {
		t.Fatal(d)
	}
	r.redis.ZAdd(context.Background(), r.key()+":exp", redisZ(1, r.team+"-refused")) // five minutes later
	if d := r.admit("next", 10); d.Verdict != "budget" || r.raw() != 1000 {
		t.Fatalf("the test did not do what it says: %+v", d)
	}
	r.longAgo()
	k := &ledger.Checker{Pool: r.pool, Limits: r.lim}
	fixed := 0
	for range 11 { // it is looked at among all others, and then again to be sure
		fixed += r.check(k)
	}
	if fixed != 1 || r.raw() != 400 {
		t.Fatalf("corrected %d times: %d", fixed, r.raw())
	}
	if d := r.admit("next", 10); d.Verdict != "ok" {
		t.Fatalf("still locked out: %+v", d)
	}
}

// The same, and nobody asks after the team at all: the check itself closes the hold.
func TestAnExpiredHoldIsClosedByTheCheck(t *testing.T) {
	r := setup(t)
	r.spend("a", 400)
	r.admit("refused", 600)
	r.redis.ZAdd(context.Background(), r.key()+":exp", redisZ(1, r.team+"-refused"))
	k := &ledger.Checker{Pool: r.pool, Limits: r.lim}
	if r.check(k)+r.check(k) != 1 || r.raw() != 400 {
		t.Fatalf("Redis has %d", r.raw())
	}
	if n, _ := r.redis.HGet(context.Background(), r.key(), "reserved").Int64(); n != 0 {
		t.Fatalf("%d still held", n)
	}
}

// Admitted in the last second of the month, finished in the next.
func TestMidnightAtTheEndOfAMonth(t *testing.T) {
	r := setup(t)
	day := r.now.In(limits.IST)
	r.now = time.Date(day.Year(), day.Month()+1, 1, 0, 0, 0, 0, limits.IST).Add(-time.Second)
	d := r.admit("late", 100)
	x := r.row("late", 1, 100)
	x.Period, x.Day = d.Period, d.Day
	r.open(x)
	r.now = r.now.Add(2 * time.Second)
	if r.lim.Period() == d.Period || r.lim.Day() == d.Day {
		t.Fatal("it is not midnight")
	}
	r.shut(x, ledger.Settled, 80)
	r.settle("late", d, 80)
	r.stored()
	if n := r.spent().SpentMicro; n != 0 {
		t.Fatalf("the new month begins with %d", n)
	}
	r.now = r.now.Add(-2 * time.Second)
	if n := r.spent().SpentMicro; n != 80 {
		t.Fatalf("the old month has %d", n)
	}
	k := &ledger.Checker{Pool: r.pool, Limits: r.lim}
	if r.check(k)+r.check(k) != 0 {
		t.Fatal("the stores differ")
	}
	var dayTotal int64
	_ = r.pool.QueryRow(context.Background(), "SELECT sum(charged_micro)::bigint FROM ledger WHERE day = $1", d.Day).Scan(&dayTotal)
	if n, _ := r.redis.HGet(context.Background(), "day:{platform}:"+d.Day, "spent").Int64(); n != dayTotal || n != 80 {
		t.Fatalf("the day has %d in Redis and %d in the ledger", n, dayTotal)
	}
}

func TestWhatIsNotKnownIsNeverShownAsKnown(t *testing.T) {
	r := setup(t)
	for i, c := range []struct {
		state string
		micro int64
	}{{ledger.Settled, 50}, {ledger.Estimated, 30}, {ledger.Released, 0}, {ledger.Unresolved, 0}} {
		x := r.row(fmt.Sprint(i), 1, 100)
		r.open(x)
		r.shut(x, c.state, c.micro)
	}
	dead := r.row("dead", 1, 70) // its gateway was killed
	dead.At = time.Now().Add(-11 * time.Minute)
	r.open(dead)
	r.stored()
	if _, err := (&ledger.Checker{Pool: r.pool, Limits: r.lim}).Abandoned(context.Background()); err != nil {
		t.Fatal(err)
	}
	known := func() ledger.Certainty {
		c, err := r.book.Certainty(context.Background(), r.team, r.lim.Period())
		if err != nil {
			t.Fatal(err)
		}
		if c.Reported+c.Estimated+c.Unresolved != r.total() {
			t.Fatalf("the parts do not add up to %d: %+v", r.total(), c)
		}
		return c
	}
	if c := known(); c != (ledger.Certainty{Reported: 50, Estimated: 30, Unresolved: 70, AtMost: 170, Calls: 2}) {
		t.Fatalf("%+v", c)
	}
	r.shut(dead, ledger.Unresolved, 0) // "I do not know either" changes nothing
	r.stored()
	if s, n := r.state(dead.ID); s != ledger.Unresolved || n != 70 {
		t.Fatal(s, n)
	}
	r.shut(dead, ledger.Settled, 20) // the gateway was only cut off, and has the provider's own count
	r.stored()
	if c := known(); c.Reported != 70 || c.Unresolved != 0 || c.Calls != 1 {
		t.Fatalf("%+v", c)
	}
}
