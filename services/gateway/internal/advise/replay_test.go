package advise

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"os"
	"runtime"
	"sort"
	"sync"
	"testing"
)

// What each of 11 models scored and cost on 36,497 prompts, by kind of task; see
// testdata/routerbench.py. Each task plays the part of one prompt.
type replay struct {
	Models []string `json:"models"`
	Tasks  []task   `json:"tasks"`
}

type task struct {
	Name   string      `json:"name"`
	Scores [][]float64 `json:"scores"` // by row, then model
	Costs  [][]float64 `json:"costs"`
}

func load(t *testing.T) replay {
	path := os.Getenv("ROUTER_DATA")
	if path == "" {
		t.Skip("ROUTER_DATA is not set")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var in replay
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	return in
}

func names(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%02d", i)
	}
	return out
}

func asCases(models []string, scores, costs [][]float64) []Case {
	out := make([]Case, len(scores))
	for i := range scores {
		out[i].Answers = make(map[string]Answer, len(models))
		for m, name := range models {
			out[i].Answers[name] = Answer{Score: scores[i][m], Cost: costs[i][m]}
		}
	}
	return out
}

func means(rows [][]float64, n int) []float64 {
	out := make([]float64, n)
	for _, r := range rows {
		for m := range out {
			out[m] += r[m] / float64(len(rows))
		}
	}
	return out
}

func highest(x []float64) (at int) {
	for i := range x {
		if x[i] > x[at] {
			at = i
		}
	}
	return at
}

// router is the rule requests follow now: a test score is the truth.
func router(right, cost []float64) int {
	top, use := right[highest(right)], -1
	for m, s := range right {
		if s > 0 && s >= top-Near-1e-9 && (use < 0 || cost[m]*right[use] < cost[use]*s) {
			use = m
		}
	}
	return max(use, 0)
}

// apart is the advice this package gave at first: each model's share drawn on its own, as
// if the models had been asked different questions, and 75% sure being enough.
func apart(scores [][]float64, cost []float64, sure float64) (use int, near []float64) {
	n := len(cost)
	g := rand.New(rand.NewPCG(7, 7))
	right := make([]float64, n)
	for _, r := range scores {
		for m := range right {
			right[m] += r[m]
		}
	}
	near = make([]float64, n)
	x := make([]float64, n)
	for range 1000 {
		for m := range x {
			a, b := 0.0, 0.0
			for _, r := range scores { // gamma variables with whole shapes, near enough for a baseline
				if r[m] >= 0.5 {
					a += g.ExpFloat64()
				} else {
					b += g.ExpFloat64()
				}
			}
			a, b = a+g.ExpFloat64(), b+g.ExpFloat64()
			x[m] = a / (a + b)
		}
		top := x[highest(x)]
		for m := range x {
			if x[m] >= top-Near {
				near[m] += 0.001
			}
		}
	}
	use = -1
	for m := range near {
		if near[m] >= sure-1e-9 && (use < 0 || cost[m] < cost[use]) {
			use = m
		}
	}
	if use < 0 {
		use = highest(near)
	}
	return use, near
}

func aside(name string) bool {
	h := fnv.New32a()
	_, _ = h.Write([]byte(name))
	return h.Sum32()%2 == 1
}

