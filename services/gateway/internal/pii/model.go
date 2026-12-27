package pii

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const cacheSize = 20_000

// Model asks the guard service for personal data that patterns cannot find.
// Results are cached by content hash, so chat history is only analysed once;
// the cache holds positions, never text.
type Model struct {
	URL  string
	HTTP *http.Client

	seen  atomic.Int64 // when the service last answered, in Unix seconds
	mu    sync.Mutex
	order *list.List
	items map[[32]byte]*list.Element
}

type entry struct {
	key   [32]byte
	spans []Span
}

func NewModel(url string) *Model {
	return &Model{URL: url, HTTP: &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 32}}, order: list.New(), items: map[[32]byte]*list.Element{}}
}

func (m *Model) get(k [32]byte) ([]Span, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.items[k]
	if !ok {
		return nil, false
	}
	m.order.MoveToFront(e)
	return e.Value.(*entry).spans, true
}

func (m *Model) put(k [32]byte, s []Span) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.items[k]; ok {
		return
	}
	m.items[k] = m.order.PushFront(&entry{k, s})
	if m.order.Len() > cacheSize {
		last := m.order.Back()
		m.order.Remove(last)
		delete(m.items, last.Value.(*entry).key)
	}
}

// Alive reports whether the service answers. A recent answer is enough, so asking
// often costs nothing.
func (m *Model) Alive(ctx context.Context) bool {
	if time.Now().Unix()-m.seen.Load() < 5 {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.URL+"/healthz", nil)
	if err != nil {
		return false
	}
	resp, err := m.HTTP.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10)) // read to the end, or the connection is cut off
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	m.seen.Store(time.Now().Unix())
	return true
}

// Find returns the spans of every text.
func (m *Model) Find(ctx context.Context, texts []string) (map[string][]Span, error) {
	out := map[string][]Span{}
	var ask []string
	for _, t := range texts {
		if _, seen := out[t]; seen || t == "" {
			continue
		}
		s, ok := m.get(sha256.Sum256([]byte(t)))
		out[t] = s
		if !ok {
			ask = append(ask, t)
		}
	}
	if len(ask) == 0 {
		return out, nil
	}
	body, err := json.Marshal(map[string]any{"texts": ask})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.URL+"/detect", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	resp, err := m.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("guard answered %d", resp.StatusCode)
	}
	var reply struct {
		Spans [][][3]any `json:"spans"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&reply); err != nil {
		return nil, err
	}
	if len(reply.Spans) != len(ask) {
		return nil, errors.New("guard answered for the wrong number of texts")
	}
	for i, t := range ask {
		spans, err := toBytes(t, reply.Spans[i])
		if err != nil {
			return nil, err
		}
		out[t] = spans
		m.put(sha256.Sum256([]byte(t)), spans)
	}
	return out, nil
}

// KeepWarm checks a sentence now and then. The model's weights are read from disk as
// needed, and after a quiet spell a small host takes them out of memory: the first
// strict request then waited up to half a second.
func (m *Model) KeepWarm(ctx context.Context, every time.Duration) {
	for n := 0; ; n++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
		cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		// Never the same text twice, or the answer would come from our own cache.
		_, _ = m.Find(cctx, []string{fmt.Sprintf("Order %d for Asha Rao, Flat 12, Lake View Apartments, Pune, was late.", n)})
		cancel()
	}
}

// toBytes converts character offsets to byte offsets.
func toBytes(t string, in [][3]any) ([]Span, error) {
	if len(in) == 0 {
		return nil, nil
	}
	at := make([]int, 0, utf8.RuneCountInString(t)+1)
	for i := range t {
		at = append(at, i)
	}
	at = append(at, len(t))
	var out []Span
	for _, x := range in {
		kind, ok1 := x[0].(string)
		a, ok2 := x[1].(float64)
		b, ok3 := x[2].(float64)
		if !ok1 || !ok2 || !ok3 || a < 0 || b <= a || int(b) >= len(at) {
			return nil, errors.New("guard sent a bad span")
		}
		out = append(out, Span{kind, at[int(a)], at[int(b)]})
	}
	return out, nil
}
