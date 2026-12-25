// Package route decides which model serves a request and which are resting.
package route

import (
	"math/rand/v2"
	"sync"
	"time"
)

type State int

const (
	Closed State = iota
	Open
	HalfOpen
)

func (s State) String() string { return [...]string{"closed", "open", "half_open"}[s] }

const (
	windowBuckets   = 10 // one-second buckets
	minSamples      = 20
	failRatio       = 0.5
	consecutiveTrip = 5
	baseCooldown    = 5 * time.Second
	maxCooldown     = 60 * time.Second
	maxProbes       = 3
	closeAfter      = 2
	healthyReset    = 2 * time.Minute
)

type bucket struct {
	sec      int64
	ok, fail int
}

// Breaker guards one (provider, model). It opens on a high failure ratio under
// load, or on five failures in a row, because at low traffic a ratio over ten
// seconds would never gather enough samples and every caller would keep paying
// for the same dead provider.
type Breaker struct {
	mu          sync.Mutex
	now         func() time.Time
	state       State
	buckets     [windowBuckets]bucket
	consecutive int
	cooldown    time.Duration
	reopenAt    time.Time
	closedAt    time.Time
	probes      int
	probeOK     int
	epoch       int
}

func NewBreaker(now func() time.Time) *Breaker {
	return &Breaker{now: now, cooldown: baseCooldown}
}

type Result int

const (
	Success Result = iota
	Failure
	// Neutral outcomes (client hung up, caller's own bad request) say nothing
	// about provider health.
	Neutral
)

// Acquire asks to send one request. Call done exactly once with the outcome.
func (b *Breaker) Acquire() (done func(Result), ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state == Open && !b.now().Before(b.reopenAt) {
		b.state, b.probes, b.probeOK = HalfOpen, 0, 0
		b.epoch++
	}
	if b.state == Open || (b.state == HalfOpen && b.probes >= maxProbes) {
		return nil, false
	}
	if b.state == HalfOpen {
		b.probes++
	}
	return b.reporter(), true
}

// Force admits a request whatever the state: the breaker is advice, and one
// extra attempt beats a certain 503 when nothing else is left. A forced failure
// does not lengthen the cooldown, or a brief total outage under load would push
// every breaker straight to the maximum.
func (b *Breaker) Force() func(Result) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state == HalfOpen {
		b.probes++
	}
	return b.reporter()
}

func (b *Breaker) reporter() func(Result) {
	epoch, state := b.epoch, b.state
	var once sync.Once
	return func(r Result) { once.Do(func() { b.report(epoch, state, r) }) }
}

func (b *Breaker) report(epoch int, at State, r Result) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if epoch != b.epoch {
		return // the state moved on; this result describes an older world
	}
	now := b.now()
	if at == Open { // forced
		if r == Success {
			b.state, b.probes, b.probeOK = HalfOpen, 0, 1
			b.epoch++
		}
		return
	}
	if at == HalfOpen {
		b.probes--
		switch r {
		case Success:
			if b.probeOK++; b.probeOK >= closeAfter {
				b.state, b.closedAt, b.consecutive = Closed, now, 0
				b.buckets = [windowBuckets]bucket{}
				b.epoch++
			}
		case Failure:
			b.cooldown = min(b.cooldown*2, maxCooldown)
			b.open(now)
		}
		return
	}
	if r == Neutral {
		return
	}
	k := &b.buckets[now.Unix()%windowBuckets]
	if k.sec != now.Unix() {
		*k = bucket{sec: now.Unix()}
	}
	if r == Success {
		k.ok++
		b.consecutive = 0
		return
	}
	k.fail++
	b.consecutive++
	ok, fail := b.totals(now)
	if b.consecutive >= consecutiveTrip || (ok+fail >= minSamples && float64(fail) >= failRatio*float64(ok+fail)) {
		if !b.closedAt.IsZero() && now.Sub(b.closedAt) > healthyReset {
			b.cooldown = baseCooldown
		}
		b.open(now)
	}
}

func (b *Breaker) totals(now time.Time) (ok, fail int) {
	for _, k := range b.buckets {
		if now.Unix()-k.sec < windowBuckets {
			ok, fail = ok+k.ok, fail+k.fail
		}
	}
	return ok, fail
}

func (b *Breaker) open(now time.Time) {
	jitter := 0.8 + 0.4*rand.Float64()
	b.state, b.reopenAt = Open, now.Add(time.Duration(float64(b.cooldown)*jitter))
	b.epoch++
}

func (b *Breaker) State() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state
}
