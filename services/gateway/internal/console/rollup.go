package console

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"tomato/gateway/internal/trace"
)

// Running totals. Reading every trace to draw the overview takes seconds once
// there are millions, so each batch of traces also updates one small row per
// team and per model, for every minute and every six. The overview reads
// only those, whatever the traffic.

const (
	fine   = 60  // seconds; kept for a day
	coarse = 360 // seconds; kept as long as traces. Fits both the charts and midnight in India
)

// histogram counts values in buckets 5% wide, so percentiles are right to
// within 2.5% and two histograms can simply be added.
type histogram map[int]int

const width = 1.05

func (h histogram) add(v float64) {
	h[int(math.Ceil(math.Log(max(v, 0.01))/math.Log(width)))]++
}

func (h histogram) merge(o histogram) {
	for k, n := range o {
		h[k] += n
	}
}

// at returns the value a share p of the counted values do not exceed.
func (h histogram) at(p float64) any {
	keys, total := make([]int, 0, len(h)), 0
	for k, n := range h {
		keys, total = append(keys, k), total+n
	}
	if total == 0 {
		return nil
	}
	slices.Sort(keys)
	want := int(math.Ceil(p * float64(total)))
	for _, k := range keys {
		if want -= h[k]; want <= 0 {
			return math.Pow(width, float64(k)-0.5)
		}
	}
	return nil
}

type tally struct {
	Requests  int            `json:"n"`
	Failed    int            `json:"f,omitempty"`
	Refused   int            `json:"r,omitempty"`
	Cost      int64          `json:"c,omitempty"`
	Tokens    int64          `json:"t,omitempty"`
	Rescued   int            `json:"rs,omitempty"`
	WithPII   int            `json:"wp,omitempty"`
	Repaired  int            `json:"rp,omitempty"`
	Estimated int            `json:"es,omitempty"`
	Asked     int            `json:"ca,omitempty"`
	Exact     int            `json:"ce,omitempty"`
	Similar   int            `json:"cs,omitempty"`
	Shared    int            `json:"ch,omitempty"`
	Saved     int64          `json:"sv,omitempty"`
	Latency   histogram      `json:"l,omitempty"`
	Overhead  histogram      `json:"o,omitempty"`
	TTFT      histogram      `json:"tt,omitempty"`
	Attempts  map[string]int `json:"at,omitempty"` // provider, model and outcome, split by a tab
	Reasons   map[string]int `json:"er,omitempty"`
	PII       map[string]int `json:"pi,omitempty"`
}

func newTally() *tally {
	return &tally{Latency: histogram{}, Overhead: histogram{}, TTFT: histogram{}, Attempts: map[string]int{}, Reasons: map[string]int{}, PII: map[string]int{}}
}

func (t *tally) count(r *trace.Record) {
	t.Requests++
	// A failure is ours or a provider's. Rate limits, budgets and policy blocks
	// are the platform working, so they count as refused.
	if r.Status >= 500 || r.ErrorType == "provider_stream_interrupted" {
		t.Failed++
	} else if r.Status >= 400 && r.Status < 499 {
		t.Refused++
	}
	t.Cost += r.CostMicroINR
	t.Tokens += int64(r.PromptTokens + r.CompletionTokens)
	t.Saved += r.SavedMicroINR
	for on, n := range map[*int]bool{&t.Rescued: r.Fallbacks > 0 && r.Status == 200, &t.WithPII: len(r.PII) > 0, &t.Repaired: r.SchemaRepaired, &t.Estimated: r.UsageEstimated,
		&t.Asked: r.Cache != "", &t.Exact: r.Cache == "exact", &t.Similar: r.Cache == "similar", &t.Shared: r.Cache == "shared"} {
		if n {
			*on++
		}
	}
	if r.Status == 200 {
		t.Latency.add(float64(r.LatencyMs))
		t.Overhead.add(float64(r.OverheadUs) / 1000)
		if r.Provider != "cache" {
			t.TTFT.add(float64(r.TTFTMs))
		}
	}
	for _, a := range r.Attempts {
		if a.Outcome != "ok" && a.Outcome != "chaos" && a.Outcome != "shared" {
			t.Attempts[a.Provider+"\t"+a.Model+"\t"+a.Outcome]++
		}
	}
	if r.ErrorType != "" {
		t.Reasons[r.ErrorType]++
	}
	for k, n := range r.PII {
		t.PII[k] += n
	}
}

func (t *tally) merge(o *tally) {
	t.Requests, t.Failed, t.Refused = t.Requests+o.Requests, t.Failed+o.Failed, t.Refused+o.Refused
	t.Cost, t.Tokens, t.Saved = t.Cost+o.Cost, t.Tokens+o.Tokens, t.Saved+o.Saved
	t.Rescued, t.WithPII, t.Repaired, t.Estimated = t.Rescued+o.Rescued, t.WithPII+o.WithPII, t.Repaired+o.Repaired, t.Estimated+o.Estimated
	t.Asked, t.Exact, t.Similar, t.Shared = t.Asked+o.Asked, t.Exact+o.Exact, t.Similar+o.Similar, t.Shared+o.Shared
	t.Latency.merge(o.Latency)
	t.Overhead.merge(o.Overhead)
	t.TTFT.merge(o.TTFT)
	for _, m := range [][2]map[string]int{{t.Attempts, o.Attempts}, {t.Reasons, o.Reasons}, {t.PII, o.PII}} {
		for k, n := range m[1] {
			m[0][k] += n
		}
	}
}

