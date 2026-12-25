package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"tomato/gateway/internal/store"
)

// Item is one test case. Expected is an object, compared field by field with
// the reply's JSON, or a string that the reply must contain.
type Item struct {
	Variables map[string]any `json:"variables"`
	Expected  any            `json:"expected"`
}

type run struct {
	ID       string
	Slug     string
	Versions []int
	Models   []string
	Items    []Item
}

type result struct {
	Item      int
	Version   int
	Model     string
	Correct   bool
	Score     float64
	Output    string
	Error     string
	LatencyMs int
	CostMicro int64
	RequestID string
}

const (
	evalBudget = 100 * 1e6 // ₹100 a month
	stale      = "2 minutes"
)

// RunEvals works through queued runs until ctx ends. Every answer is saved as
// it arrives, so a restarted run picks up where it stopped.
func (c *Console) RunEvals(ctx context.Context) {
	for ctx.Err() == nil {
		r, err := c.claim(ctx)
		if err == nil {
			c.execute(ctx, r)
			continue
		}
		if !errors.Is(err, pgx.ErrNoRows) && ctx.Err() == nil {
			slog.Warn("eval queue unavailable", "err", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
}

func (c *Console) claim(ctx context.Context) (*run, error) {
	r := &run{}
	err := c.Pool.QueryRow(ctx, `UPDATE eval_runs SET status = 'running', heartbeat = now() WHERE id = (
		SELECT id FROM eval_runs WHERE status = 'queued' OR (status = 'running' AND heartbeat < now() - interval '`+stale+`')
		ORDER BY created_at LIMIT 1 FOR UPDATE SKIP LOCKED) RETURNING id::text, slug, versions, models, items`).Scan(&r.ID, &r.Slug, &r.Versions, &r.Models, &r.Items)
	return r, err
}

func (c *Console) execute(ctx context.Context, r *run) {
	err := c.answerAll(ctx, r)
	if ctx.Err() != nil {
		return // shutting down: the run goes stale and is resumed
	}
	status, msg := "done", ""
	var sum *Summary
	if err != nil {
		status, msg = "failed", err.Error()
	} else if results, e := c.results(ctx, r.ID); e != nil {
		status, msg = "failed", "results could not be read"
	} else {
		sum = summarise(r, results)
	}
	if _, err := c.Pool.Exec(ctx, "UPDATE eval_runs SET status = $2, error = $3, summary = $4, finished_at = now() WHERE id = $1 AND status = 'running'", r.ID, status, msg, sum); err != nil {
		slog.Error("eval run not finalised", "run", r.ID, "err", err)
	}
}

func (c *Console) answerAll(ctx context.Context, r *run) error {
	have := map[string]bool{}
	old, err := c.results(ctx, r.ID)
	if err != nil {
		return err
	}
	for _, x := range old {
		have[fmt.Sprint(x.Item, x.Version, x.Model)] = true
	}
	keyID, token, err := c.Store.IssueKey(ctx, store.EvalTeam, evalBudget, 600)
	if err != nil {
		return err
	}
	defer func() {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = c.Store.RevokeKey(dctx, keyID)
	}()

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go func() { // keeps the claim, and notices a cancelled run
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
				tag, err := c.Pool.Exec(ctx, "UPDATE eval_runs SET heartbeat = now() WHERE id = $1 AND status = 'running'", r.ID)
				if err == nil && tag.RowsAffected() == 0 {
					cancel(errors.New("cancelled"))
				}
			}
		}
	}()
	// One lane per model keeps within free-tier rate limits. Versions alternate
	// item by item so both meet the same provider conditions.
	var wg sync.WaitGroup
	for _, model := range r.Models {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i, item := range r.Items {
				for _, v := range r.Versions {
					if ctx.Err() != nil {
						return
					}
					if have[fmt.Sprint(i, v, model)] {
						continue
					}
					x := c.answer(ctx, token, r.Slug, v, model, item)
					if ctx.Err() != nil {
						return
					}
					x.Item, x.Version, x.Model = i, v, model
					if err := c.save(ctx, r.ID, x); err != nil {
						cancel(err)
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	return context.Cause(ctx)
}

const maxTries = 6

func (c *Console) answer(ctx context.Context, token, slug string, version int, model string, item Item) result {
	body, err := json.Marshal(map[string]any{"model": model, "messages": []any{}, "tomato": map[string]any{
		"prompt": map[string]any{"slug": slug, "version": version, "variables": item.Variables}, "fallback": false}})
	if err != nil {
		return result{Error: err.Error()}
	}
	var out result
	for try := range maxTries {
		var wait time.Duration
		if out, wait = c.ask(ctx, token, body); wait == 0 || try == maxTries-1 {
			break
		}
		select {
		case <-ctx.Done():
			return out
		case <-time.After(min(wait<<try, 30*time.Second)):
		}
	}
	if out.Error == "" {
		out.Score, out.Correct = score(item.Expected, out.Output)
	}
	return out
}

// ask makes one call. A positive wait means it is worth trying again.
func (c *Console) ask(ctx context.Context, token string, body []byte) (out result, wait time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Gateway+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return result{Error: err.Error()}, 0
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return result{Error: "the gateway did not answer"}, 2 * time.Second
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	out.RequestID = resp.Header.Get("X-Request-Id")
	var v struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Extra struct {
			Cost    float64 `json:"cost_inr"`
			Latency int     `json:"latency_ms"`
		} `json:"x_tomato"`
		Error struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &v) != nil || (resp.StatusCode == 200 && len(v.Choices) == 0) {
		return result{Error: "unreadable answer", RequestID: out.RequestID}, 2 * time.Second
	}
	if resp.StatusCode != 200 {
		out.Error = v.Error.Message
		switch {
		case v.Error.Code == "schema_validation_failed":
			// The model's own mistake: a wrong answer, not an outage.
			return result{Output: "(reply never matched the schema)", RequestID: out.RequestID}, 0
		case v.Error.Code == "budget_exceeded" || resp.StatusCode == 400 || resp.StatusCode == 401 || resp.StatusCode == 403:
			return out, 0
		}
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
			return out, time.Duration(s) * time.Second
		}
		return out, 2 * time.Second
	}
	out.Output, out.LatencyMs, out.CostMicro = v.Choices[0].Message.Content, v.Extra.Latency, int64(math.Round(v.Extra.Cost*1e6))
	return out, 0
}

// score compares a reply with what was expected: the share of fields that
// match, and whether all of them do.
func score(want any, got string) (float64, bool) {
	fields, ok := want.(map[string]any)
	if !ok {
		hit := strings.Contains(strings.ToLower(got), strings.ToLower(strings.TrimSpace(fmt.Sprint(want))))
		if hit {
			return 1, true
		}
		return 0, false
	}
	var have map[string]any
	if json.Unmarshal([]byte(got), &have) != nil || len(fields) == 0 {
		return 0, false
	}
	n := 0
	for k, w := range fields {
		h, there := have[k]
		if !there {
			continue
		}
		a, okA := w.(float64)
		b, okB := h.(float64)
		if (okA && okB && math.Abs(a-b) < 1e-9) || strings.EqualFold(strings.TrimSpace(fmt.Sprint(w)), strings.TrimSpace(fmt.Sprint(h))) {
			n++
		}
	}
	return float64(n) / float64(len(fields)), n == len(fields)
}

func (c *Console) save(ctx context.Context, id string, x result) error {
	clean := func(s string) string { return strings.ReplaceAll(s, "\x00", "") }
	_, err := c.Pool.Exec(ctx, `INSERT INTO eval_results (run_id, item, version, model, correct, score, output, error, latency_ms, cost_micro, request_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) ON CONFLICT DO NOTHING`,
		id, x.Item, x.Version, x.Model, x.Correct, x.Score, clean(x.Output), clean(x.Error), x.LatencyMs, x.CostMicro, x.RequestID)
	return err
}

func (c *Console) results(ctx context.Context, id string) ([]result, error) {
	rows, err := c.Pool.Query(ctx, `SELECT item, version, model, correct, score::float8, output, error, latency_ms, cost_micro, request_id
		FROM eval_results WHERE run_id = $1 ORDER BY item, version, model`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[result])
}

// Cell is one version on one model.
type Cell struct {
	Version     int      `json:"version"`
	Model       string   `json:"model"`
	Answered    int      `json:"answered"`
	Errors      int      `json:"errors"`
	Accuracy    float64  `json:"accuracy"`
	FieldScore  float64  `json:"field_score"`
	P50         int      `json:"p50_ms"`
	P95         int      `json:"p95_ms"`
	CostPer1000 float64  `json:"cost_per_1000"`
	PerCorrect  *float64 `json:"cost_per_correct"`
}

// Compare sets a version against the first version in the run, over the same
// items and models.
type Compare struct {
	Version  int     `json:"version"`
	Against  int     `json:"against"`
	Pairs    int     `json:"pairs"`
	Items    int     `json:"items"`
	Better   int     `json:"better"`
	Worse    int     `json:"worse"`
	Diff     float64 `json:"diff"`
	Low      float64 `json:"low"`
	High     float64 `json:"high"`
	PBetter  float64 `json:"p_better"`
	CostDiff float64 `json:"cost_diff"` // relative, 0.1 = 10% dearer
	Errors   float64 `json:"errors"`    // share of calls that never got an answer
}

type Summary struct {
	Cells    []Cell    `json:"cells"`
	Compares []Compare `json:"compares"`
}

func percentile(sorted []int, p float64) int {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[int(math.Ceil(p*float64(len(sorted))))-1]
}

func summarise(r *run, all []result) *Summary {
	s := &Summary{}
	at := map[string]result{}
	for _, v := range r.Versions {
		for _, m := range r.Models {
			c := Cell{Version: v, Model: m}
			var times []int
			var cost int64
			right := 0
			for _, x := range all {
				if x.Version != v || x.Model != m {
					continue
				}
				at[fmt.Sprint(x.Item, v, m)] = x
				if x.Error != "" {
					c.Errors++
					continue
				}
				c.Answered++
				c.FieldScore += x.Score
				cost += x.CostMicro
				times = append(times, x.LatencyMs)
				if x.Correct {
					right++
				}
			}
			if n := float64(c.Answered); n > 0 {
				sort.Ints(times)
				c.Accuracy, c.FieldScore = float64(right)/n, c.FieldScore/n
				c.P50, c.P95 = percentile(times, 0.5), percentile(times, 0.95)
				c.CostPer1000 = float64(cost) / 1e6 / n * 1000
				if right > 0 {
					per := float64(cost) / 1e6 / float64(right)
					c.PerCorrect = &per
				}
			}
			s.Cells = append(s.Cells, c)
		}
	}
	base := r.Versions[0]
	for _, v := range r.Versions[1:] {
		s.Compares = append(s.Compares, compare(r, at, base, v))
	}
	return s
}

// compare resamples whole items, because the same item on two models is not
// two independent observations.
func compare(r *run, at map[string]result, base, v int) Compare {
	c := Compare{Version: v, Against: base}
	var diffs, counts []float64
	var costA, costB int64
	missing := 0
	for i := range r.Items {
		d, n := 0.0, 0.0
		for _, m := range r.Models {
			a, okA := at[fmt.Sprint(i, base, m)]
			b, okB := at[fmt.Sprint(i, v, m)]
			if !okA || !okB || a.Error != "" || b.Error != "" {
				missing++
				continue
			}
			n++
			c.Pairs++
			costA, costB = costA+a.CostMicro, costB+b.CostMicro
			if b.Correct && !a.Correct {
				c.Better++
				d++
			}
			if a.Correct && !b.Correct {
				c.Worse++
				d--
			}
		}
		if n > 0 {
			diffs, counts = append(diffs, d), append(counts, n)
		}
	}
	c.Items = len(diffs)
	c.Errors = float64(missing) / float64(max(1, missing+c.Pairs))
	if c.Items == 0 {
		return c
	}
	c.Diff = float64(c.Better-c.Worse) / float64(c.Pairs)
	if costA > 0 {
		c.CostDiff = float64(costB)/float64(costA) - 1
	}
	const rounds = 10_000
	rng := rand.New(rand.NewPCG(1, 2)) // fixed, so a report never changes when reopened
	means := make([]float64, rounds)
	for k := range means {
		d, n := 0.0, 0.0
		for range diffs {
			j := rng.IntN(len(diffs))
			d, n = d+diffs[j], n+counts[j]
		}
		means[k] = d / n
		if means[k] > 0 {
			c.PBetter++
		} else if means[k] == 0 {
			c.PBetter += 0.5
		}
	}
	c.PBetter /= rounds
	sort.Float64s(means)
	c.Low, c.High = means[rounds*25/1000], means[rounds*975/1000]
	return c
}

const (
	minItems   = 10
	minPBetter = 0.95
	maxErrors  = 0.1
)

// gate says why a version should not be promoted on this evidence, or "".
func gate(c Compare) string {
	switch {
	case c.Items < minItems:
		return fmt.Sprintf("The run compared only %d items; at least %d are needed.", c.Items, minItems)
	case c.Errors > maxErrors:
		return fmt.Sprintf("%.0f%% of the comparisons got no answer from the provider, so the result is unreliable.", c.Errors*100)
	case c.PBetter >= minPBetter:
		return ""
	case c.Better >= c.Worse && c.CostDiff < 0:
		return "" // no worse, and cheaper
	case c.Better < c.Worse:
		return fmt.Sprintf("Version %d did worse than version %d: it fixed %d answers and broke %d.", c.Version, c.Against, c.Better, c.Worse)
	}
	return fmt.Sprintf("The evidence is too weak: the chance that version %d is really better is %.0f%%, and %.0f%% is required.", c.Version, c.PBetter*100, minPBetter*100)
}
