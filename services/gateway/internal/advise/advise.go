// Package advise works out which model a prompt should go to, and how sure that is.
//
// All models are compared on the same test cases. Models tend to fail on the same hard
// cases, so two shares of right answers say less than the cases on which they differ. The
// cases are drawn again and again with random weights (the Bayesian bootstrap), the same
// weights for every model, and each time it is noted which models come within reach of the
// best. Nothing is assumed about the scores: they may be right or wrong, or in between.
//
// What callers say afterwards is not mixed in. Those who send a score chose to, and that
// is another kind of evidence; the page shows it on its own.
//
// It only gives advice, and it may say that there is not enough to go on.
package advise

import (
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
)

const (
	Near = 0.10 // how far below the best model a model may be; the router's own allowance
	// Sure is how likely that must be before a model is advised: advice may be wrong one
	// time in ten. On a public benchmark it was wrong less often than that; the single
	// figures are rougher, and too sure by about ten points at the top. See replay_test.go.
	Sure    = 0.90
	Enough  = 20   // cases that all models compared have been asked
	Silent  = 0.10 // a model that gives no answer more often than this is left out
	worth   = 0.10 // below this chance a cheaper model is not worth another look
	draws   = 4000
	mostAsk = 2000 // cases; past this the forecast says "more than"
)

// Answer is what one model made of one case. A case it gave no answer to counts as wrong:
// whoever asked was not helped.
type Answer struct {
	Score  float64 // 0 to 1
	Cost   float64 // in any unit
	Silent bool    // no answer came
}

// Case is one test case with the answers it got, by model. Kind is what sort of case it is
// (a task, a language, a difficulty), if anybody said.
type Case struct {
	Kind    string
	Answers map[string]Answer
}

// Opinion is what to think of one model.
type Opinion struct {
	Model string  `json:"model"`
	Share float64 `json:"share"` // of the cases, right
	Low   float64 `json:"low"`   // and the range it is in, nine times out of ten
	High  float64 `json:"high"`
	Near  float64 `json:"near"` // the chance that it is good enough: at most 10 points below the best
	Cost  float64 `json:"cost"` // of a case, on these cases
	// Better and Worse count the cases on which it and the model with the most right
	// answers differ. All else they have in common.
	Better int                `json:"better"`
	Worse  int                `json:"worse"`
	Kinds  map[string]float64 `json:"kinds,omitempty"` // right answers for each kind of case
}

// Left is a model that could not be compared, and why.
type Left struct {
	Model string `json:"model"`
	Why   string `json:"why"`
}

// Advice names the model to use, or says why it cannot.
type Advice struct {
	Use      string         `json:"use"`             // empty if nothing can be said yet
	Why      string         `json:"why,omitempty"`   // then, why not
	More     int            `json:"more,omitempty"`  // about how many more cases would do
	Try      []string       `json:"try,omitempty"`   // cheaper, and may be good enough after all
	Best     string         `json:"best,omitempty"`  // most right answers: the safe choice meanwhile
	Cases    int            `json:"cases"`           // that all models below were asked
	Kinds    map[string]int `json:"kinds,omitempty"` // how many of each kind
	Opinions []Opinion      `json:"opinions"`
	Left     []Left         `json:"left,omitempty"`
}

// table is the cases that all compared models were asked, as numbers.
type table struct {
	models []string
	kind   []int
	kinds  []string
	score  [][]float64 // by case, then model
	cost   [][]float64
}

// On gives advice about the models, from cases. weights says how much each kind of case
// matters, such as its share of real requests; nil takes the cases as they come. The same
// evidence always gives the same advice.
func On(models []string, cases []Case, weights map[string]float64) Advice {
	return on(models, cases, weights, draws)
}

func on(models []string, cases []Case, weights map[string]float64, draws int) Advice {
	t, left := gather(models, cases)
	out := Advice{Cases: len(t.score), Left: left, Opinions: []Opinion{}}
	if len(t.models) < 2 || len(t.score) < Enough {
		out.Why = fmt.Sprintf("It takes two models that were asked the same %d cases.", Enough)
		return out
	}
	near, shares := t.draw(weights, draws, rand.New(rand.NewPCG(7, 7)))
	n := len(t.models)
	mean, cost := make([]float64, n), make([]float64, n)
	for i := range t.score {
		for m := range n {
			mean[m] += t.score[i][m]
			cost[m] += t.cost[i][m]
		}
	}
	for m := range n {
		mean[m], cost[m] = mean[m]/float64(len(t.score)), cost[m]/float64(len(t.score))
	}
	use, best := -1, 0
	for m := range n {
		if mean[m] > mean[best] || mean[m] == mean[best] && cost[m] < cost[best] {
			best = m
		}
		if near[m] >= Sure && (use < 0 || cost[m] < cost[use]) {
			use = m
		}
	}
	out.Best = t.models[best]
	if len(t.kinds) > 1 {
		out.Kinds = map[string]int{}
		for _, k := range t.kind {
			out.Kinds[t.kinds[k]]++
		}
	}
	for m := range n {
		sort.Float64s(shares[m])
		o := Opinion{Model: t.models[m], Share: mean[m], Low: min(mean[m], shares[m][draws/20]), High: max(mean[m], shares[m][draws-draws/20]), Near: math.Round(near[m]*1000) / 1000, Cost: cost[m]}
		for i := range t.score {
			switch a, b := t.score[i][m], t.score[i][best]; {
			case a > b:
				o.Better++
			case a < b:
				o.Worse++
			}
		}
		if len(t.kinds) > 1 {
			sum, of := make([]float64, len(t.kinds)), make([]float64, len(t.kinds))
			for i, k := range t.kind {
				sum[k], of[k] = sum[k]+t.score[i][m], of[k]+1
			}
			o.Kinds = map[string]float64{}
			for k, name := range t.kinds {
				o.Kinds[name] = sum[k] / of[k]
			}
		}
		out.Opinions = append(out.Opinions, o)
	}
	if use < 0 {
		out.Why = fmt.Sprintf("No model is %.0f%% sure to be within %.0f points of the best.", 100*Sure, 100*Near)
		out.More = t.more(best)
		use = best
	} else {
		out.Use = t.models[use]
	}
	for m := range n {
		if cost[m] < cost[use] && near[m] >= worth {
			out.Try = append(out.Try, t.models[m])
		}
	}
	return out
}

