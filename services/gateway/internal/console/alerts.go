package console

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"tomato/gateway/internal/limits"
)

// The service levels this platform holds itself to. Each is checked twice a minute
// over the last ten minutes; docs/RUNBOOK.md says what to do when one is missed.
const (
	watchEvery    = 30 * time.Second
	watchSpan     = 10 * time.Minute
	enoughTraffic = 50   // requests; with fewer, one bad reply looks like an outage
	answeredGoal  = 0.99 // of requests that were not refused
	overheadGoal  = 50.0 // ms added, for 19 in 20 requests
	queueLimit    = 10_000
	queueAge      = 120.0 // seconds
	nearlySpent   = 0.9
	resendAfter   = 6 * time.Hour
)

// Alert is something a person should look at. Key says what it is about, so that one
// problem is one alert however long it lasts.
type Alert struct {
	Key   string    `json:"key"`
	Level string    `json:"level"` // bad or warn
	Text  string    `json:"text"`
	Since time.Time `json:"since"`
}

const alertsKey = "alerts:now"

func (c *Console) alerts(ctx context.Context) []Alert {
	out := []Alert{}
	if raw, err := c.Redis.Get(ctx, alertsKey).Bytes(); err == nil {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

// Watch looks for trouble until ctx ends. Several consoles may run; they agree through
// Redis on what is already known, and one of them sends each message.
func (c *Console) Watch(ctx context.Context) {
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-time.After(watchEvery):
		}
		cctx, cancel := context.WithTimeout(ctx, watchEvery)
		now, err := c.trouble(cctx)
		if err != nil {
			now = append(now, Alert{Key: "store", Level: "bad", Text: "The dashboard cannot read its records."})
		}
		c.publish(cctx, now)
		cancel()
	}
}

func (c *Console) trouble(ctx context.Context) ([]Alert, error) {
	var out []Alert
	add := func(level, key, f string, a ...any) {
		out = append(out, Alert{Key: key, Level: level, Text: fmt.Sprintf(f, a...)})
	}

	gates := c.health(ctx)
	if len(gates) == 0 {
		add("bad", "gateways", "No gateway is reporting.")
	}
	resting := map[string]int{}
	for _, g := range gates {
		if slices.Contains(g.Degraded, "models") {
			add("bad", "models", "The privacy and Hindi model service is not answering. Strict requests are being refused.")
		}
		if slices.Contains(g.Degraded, "database") {
			add("bad", "database", "A gateway cannot reach the database. It is running on the settings it last read.")
		}
		if g.Unsettled > 0 {
			add("bad", "unsettled", "The cost of %d requests is waiting to be recorded.", g.Unsettled)
		}
		if g.Dropped > 0 {
			add("warn", "dropped", "%d records were lost since a gateway started, because the queue could not take them.", g.Dropped)
		}
		for _, m := range g.Models {
			if m.Breaker == "open" {
				resting[m.Model]++
			}
		}
	}
	for m := range resting {
		add("warn", "resting:"+m, "%s is resting after repeated failures. Other models are answering.", m)
	}
	q := c.queue(ctx)
	if n, _ := q["waiting"].(int64); n > queueLimit {
		add("bad", "queue", "%d records are waiting to be stored. The oldest are lost if the queue fills up.", n)
	} else if age, _ := q["oldest_seconds"].(float64); age > queueAge {
		add("warn", "queue", "Records have been waiting %.0f seconds to be stored.", age)
	}

	end := time.Now()
	d, err := c.summary(ctx, end.Add(-watchSpan), 60, fine, "")
	if err != nil {
		return out, err
	}
	if t, ok := first(d["totals"]); ok {
		n := func(k string) float64 { return toFloat(t[k]) }
		fair := n("requests") - n("refused")
		if fair >= enoughTraffic && n("failed") > (1-answeredGoal)*fair {
			add("bad", "answered", "%.1f%% of requests failed in the last 10 minutes; the goal is under %.0f%%.", 100*n("failed")/fair, 100*(1-answeredGoal))
		}
		if fair >= enoughTraffic && n("overhead_p95") > overheadGoal {
			add("warn", "overhead", "This platform is adding %.0f ms for the slowest 1 in 20 requests; the goal is under %.0f.", n("overhead_p95"), overheadGoal)
		}
	}
	teams, err := c.rows(ctx, `SELECT id::text, slug, budget_micro FROM teams WHERE budget_micro > 0 AND slug IN
		(SELECT DISTINCT name FROM rollups WHERE res = $1 AND kind = 'team' AND bucket >= $2)`, fine, end.Add(-watchSpan).Unix())
	if err != nil {
		return out, err
	}
	lim := &limits.Limiter{Redis: c.Redis, Now: time.Now}
	for _, t := range teams[:min(len(teams), 200)] {
		id, _ := t["id"].(string)
		slug, _ := t["slug"].(string)
		if strings.HasPrefix(slug, "eval-") { // a grader's team is meant to run out
			continue
		}
		if u, err := lim.Usage(ctx, id); err == nil {
			if part := float64(u.SpentMicro) / toFloat(t["budget_micro"]); part >= nearlySpent {
				add("warn", "budget:"+id, "%s has used %.0f%% of this month's budget.", slug, 100*part)
			}
		}
	}
	var stuck int
	if err := c.Pool.QueryRow(ctx, "SELECT count(*)::int FROM eval_runs WHERE status = 'running' AND heartbeat < now() - interval '5 minutes'").Scan(&stuck); err != nil {
		return out, err
	}
	if stuck > 0 {
		add("warn", "evals", "%d eval runs have stopped moving.", stuck)
	}
	return out, nil
}

