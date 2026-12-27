package cache

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"
	"unicode"
)

// Questions in Indian languages are compared by EmbeddingNandi, which runs in the
// model service because it needs more time than the gateway's own word table. It
// only says how close two questions are, so the bar is high and the rules in
// differ.go decide the rest. If the service is away, these questions are reused
// word for word, as anything else.
type Remote struct {
	URL    string
	HTTP   *http.Client
	warned atomic.Int64
	asking chan struct{} // a few at a time: past that, a miss is better than a queue
}

func NewRemote(url string) *Remote {
	return &Remote{URL: url, HTTP: &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 16}}, asking: make(chan struct{}, 4)}
}

const (
	remoteLimit = 2 * time.Second // for storing; a caller never waits this long

	// Closeness that counts as 90% sure. Where it lies matters little: no closeness tells
	// "the light in the kitchen" from "the light in the hall", and the rules in differ.go
	// do. knownBar is for languages with a list of unimportant words, and was measured
	// with it; the others must be closer.
	knownBar = 0.84
	otherBar = 0.92
)

// known are the scripts of the languages in unimportant.json.
var known = []*unicode.RangeTable{unicode.Devanagari, unicode.Tamil, unicode.Telugu, unicode.Kannada, unicode.Malayalam, unicode.Bengali, unicode.Arabic}

var scripts = []*unicode.RangeTable{unicode.Devanagari, unicode.Bengali, unicode.Gurmukhi, unicode.Gujarati, unicode.Oriya, unicode.Tamil, unicode.Telugu, unicode.Kannada, unicode.Malayalam, unicode.Arabic}

// bar is how close two questions must be for a team's wanted certainty, and
// whether the model knows the language at all.
func bar(text string, sure float64) (float64, bool) {
	base := knownBar
	for _, r := range text {
		if r > 0x24F && unicode.IsLetter(r) {
			if !unicode.In(r, scripts...) {
				return 0, false
			}
			if !unicode.In(r, known...) {
				base = otherBar
			}
		}
	}
	if sure >= DefaultThreshold {
		return base + (sure-DefaultThreshold)*(1-base)*10, true
	}
	return base - (DefaultThreshold-sure)*0.15, true
}

// certainty turns closeness back into the scale teams set.
func certainty(text string, close float64) float64 {
	base, _ := bar(text, DefaultThreshold)
	if close >= base {
		return DefaultThreshold + (close-base)/(1-base)/10
	}
	return DefaultThreshold - (base-close)/0.15
}

// pending is a vector on its way. Whoever needs it waits as long as they can
// afford: the caller a moment, storing the answer a little longer.
type pending struct {
	done   chan struct{}
	vector []byte
}

func (r *Remote) ask(text string, models *pace, busy bool) *pending {
	p := &pending{done: make(chan struct{})}
	finished, ok := models.start(busy)
	if !ok {
		close(p.done)
		return p
	}
	select {
	case r.asking <- struct{}{}:
	default:
		finished()
		close(p.done)
		return p
	}
	go func() {
		defer close(p.done)
		defer func() { <-r.asking }()
		defer finished()
		ctx, cancel := context.WithTimeout(context.Background(), remoteLimit)
		defer cancel()
		v, err := r.embed(ctx, text)
		if errors.Is(err, errBusy) {
			return
		}
		if err != nil {
			if last := r.warned.Load(); time.Now().Unix()-last > 60 && r.warned.CompareAndSwap(last, time.Now().Unix()) {
				slog.Warn("model service unavailable; questions in Indian languages are reused word for word only", "err", err)
			}
			return
		}
		p.vector = v
	}()
	return p
}

func (p *pending) wait(d time.Duration) []byte {
	select {
	case <-p.done:
		return p.vector
	case <-time.After(d):
		return nil
	}
}

func (r *Remote) embed(ctx context.Context, text string) ([]byte, error) {
	body, _ := json.Marshal(map[string][]string{"texts": {text}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.URL+"/embed", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	res, err := r.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	var out struct {
		Vectors []string `json:"vectors"`
	}
	if res.StatusCode == http.StatusServiceUnavailable {
		return nil, errBusy
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("model service answered %d", res.StatusCode)
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, res.Body, 1<<16)).Decode(&out); err != nil {
		return nil, err
	}
	if len(out.Vectors) != 1 {
		return nil, fmt.Errorf("model service sent %d vectors for one question", len(out.Vectors))
	}
	v, err := base64.StdEncoding.DecodeString(out.Vectors[0])
	if err != nil || len(v) != dim {
		return nil, fmt.Errorf("model service sent an unusable vector")
	}
	return v, nil
}