// gather keeps the models that can be compared and the cases all of them were asked.
func gather(models []string, cases []Case) (t table, left []Left) {
	for _, m := range models {
		asked, silent := 0, 0
		for _, c := range cases {
			if a, ok := c.Answers[m]; ok {
				asked++
				if a.Silent {
					silent++
				}
			}
		}
		switch {
		case asked < Enough:
			left = append(left, Left{m, fmt.Sprintf("asked %d of at least %d cases", asked, Enough)})
		case float64(silent) > Silent*float64(asked):
			left = append(left, Left{m, fmt.Sprintf("no answer to %d of %d cases", silent, asked)})
		default:
			t.models = append(t.models, m)
		}
	}
	at := map[string]int{}
	for _, c := range cases {
		score, cost := make([]float64, len(t.models)), make([]float64, len(t.models))
		whole := len(t.models) > 0
		for i, m := range t.models {
			a, ok := c.Answers[m]
			whole = whole && ok
			if !a.Silent {
				score[i] = min(1, max(0, a.Score))
			}
			cost[i] = a.Cost
		}
		if !whole {
			continue
		}
		k, ok := at[c.Kind]
		if !ok {
			k = len(t.kinds)
			at[c.Kind], t.kinds = k, append(t.kinds, c.Kind)
		}
		t.kind, t.score, t.cost = append(t.kind, k), append(t.score, score), append(t.cost, cost)
	}
	return t, left
}

// draw weighs the cases at random, many times. Within a kind the weights are random and
// between kinds they are given. Each model also has one imagined case that it got right
// and one that it got wrong, or 20 right answers would look like certainty. For answers
// that are right or wrong this makes each model's own range the usual one (a beta
// posterior); what is new is that models are drawn together.
func (t table) draw(weights map[string]float64, rounds int, g *rand.Rand) (near []float64, shares [][]float64) {
	n := len(t.models)
	near, shares = make([]float64, n), make([][]float64, n)
	for m := range shares {
		shares[m] = make([]float64, rounds)
	}
	count, part := make([]float64, len(t.kinds)), make([]float64, len(t.kinds))
	for _, k := range t.kind {
		count[k]++
	}
	total := 0.0
	for k, name := range t.kinds {
		part[k] = count[k]
		if weights != nil {
			part[k] = max(0, weights[name])
		}
		total += part[k]
	}
	if total == 0 {
		copy(part, count)
		total = float64(len(t.kind))
	}
	w, sum, q := make([]float64, len(t.score)), make([]float64, len(t.kinds)), make([]float64, n)
	size := float64(len(t.score))
	for r := range rounds {
		clear(sum)
		for i, k := range t.kind {
			w[i] = g.ExpFloat64()
			sum[k] += w[i]
		}
		clear(q)
		all := 0.0
		for i, k := range t.kind {
			v := w[i]
			if len(t.kinds) > 1 { // each kind keeps its share
				v *= size * part[k] / total / sum[k]
			}
			all += v
			for m, s := range t.score[i] {
				q[m] += v * s
			}
		}
		top := 0.0
		for m := range q {
			right, wrong := g.ExpFloat64(), g.ExpFloat64()
			q[m] = (q[m] + right) / (all + right + wrong)
			shares[m][r] = q[m]
			top = max(top, q[m])
		}
		for m := range q {
			if q[m] >= top-Near {
				near[m] += 1 / float64(rounds)
			}
		}
	}
	return near, shares
}

// more guesses how many more cases like these would make the best model a safe choice.
func (t table) more(best int) int {
	g := rand.New(rand.NewPCG(7, 8))
	for size := 2 * len(t.score); size <= mostAsk; size *= 2 {
		big := table{models: t.models, kinds: []string{""}, kind: make([]int, size), score: make([][]float64, size)}
		for i := range size {
			big.score[i] = t.score[i%len(t.score)]
		}
		if near, _ := big.draw(nil, 400, g); near[best] >= Sure {
			return size - len(t.score)
		}
	}
	return mostAsk
}
