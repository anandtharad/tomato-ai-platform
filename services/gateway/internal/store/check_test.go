package store

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A new team's first requests arrive together, at a gateway that has not heard of the key.
func TestACrowdWithANewKeySharesOneRead(t *testing.T) {
	var reads atomic.Int32
	c := checker{read: func(context.Context) error { reads.Add(1); time.Sleep(20 * time.Millisecond); return nil }}
	var all sync.WaitGroup
	var refused atomic.Int32
	for range 500 {
		all.Go(func() {
			if c.check(t.Context()) != nil {
				refused.Add(1)
			}
		})
	}
	all.Wait()
	if refused.Load() != 0 || reads.Load() > 5 {
		t.Errorf("%d of 500 refused, with %d reads", refused.Load(), reads.Load())
	}
}

// Joining a read that has begun would miss a key stored a moment ago.
func TestAReadBeginsAfterTheCall(t *testing.T) {
	var stored, seen atomic.Int32
	c := checker{read: func(context.Context) error {
		v := stored.Load()
		time.Sleep(time.Millisecond)
		seen.Store(v)
		return nil
	}}
	var all sync.WaitGroup
	for range 10 {
		all.Go(func() {
			for range 5 {
				v := stored.Add(1)
				if err := c.check(t.Context()); err == nil && seen.Load() < v {
					t.Errorf("stored %d, read %d", v, seen.Load())
				}
			}
		})
	}
	all.Wait()
}

func TestMadeUpKeysAreHeldBack(t *testing.T) {
	var reads int
	c := checker{read: func(context.Context) error { reads++; return nil }}
	var refused int
	for range 200 {
		if errors.Is(c.check(t.Context()), errTooManyChecks) {
			refused++
		}
	}
	if reads != readsPerSecond || refused != 200-readsPerSecond {
		t.Errorf("%d reads, %d refused", reads, refused)
	}
}

func TestOneImpatientCallerDoesNotFailTheOthers(t *testing.T) {
	c := checker{read: func(ctx context.Context) error { time.Sleep(20 * time.Millisecond); return ctx.Err() }}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if c.check(gone) == nil {
		t.Error("the one who left was told that all is well")
	}
	if err := c.check(t.Context()); err != nil {
		t.Error(err)
	}
}