func rupees(micro int64) float64 { return float64(micro) / 1e6 }

// row is the tally as the dashboard reads it.
func (t *tally) row(extra map[string]any) map[string]any {
	out := map[string]any{"requests": t.Requests, "failed": t.Failed, "refused": t.Refused, "spend": rupees(t.Cost), "tokens": t.Tokens, "p50": t.Latency.at(0.5), "p95": t.Latency.at(0.95)}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

type rollupKey struct {
	Res    int
	Bucket int64
	Kind   string // team or model
	Name   string // the team, or provider and model split by a tab
}

func tallies(recs []*trace.Record) map[rollupKey]*tally {
	out := map[rollupKey]*tally{}
	add := func(k rollupKey, r *trace.Record) {
		if out[k] == nil {
			out[k] = newTally()
		}
		out[k].count(r)
	}
	clean := func(s string) string { return strings.ReplaceAll(s, "\x00", "") }
	for _, r := range recs {
		for _, res := range []int{fine, coarse} {
			b := r.Time.Unix() / int64(res) * int64(res)
			add(rollupKey{res, b, "team", clean(r.Team)}, r)
			if r.Provider != "" && r.Provider != "cache" {
				add(rollupKey{res, b, "model", clean(r.Provider + "\t" + r.Model)}, r)
			}
		}
	}
	return out
}

// addTallies merges a batch into the stored totals, in the same transaction as
// the traces themselves, so a crash can neither lose nor repeat a count.
func addTallies(ctx context.Context, tx pgx.Tx, sums map[rollupKey]*tally) error {
	keys := make([]rollupKey, 0, len(sums))
	for k := range sums {
		keys = append(keys, k)
	}
	// One order for everybody, or two consoles could wait on each other for ever.
	slices.SortFunc(keys, func(a, b rollupKey) int {
		return strings.Compare(strconv.Itoa(a.Res)+strconv.FormatInt(a.Bucket, 10)+a.Kind+a.Name, strconv.Itoa(b.Res)+strconv.FormatInt(b.Bucket, 10)+b.Kind+b.Name)
	})
	b := &pgx.Batch{}
	for _, k := range keys {
		b.Queue("INSERT INTO rollups (res, bucket, kind, name, data) VALUES ($1,$2,$3,$4,'{}') ON CONFLICT DO NOTHING", k.Res, k.Bucket, k.Kind, k.Name)
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return err
	}
	b = &pgx.Batch{}
	for _, k := range keys {
		b.Queue("SELECT data FROM rollups WHERE res=$1 AND bucket=$2 AND kind=$3 AND name=$4 FOR UPDATE", k.Res, k.Bucket, k.Kind, k.Name)
	}
	res := tx.SendBatch(ctx, b)
	for _, k := range keys {
		var raw []byte
		old := newTally()
		if err := res.QueryRow().Scan(&raw); err != nil {
			_ = res.Close()
			return err
		}
		if err := json.Unmarshal(raw, old); err != nil {
			_ = res.Close()
			return err
		}
		sums[k].merge(old)
	}
	if err := res.Close(); err != nil {
		return err
	}
	b = &pgx.Batch{}
	for _, k := range keys {
		b.Queue("UPDATE rollups SET data=$5 WHERE res=$1 AND bucket=$2 AND kind=$3 AND name=$4", k.Res, k.Bucket, k.Kind, k.Name, sums[k])
	}
	return tx.SendBatch(ctx, b).Close()
}

// backfill builds the totals once from traces stored before totals existed.
func (c *Console) backfill(ctx context.Context) error {
	return pgx.BeginFunc(ctx, c.Pool, func(tx pgx.Tx) error {
		var needed bool
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(7063)"); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "SELECT NOT EXISTS (SELECT 1 FROM rollups WHERE res = $1) AND EXISTS (SELECT 1 FROM traces)", coarse).Scan(&needed); err != nil || !needed {
			return err
		}
		if _, err := tx.Exec(ctx, "DELETE FROM rollups"); err != nil { // an older layout
			return err
		}
		rows, err := tx.Query(ctx, `SELECT ts, team, provider, model, status, error_type, prompt_tokens, completion_tokens, usage_estimated, cost_micro, latency_ms, ttft_ms, overhead_us,
			fallbacks, attempts, pii, schema_repaired, cache, saved_micro FROM traces`)
		if err != nil {
			return err
		}
		sums := map[rollupKey]*tally{}
		for rows.Next() {
			r := &trace.Record{}
			if err := rows.Scan(&r.Time, &r.Team, &r.Provider, &r.Model, &r.Status, &r.ErrorType, &r.PromptTokens, &r.CompletionTokens, &r.UsageEstimated, &r.CostMicroINR, &r.LatencyMs, &r.TTFTMs, &r.OverheadUs,
				&r.Fallbacks, &r.Attempts, &r.PII, &r.SchemaRepaired, &r.Cache, &r.SavedMicroINR); err != nil {
				return err
			}
			for k, t := range tallies([]*trace.Record{r}) {
				if sums[k] == nil {
					sums[k] = t
				} else {
					sums[k].merge(t)
				}
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return addTallies(ctx, tx, sums)
	})
}

// summary reads the totals since start and groups them for the overview.
func (c *Console) summary(ctx context.Context, start time.Time, step, res int) (map[string]any, error) {
	rows, err := c.Pool.Query(ctx, "SELECT bucket, kind, name, data FROM rollups WHERE res = $1 AND bucket >= $2", res, start.Unix())
	if err != nil {
		return nil, err
	}
	total := newTally()
	series, byTeam, byModel := map[int]*tally{}, map[string]*tally{}, map[string]*tally{}
	for rows.Next() {
		var bucket int64
		var kind, name string
		var raw []byte
		if err := rows.Scan(&bucket, &kind, &name, &raw); err != nil {
			return nil, err
		}
		t := newTally()
		if err := json.Unmarshal(raw, t); err != nil {
			return nil, err
		}
		if kind == "model" {
			into(byModel, name).merge(t)
			continue
		}
		total.merge(t)
		into(byTeam, name).merge(t)
		into(series, int((bucket-start.Unix())/int64(step))).merge(t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := map[string]any{"totals": []any{total.row(map[string]any{"rescued": total.Rescued, "overhead_p95": total.Overhead.at(0.95), "with_pii": total.WithPII, "repaired": total.Repaired, "estimated": total.Estimated,
		"cache_asked": total.Asked, "cache_exact": total.Exact, "cache_similar": total.Similar, "cache_shared": total.Shared, "saved": rupees(total.Saved)})}}

	points := []map[string]any{}
	for _, i := range sorted(series, func(a, b int) bool { return a < b }) {
		points = append(points, series[i].row(map[string]any{"bucket": i}))
	}
	out["series"] = points

	teams := []map[string]any{}
	order := sorted(byTeam, func(a, b string) bool {
		x, y := byTeam[a], byTeam[b]
		return x.Cost > y.Cost || x.Cost == y.Cost && (x.Requests > y.Requests || x.Requests == y.Requests && a < b)
	})
	for _, n := range order[:min(len(order), 40)] {
		teams = append(teams, byTeam[n].row(map[string]any{"team": n}))
	}
	out["teams"] = teams

	users := []map[string]any{}
	order = sorted(byTeam, func(a, b string) bool {
		x, y := byTeam[a], byTeam[b]
		return x.Saved > y.Saved || x.Saved == y.Saved && (x.Asked > y.Asked || x.Asked == y.Asked && a < b)
	})
	for _, n := range order {
		if t := byTeam[n]; t.Asked > 0 && len(users) < 10 {
			users = append(users, map[string]any{"team": n, "asked": t.Asked, "hits": t.Exact + t.Similar + t.Shared, "saved": rupees(t.Saved)})
		}
	}
	out["cache_teams"] = users

	models := []map[string]any{}
	for _, n := range sorted(byModel, func(a, b string) bool {
		return byModel[a].Requests > byModel[b].Requests || byModel[a].Requests == byModel[b].Requests && a < b
	}) {
		p, m, _ := strings.Cut(n, "\t")
		models = append(models, byModel[n].row(map[string]any{"provider": p, "model": m, "ttft": byModel[n].TTFT.at(0.5)}))
	}
	out["models"] = models

	top := func(m map[string]int, f func(k string, n int) map[string]any) []map[string]any {
		list := []map[string]any{}
		for _, k := range sorted(m, func(a, b string) bool { return m[a] > m[b] || m[a] == m[b] && a < b }) {
			list = append(list, f(k, m[k]))
		}
		return list
	}
	out["attempts"] = top(total.Attempts, func(k string, n int) map[string]any {
		p := strings.SplitN(k+"\t\t", "\t", 4)
		return map[string]any{"provider": p[0], "model": p[1], "outcome": p[2], "n": n}
	})
	out["refusals"] = top(total.Reasons, func(k string, n int) map[string]any { return map[string]any{"error_type": k, "n": n} })
	out["pii"] = top(total.PII, func(k string, n int) map[string]any { return map[string]any{"kind": k, "n": n} })
	return out, nil
}

func into[K comparable](m map[K]*tally, k K) *tally {
	if m[k] == nil {
		m[k] = newTally()
	}
	return m[k]
}

func sorted[K comparable, V any](m map[K]V, less func(a, b K) bool) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b K) int {
		if less(a, b) {
			return -1
		}
		return 1
	})
	return keys
}
