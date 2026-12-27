package store

import (
	"context"
	"errors"
	"sync"
	"time"
)

// checker asks the database whether it knows more than we do, for callers with a key that
// is new to us. Made-up keys must not turn into a stream of reads, so there are only so many
// a second. But a team that was just made may arrive as a crowd, so callers who come
// together share a read, and count as one.
type checker struct {
	read func(context.Context) error

	busy  sync.Mutex // one read at a time
	mu    sync.Mutex // guards the rest
	next  *round     // not begun yet, so whoever joins now sees all that is stored now
	since time.Time
	left  int
}

type round struct {
	done chan struct{}
	err  error
}

const readsPerSecond = 20

var errTooManyChecks = errors.New("too many unknown keys at once")

// check returns after a read that began later than the call.
func (c *checker) check(ctx context.Context) error {
	c.mu.Lock()
	r := c.next
	if r == nil {
		if now := time.Now(); now.Sub(c.since) > time.Second {
			c.since, c.left = now, readsPerSecond
		}
		if c.left <= 0 {
			c.mu.Unlock()
			return errTooManyChecks
		}
		c.left--
		r = &round{done: make(chan struct{})}
		c.next = r
		go c.run(r)
	}
	c.mu.Unlock()
	select {
	case <-r.done:
		return r.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *checker) run(r *round) {
	c.busy.Lock()
	defer c.busy.Unlock()
	c.mu.Lock()
	c.next = nil // whoever comes from here on needs a later read
	c.mu.Unlock()
	// Not a caller's own time limit: the others who wait must not fail with that caller.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	r.err = c.read(ctx)
	close(r.done)
}