// Is somebody who is told "90% sure" right nine times in ten? Some rows of a task are the
// tests; the truth is what the models do on all its other rows.
func TestWhatIsSaidToBeSureIs(t *testing.T) {
	in := load(t)
	models := names(len(in.Models))
	type tally struct{ said, came, n float64 }
	for _, half := range []string{"first half of the tasks", "tasks kept aside"} {
		for _, size := range []int{20, 50, 100} {
			var bins [2][5]tally // by method, then by what was said
			var told, wrong, none, old, oldWrong int
			var mu sync.Mutex
			each(in.Tasks, func(k int, task task) {
				if len(task.Scores) < 400 || aside(task.Name) != (half == "tasks kept aside") {
					return // too few rows to know the truth to a few points
				}
				g := rand.New(rand.NewPCG(uint64(k), uint64(size)))
				for range 25 {
					o := g.Perm(len(task.Scores))
					var tests, costs, rest [][]float64
					for i, row := range o {
						if i < size {
							tests, costs = append(tests, task.Scores[row]), append(costs, task.Costs[row])
						} else {
							rest = append(rest, task.Scores[row])
						}
					}
					truth := means(rest, len(models))
					top := truth[highest(truth)]
					a := On(models, asCases(models, tests, costs), nil)
					use, near := apart(tests, means(costs, len(models)), 0.75)
					mu.Lock()
					for m, op := range a.Opinions {
						for method, said := range []float64{op.Near, near[m]} {
							if said < 0.02 {
								continue // nobody would think of using it
							}
							b := &bins[method][min(4, int(said*5))]
							b.said, b.n = b.said+said, b.n+1
							if truth[m] >= top-Near {
								b.came++
							}
						}
						if a.Use == op.Model {
							told++
							if truth[m] < top-Near {
								wrong++
							}
						}
					}
					if a.Use == "" {
						none++
					}
					if old++; truth[use] < top-Near {
						oldWrong++
					}
					mu.Unlock()
				}
			})
			line := ""
			gap, n := 0.0, 0.0
			for _, b := range bins[0] {
				if b.n > 0 {
					line += fmt.Sprintf("  said %.0f%% was %.0f%%", 100*b.said/b.n, 100*b.came/b.n)
					gap, n = gap+math.Abs(b.said-b.came), n+b.n
				}
			}
			oldGap, m := 0.0, 0.0
			for _, b := range bins[1] {
				oldGap, m = oldGap+math.Abs(b.said-b.came), m+b.n
			}
			t.Logf("%s, %3d cases:%s", half, size, line)
			t.Logf("    off by %.1f points on average (%.1f for the first method); advice given in %.0f%%, wrong in %.1f%% of it (first method: always given, wrong in %.1f%%)",
				100*gap/n, 100*oldGap/m, 100*float64(told)/float64(told+none), 100*float64(wrong)/float64(max(1, told)), 100*float64(oldWrong)/float64(old))
			if half == "tasks kept aside" && float64(wrong) > (1-Sure)*float64(told) {
				t.Errorf("advice was wrong in %d of %d", wrong, told)
			}
		}
	}
}

// each runs f on every task, a few at a time.
func each(tasks []task, f func(int, task)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, runtime.GOMAXPROCS(0))
	for k, x := range tasks {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			f(k, x)
		}()
	}
	wg.Wait()
}

const (
	tests   = 20   // before a prompt goes live
	live    = 2000 // requests after it
	audited = 0.03 // of them are sent to every model and judged, chosen at random
	recheck = 100  // requests between two opinions, where audits come in
	recent  = 100  // cases an opinion goes by, so that it follows a model that changes
	times   = 12
)

type outcome struct{ right, cost, good float64 }

// story is one run of a prompt, settled beforehand: every rule meets the same tests, the
// same requests in the same order, the same audits and the same bad luck.
type story struct {
	tests, requests []int
	audit           []bool
	luck            []float64
	truth           []float64
}

func tell(g *rand.Rand, x task) story {
	o := g.Perm(len(x.Scores))
	s := story{tests: o[:tests], requests: make([]int, live), audit: make([]bool, live), luck: make([]float64, live)}
	for j := range live {
		s.requests[j], s.audit[j], s.luck[j] = o[tests+g.IntN(len(o)-tests)], g.Float64() < audited, g.Float64()
	}
	rest := make([][]float64, 0, len(o)-tests)
	for _, row := range o[tests:] {
		rest = append(rest, x.Scores[row])
	}
	s.truth = means(rest, len(x.Scores[0]))
	return s
}

// harm says how much of its right answers the model used at first has lost by request j.
var harms = []struct {
	name string
	loss func(j int) float64
}{
	{"nothing changes", func(int) float64 { return 0 }},
	{"the model in use loses 40% of its right answers at once, half way", func(j int) float64 {
		if j < live/2 {
			return 0
		}
		return 0.4
	}},
	{"it loses them little by little", func(j int) float64 { return 0.4 * float64(j) / live }},
}

