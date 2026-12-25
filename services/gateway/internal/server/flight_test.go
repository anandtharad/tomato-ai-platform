package server

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"tomato/gateway/internal/llm"
	"tomato/gateway/internal/provider"
)

func word(s string) llm.Chunk {
	return llm.Chunk{Choices: []llm.ChunkChoice{{Delta: llm.Delta{Content: &s}}}}
}

func read(w *watcher) (string, error) {
	var b strings.Builder
	for {
		c, err := w.Next()
		if err != nil {
			return b.String(), err
		}
		b.WriteString(*c.Choices[0].Delta.Content)
	}
}

func TestEveryWatcherSeesTheWholeReply(t *testing.T) {
	var fs flights
	fl, lead := fs.join("k")
	if !lead {
		t.Fatal("the first caller must lead")
	}
	m := &provider.Model{ID: "m"}
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			time.Sleep(time.Duration(i) * 100 * time.Microsecond) // some join half way through
			f, lead := fs.join("k")
			if lead || f != fl {
				t.Error("should share the flight")
				return
			}
			defer f.unwatch()
			if f.takeoff(context.Background()) != m {
				t.Error("wrong model")
			}
			if got, err := read(&watcher{ctx: context.Background(), fl: f}); got != strings.Repeat("ab", 100) || !errors.Is(err, io.EOF) {
				t.Errorf("%d letters, %v", len(got), err)
			}
		}()
	}
	for range 100 {
		fl.share(m, word("a"), word("b"))
		time.Sleep(20 * time.Microsecond)
	}
	fl.land()
	fs.leave("k", fl)
	wg.Wait()
	time.Sleep(lingers + 50*time.Millisecond)
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.m) != 0 {
		t.Error("a landed flight should be forgotten")
	}
}

func TestHangingUp(t *testing.T) {
	var fs flights
	fl, _ := fs.join("k")
	other, _ := fs.join("k")
	if fl.abandon() {
		t.Fatal("somebody is watching: the reply must go on")
	}
	other.unwatch()
	if !fl.abandon() {
		t.Fatal("nobody is watching: the reply can stop")
	}
	if next, lead := fs.join("k"); !lead || next == fl {
		t.Fatal("a stopped flight must not be joined")
	}
	fs.leave("k", fl)
	if fs.m["k"] == nil {
		t.Fatal("leaving an old flight must not remove the new one")
	}
}

func TestFailureReachesWatchers(t *testing.T) {
	var fs flights
	fl, _ := fs.join("k")
	other, _ := fs.join("k")
	got := make(chan *provider.Model)
	go func() { got <- other.takeoff(context.Background()) }()
	fs.leave("k", fl) // the first caller gave up before any model answered
	if <-got != nil {
		t.Fatal("no model answered")
	}
	fl, lead := fs.join("k")
	if !lead {
		t.Fatal("a failed flight must not be joined")
	}
	fl.share(&provider.Model{}, word("a"))
	w := &watcher{ctx: context.Background(), fl: fl}
	fl.end(errors.New("broke"))
	if text, err := read(w); text != "a" || err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("%q %v", text, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fl, _ = fs.join("other")
	if fl.takeoff(ctx) != nil {
		t.Fatal("a caller who hung up must not wait")
	}
}
