// Command loadtest opens many streams at once and reports what callers see.
//
//	loadtest -url http://localhost -streams 1000 -for 20s
//	loadtest -url http://localhost:18090/openai -direct ...   the simulator alone, for comparison
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type sample struct {
	first, total time.Duration
	overhead     float64 // reported by the gateway, up to the first token
	cache        string
}

func main() {
	url := flag.String("url", "http://localhost", "gateway address")
	streams := flag.Int("streams", 50, "streams open at once")
	dur := flag.Duration("for", 20*time.Second, "how long to run")
	ramp := flag.Duration("ramp", 2*time.Second, "time over which the streams start")
	teams := flag.Int("teams", 40, "teams sharing the load")
	prompts := flag.String("prompts", "", "file with one prompt per line; made-up unique prompts by default")
	cache := flag.Bool("cache", true, "whether the teams use the cache")
	stream := flag.Bool("stream", true, "stream replies")
	direct := flag.Bool("direct", false, "url is a provider, not the gateway")
	flag.Parse()

	lines := []string{}
	if *prompts != "" {
		b, err := os.ReadFile(*prompts)
		if err != nil {
			fail(err)
		}
		lines = strings.Split(strings.TrimSpace(string(b)), "\n")
	}
	d := &net.Dialer{Timeout: 10 * time.Second}
	client := &http.Client{Transport: &http.Transport{DialContext: d.DialContext, MaxIdleConns: 0, MaxIdleConnsPerHost: *streams, DisableCompression: true}}
	keys := make([]string, *teams)
	for i := range keys {
		if *direct {
			keys[i] = "direct"
			continue
		}
		body, _ := json.Marshal(map[string]any{"rpm": 100000, "budget_inr": 1e6, "cache": *cache, "name": "load"})
		r, err := client.Post(*url+"/api/eval/team", "application/json", bytes.NewReader(body))
		if err != nil {
			fail(err)
		}
		var out struct {
			Key string `json:"api_key"`
		}
		err = json.NewDecoder(r.Body).Decode(&out)
		_ = r.Body.Close()
		if err != nil || out.Key == "" {
			fail(fmt.Errorf("no key issued (%d): %w", r.StatusCode, err))
		}
		keys[i] = out.Key
	}
	model := "auto"
	if *direct {
		model = "gpt-6-luna"
	}

	var mu sync.Mutex
	var got []sample
	bad := map[string]int{}
	var open, peak, n atomic.Int64
	begin := time.Now()
	measureFrom, end := begin.Add(*ramp), begin.Add(*ramp+*dur)
	one := func(key string) {
		text := fmt.Sprintf("Question %d: how long do I have to wait for my order from restaurant %d?", n.Add(1), rand.IntN(5000))
		if len(lines) > 0 {
			text = lines[rand.IntN(len(lines))]
		}
		body, _ := json.Marshal(map[string]any{"model": model, "stream": *stream, "messages": []any{map[string]string{"role": "user", "content": text}}})
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, *url+"/v1/chat/completions", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		if o := open.Add(1); o > peak.Load() {
			peak.Store(o)
		}
		defer open.Add(-1)
		t := time.Now()
		s, why := read(client, req, *stream, t)
		if t.Before(measureFrom) {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if why != "" {
			bad[why]++
		} else {
			got = append(got, s)
		}
	}
	var wg sync.WaitGroup
	for i := range *streams {
		wg.Add(1)
		go func() {
			defer wg.Done()
			time.Sleep(*ramp * time.Duration(i) / time.Duration(*streams))
			for time.Now().Before(end) {
				one(keys[i%len(keys)])
			}
		}()
	}
	wg.Wait()

	total := len(got)
	for _, c := range bad {
		total += c
	}
	fmt.Printf("%d streams at once (peak %d), %d replies in %s, %.0f a second, %d failed %v\n", *streams, peak.Load(), len(got), *dur, float64(len(got))/dur.Seconds(), total-len(got), bad)
	line := func(name string, f func(sample) float64, keep func(sample) bool) {
		var v []float64
		for _, s := range got {
			if keep(s) {
				v = append(v, f(s))
			}
		}
		if len(v) == 0 {
			return
		}
		sort.Float64s(v)
		q := func(p float64) float64 { return v[min(len(v)-1, int(p*float64(len(v))))] }
		fmt.Printf("  %-26s p50 %8.2f  p95 %8.2f  p99 %8.2f  max %8.2f ms  (%d)\n", name, q(.5), q(.95), q(.99), v[len(v)-1], len(v))
	}
	all := func(sample) bool { return true }
	line("first token", func(s sample) float64 { return ms(s.first) }, all)
	line("whole reply", func(s sample) float64 { return ms(s.total) }, all)
	if !*direct {
		line("added by gateway", func(s sample) float64 { return s.overhead }, all)
		for _, k := range []string{"miss", "hit-exact", "hit-similar"} {
			line("  "+k, func(s sample) float64 { return s.overhead }, func(s sample) bool { return s.cache == k })
		}
	}
	if len(got) == 0 {
		os.Exit(1)
	}
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

// read returns why the reply was not good, or "".
func read(client *http.Client, req *http.Request, stream bool, t time.Time) (s sample, why string) {
	r, err := client.Do(req)
	if err != nil {
		return s, "connection"
	}
	defer func() { _ = r.Body.Close() }()
	if r.StatusCode != http.StatusOK {
		return s, strconv.Itoa(r.StatusCode)
	}
	s.overhead, _ = strconv.ParseFloat(r.Header.Get("X-Tomato-Overhead-Ms"), 64)
	s.cache = r.Header.Get("X-Tomato-Cache")
	done := !stream
	sc := bufio.NewScanner(r.Body)
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	for sc.Scan() {
		b := sc.Bytes()
		if s.first == 0 && (!stream || bytes.Contains(b, []byte(`"content":"`))) {
			s.first = time.Since(t)
		}
		if bytes.Contains(b, []byte(`"error":`)) {
			return s, "error in stream"
		}
		done = done || bytes.Equal(b, []byte("data: [DONE]"))
	}
	if sc.Err() != nil || !done {
		return s, "cut short"
	}
	s.total = time.Since(t)
	return s, ""
}