func (s story) run(x task, rule string, loss func(int) float64) (out outcome) {
	n := len(x.Scores[0])
	models := names(n)
	var scores, costs [][]float64
	for _, row := range s.tests {
		scores, costs = append(scores, x.Scores[row]), append(costs, x.Costs[row])
	}
	right, cost := means(scores, n), means(costs, n)
	pick := func(scores, costs [][]float64) int {
		a := on(models, asCases(models, scores, costs), nil, 500)
		if a.Use == "" {
			a.Use = a.Best // the safe choice, until there is advice
		}
		for m, name := range models {
			if name == a.Use {
				return m
			}
		}
		return 0
	}
	use := 0
	switch rule {
	case "router":
		use = router(right, cost)
	case "best":
		use = highest(right)
	case "first advice":
		use, _ = apart(scores, cost, 0.75)
	default:
		use = pick(scores, costs)
	}
	first := use // the one that is about to get worse
	for j, row := range s.requests {
		if rule == "advice, with audits" && j > 0 && j%recheck == 0 {
			from := max(0, len(scores)-recent)
			use = pick(scores[from:], costs[from:])
		}
		gone := loss(j)
		score := func(m int) float64 {
			if m == first && s.luck[j] < gone {
				return 0
			}
			return x.Scores[row][m]
		}
		out.right += score(use) / live
		out.cost += x.Costs[row][use] / live
		if rule == "advice, with audits" && s.audit[j] {
			all := make([]float64, n)
			for m := range all {
				all[m] = score(m)
				if m != use {
					out.cost += x.Costs[row][m] / live
				}
			}
			scores, costs = append(scores, all), append(costs, x.Costs[row])
		}
		top := 0.0
		for m, q := range s.truth {
			if m == first {
				q *= 1 - gone
			}
			top = max(top, q)
		}
		mine := s.truth[use]
		if use == first {
			mine *= 1 - gone
		}
		if mine >= top-Near {
			out.good += 1.0 / live
		}
	}
	return out
}

func TestReplay(t *testing.T) {
	in := load(t)
	rules := []string{"router", "best", "first advice", "advice", "advice, with audits"}
	t.Logf("%d tasks, %d models; %d tests, then %d requests, %d times over", len(in.Tasks), len(in.Models), tests, live, times)
	for _, harm := range harms {
		got := make([][]outcome, len(in.Tasks)) // by task, then rule
		each(in.Tasks, func(k int, x task) {
			got[k] = make([]outcome, len(rules))
			for r := range times {
				s := tell(rand.New(rand.NewPCG(uint64(k), uint64(r))), x)
				for i, rule := range rules {
					o := s.run(x, rule, harm.loss)
					got[k][i].right += o.right / times
					got[k][i].cost += o.cost / times
					got[k][i].good += o.good / times
				}
			}
		})
		t.Logf("%s:", harm.name)
		for i, rule := range rules {
			var each, traffic outcome
			rows := 0.0
			for k, x := range in.Tasks {
				o, w := got[k][i], float64(len(x.Scores))
				each.right, each.cost, each.good = each.right+o.right, each.cost+o.cost, each.good+o.good
				traffic.right, traffic.cost, rows = traffic.right+w*o.right, traffic.cost+w*o.cost, rows+w
			}
			n := float64(len(in.Tasks))
			low, high := between(got, i, 0)
			t.Logf("  %-20s right %.1f%% (%+.1f to %+.1f against the router)  $%.2f per 1,000  within 10 points %.0f%%   by size of task: %.1f%%, $%.2f",
				rule, 100*each.right/n, 100*low, 100*high, 1000*each.cost/n, 100*each.good/n, 100*traffic.right/rows, 1000*traffic.cost/rows)
		}
	}
}

// between is the range of the difference in right answers between two rules, 19 times in
// 20. Whole tasks are drawn, as everything within one goes together.
func between(got [][]outcome, a, b int) (low, high float64) {
	g := rand.New(rand.NewPCG(3, 3))
	d := make([]float64, 2000)
	for r := range d {
		for range got {
			k := g.IntN(len(got))
			d[r] += (got[k][a].right - got[k][b].right) / float64(len(got))
		}
	}
	sort.Float64s(d)
	return d[len(d)/40], d[len(d)-len(d)/40]
}
