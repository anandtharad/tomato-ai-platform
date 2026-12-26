package limits

import (
	"context"
	"errors"
	"strings"

	"github.com/redis/go-redis/v9"
)

// Redis runs scripts on one thread, and about half of what a request costs it is
// receiving and answering, not running. So scripts that are waiting at the same
// moment travel together. Nothing waits for company: a quiet gateway sends each
// one alone, and under load the batches form by themselves.

const (
	senders  = 4
	maxBatch = 128
)

type job struct {
	script *redis.Script
	keys   []string
	args   []any
	done   chan result
}

type result struct {
	val any
	err error
}

func (l *Limiter) run(ctx context.Context, s *redis.Script, keys []string, args ...any) (any, error) {
	l.start.Do(func() {
		l.jobs = make(chan *job, 4096)
		for range senders {
			go l.send()
		}
	})
	j := &job{s, keys, args, make(chan result, 1)}
	select {
	case l.jobs <- j:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case r := <-j.done:
		return r.val, r.err
	case <-ctx.Done():
		return nil, ctx.Err() // it may have run; the caller tries again or releases the hold
	}
}

func (l *Limiter) send() {
	for first := range l.jobs {
		batch := append(make([]*job, 0, maxBatch), first)
	more:
		for len(batch) < maxBatch {
			select {
			case j := <-l.jobs:
				batch = append(batch, j)
			default:
				break more
			}
		}
		l.flush(batch)
	}
}

func (l *Limiter) flush(batch []*job) {
	ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
	defer cancel()
	cmds := make([]*redis.Cmd, len(batch))
	_, err := l.Redis.Pipelined(ctx, func(p redis.Pipeliner) error {
		for i, j := range batch {
			cmds[i] = p.EvalSha(ctx, j.script.Hash(), j.keys, j.args...)
		}
		return nil
	})
	for i, j := range batch {
		val, cerr := cmds[i].Result()
		if cerr != nil && strings.HasPrefix(cerr.Error(), "NOSCRIPT") {
			// Redis restarted. The script did not run, so running it now is safe.
			val, cerr = j.script.Eval(ctx, l.Redis, j.keys, j.args...).Result()
		}
		if cerr == nil && val == nil && err != nil && !errors.Is(err, redis.Nil) {
			cerr = err
		}
		j.done <- result{val, cerr}
	}
}