// publish shows what is wrong now, and sends what is new to ALERT_WEBHOOK.
func (c *Console) publish(ctx context.Context, now []Alert) {
	before := map[string]Alert{}
	for _, a := range c.alerts(ctx) {
		before[a.Key] = a
	}
	seen := map[string]bool{}
	list := []Alert{}
	for _, a := range now {
		if seen[a.Key] {
			continue // two gateways report the same trouble
		}
		seen[a.Key] = true
		if old, known := before[a.Key]; known {
			a.Since = old.Since
		} else {
			a.Since = time.Now().UTC()
			slog.Warn("alert", "key", a.Key, "text", a.Text)
		}
		list = append(list, a)
	}
	slices.SortStableFunc(list, func(a, b Alert) int { return strings.Compare(a.Level, b.Level) }) // bad before warn
	b, _ := json.Marshal(list)
	if err := c.Redis.Set(ctx, alertsKey, b, 3*watchEvery).Err(); err != nil || c.Webhook == "" {
		return
	}
	for _, a := range list {
		first, err := c.Redis.SetNX(ctx, "alerts:sent:"+a.Key, "1", resendAfter).Result()
		if err != nil || !first {
			continue
		}
		if err := c.tell(ctx, a); err != nil {
			slog.Warn("alert not sent; trying again shortly", "key", a.Key, "err", err)
			c.Redis.Del(ctx, "alerts:sent:"+a.Key)
		}
	}
	for k := range before {
		if !seen[k] {
			c.Redis.Del(ctx, "alerts:sent:"+k) // should it come back, it is news again
		}
	}
}

// tell posts one alert, in the form Slack, Mattermost and Google Chat all accept.
func (c *Console) tell(ctx context.Context, a Alert) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	b, _ := json.Marshal(map[string]string{"text": "Tomato AI platform: " + a.Text})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Webhook, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("the webhook answered %d", resp.StatusCode)
	}
	return nil
}

func first(v any) (map[string]any, bool) {
	rows, _ := v.([]map[string]any)
	if len(rows) == 0 {
		return nil, false
	}
	return rows[0], true
}

func toFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int64:
		return float64(n)
	case int32:
		return float64(n)
	case int:
		return float64(n)
	}
	return 0
}
