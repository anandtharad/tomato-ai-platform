package server

import (
	"context"
	"io"
	"sync"
	"time"

	"tomato/gateway/internal/llm"
	"tomato/gateway/internal/provider"
)

// When the same question arrives while an earlier copy is still being answered,
// the cache has nothing to offer yet. Rather than pay for the answer again, later
// copies watch the first one's reply as it arrives. A flight is that reply.
//
// Only requests that could have used the cache share, so the same rules decide
// what counts as the same question.
type flight struct {
	mu       sync.Mutex
	changed  chan struct{} // closed and replaced whenever something below changes
	model    *provider.Model
	chunks   []llm.Chunk
	landed   bool  // the reply is complete
	err      error // it will never be
	watchers int
}

const lingers = 500 * time.Millisecond // until the cache surely has the answer

type flights struct {
	mu sync.Mutex
	m  map[string]*flight
}

// join returns the flight for key and whether the caller must fly it.
func (f *flights) join(key string) (fl *flight, lead bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fl = f.m[key]; fl != nil {
		fl.mu.Lock()
		defer fl.mu.Unlock()
		if fl.err == nil {
			fl.watchers++
			return fl, false
		}
	}
	if f.m == nil {
		f.m = map[string]*flight{}
	}
	fl = &flight{changed: make(chan struct{})}
	f.m[key] = fl
	return fl, true
}

// leave forgets the flight, a little later if it landed.
func (f *flights) leave(key string, fl *flight) {
	drop := func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.m[key] == fl {
			delete(f.m, key)
		}
	}
	if fl.end(errAbandoned) {
		time.AfterFunc(lingers, drop)
		return
	}
	drop()
}

var errAbandoned = &provider.Error{Outcome: "abandoned", Message: "the request being shared did not finish", Transient: true}

func (fl *flight) wake() {
	close(fl.changed)
	fl.changed = make(chan struct{})
}

// share publishes chunks. The first call says which model is answering.
func (fl *flight) share(m *provider.Model, chunks ...llm.Chunk) {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	fl.model = m
	fl.chunks = append(fl.chunks, chunks...)
	if fl.watchers > 0 {
		fl.wake()
	}
}

func (fl *flight) land() {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	if fl.err == nil {
		fl.landed = true
		fl.wake()
	}
}

// end marks a flight that has not landed as failed, and reports whether it had.
func (fl *flight) end(err error) (landed bool) {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	if !fl.landed && fl.err == nil {
		fl.err = err
		fl.wake()
	}
	return fl.landed
}

// abandon is called when the first caller hangs up. It succeeds only if nobody
// else is watching; otherwise the reply must be read to its end for them.
func (fl *flight) abandon() bool {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	if fl.watchers > 0 {
		return false
	}
	if !fl.landed && fl.err == nil {
		fl.err = errAbandoned
	}
	return true
}

func (fl *flight) unwatch() {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	fl.watchers--
}

// takeoff waits until a model has begun to answer, or nil if none will.
func (fl *flight) takeoff(ctx context.Context) *provider.Model {
	for {
		fl.mu.Lock()
		model, err, changed := fl.model, fl.err, fl.changed
		fl.mu.Unlock()
		if model != nil {
			return model
		}
		if err != nil {
			return nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return nil
		}
	}
}

// watcher reads a flight from its start as an ordinary provider stream.
type watcher struct {
	ctx context.Context
	fl  *flight
	at  int
}

func (w *watcher) Close() error { return nil }

func (w *watcher) Next() (llm.Chunk, error) {
	for {
		w.fl.mu.Lock()
		if w.at < len(w.fl.chunks) {
			c := w.fl.chunks[w.at]
			w.at++
			w.fl.mu.Unlock()
			return c, nil
		}
		landed, err, changed := w.fl.landed, w.fl.err, w.fl.changed
		w.fl.mu.Unlock()
		if landed {
			return llm.Chunk{}, io.EOF
		}
		if err != nil {
			return llm.Chunk{}, err
		}
		select {
		case <-changed:
		case <-w.ctx.Done():
			return llm.Chunk{}, w.ctx.Err()
		}
	}
}
