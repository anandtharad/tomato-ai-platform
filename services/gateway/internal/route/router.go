package route

import (
	"sort"
	"sync"
	"time"

	"tomato/gateway/internal/llm"
	"tomato/gateway/internal/prompt"
	"tomato/gateway/internal/provider"
)

const ewmaHalfLife = time.Minute

var Policies = map[string]bool{"cheapest": true, "fastest": true, "best": true}

type stat struct {
	ttft float64
	at   time.Time
}

type Router struct {
	Catalog  *provider.Catalog
	breakers map[string]*Breaker
	mu       sync.RWMutex
	stats    map[string]stat
	now      func() time.Time
}

func New(c *provider.Catalog, now func() time.Time) *Router {
	r := &Router{Catalog: c, breakers: map[string]*Breaker{}, stats: map[string]stat{}, now: now}
	for _, m := range c.Models {
		r.breakers[m.Key()] = NewBreaker(now)
		r.stats[m.Key()] = stat{ttft: m.TTFTms}
	}
	return r
}

func (r *Router) Breaker(m *provider.Model) *Breaker { return r.breakers[m.Key()] }

// ObserveTTFT feeds the "fastest" policy. A sample's weight is at least 0.2 and
// grows with the age of what it replaces, so stale readings fade quickly.
func (r *Router) ObserveTTFT(m *provider.Model, d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, now := r.stats[m.Key()], r.now()
	w := 0.2
	if !s.at.IsZero() {
		w = max(w, min(1, now.Sub(s.at).Seconds()/(2*ewmaHalfLife.Seconds())))
	}
	r.stats[m.Key()] = stat{ttft: s.ttft*(1-w) + float64(d.Milliseconds())*w, at: now}
}

func (r *Router) TTFT(m *provider.Model) float64 {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.stats[m.Key()].ttft
}

const (
	enoughCases = 20                  // fewer say too little to act on
	closeEnough = 0.10                // how far below the best a model may be and still be chosen for price or speed
	scoreLife   = 30 * 24 * time.Hour // providers change their models
)

// Tested says how a model did on the prompt in use, if that was tested enough to count.
func (r *Router) Tested(m *provider.Model, scores prompt.Scores) (right, cases int, ok bool) {
	x, ok := scores[m.ID]
	if !ok || x.Cases < enoughCases || r.now().Sub(x.At) > scoreLife {
		return 0, 0, false
	}
	return x.Correct, x.Cases, true
}

// Plan lists every capable model in the order to try. A known model name is
// pinned first; anything else is ordered purely by policy. After the first
// choice the order alternates providers, so one provider's outage costs at most
// one failed attempt before the request leaves it.
//
// Models differ in what they are good at. When the prompt in use has been tested, the
// policy is applied to what was measured on it: models close to the best come first,
// the cheapest of them by cost per right answer; then those not tested; then those
// known to do it badly. Free backup models stay last. measured says that this happened.
func (r *Router) Plan(req *llm.Request, policy string, scores prompt.Scores) (plan []*provider.Model, measured bool) {
	right := func(m *provider.Model) (float64, bool) {
		n, of, ok := r.Tested(m, scores)
		return float64(n) / float64(max(1, of)), ok
	}
	var list []*provider.Model
	for _, m := range r.Catalog.Models {
		if m.Supports(req) {
			list = append(list, m)
		}
	}
	top := -1.0
	for _, m := range list {
		if share, ok := right(m); ok {
			top, measured = max(top, share), true
		}
	}
	const good, untested, poor = 0, 1, 2
	tier := func(m *provider.Model) int {
		switch share, ok := right(m); {
		case !ok:
			return untested
		case share > 0 && share >= top-closeEnough:
			return good
		}
		return poor
	}
	score := func(m *provider.Model) float64 { return m.BlendedPrice() }
	switch policy {
	case "fastest":
		score = r.TTFT
	case "best":
		score = func(m *provider.Model) float64 { return -m.Quality }
	}
	sort.SliceStable(list, func(i, j int) bool {
		x, y := list[i], list[j]
		if a, b := tier(x), tier(y); a != b {
			return a < b
		}
		if p, ok := right(x); ok { // then so has y, being in the same tier
			q, _ := right(y)
			if policy == "best" && p != q {
				return p > q
			}
			if policy != "fastest" {
				a, b := scores[x.ID], scores[y.ID]
				// Cost per right answer: a cheap model that is often wrong is not cheap.
				if c, d := float64(a.Cost)*float64(b.Correct), float64(b.Cost)*float64(a.Correct); c != d {
					return c < d
				}
			}
		}
		a, b := score(x), score(y)
		if a != b {
			return a < b
		}
		return x.Quality > y.Quality
	})
	if measured { // alternate providers among equals only: a poor model is no stand-in for a good one
		var out []*provider.Model
		for i := 0; i < len(list); {
			j := i
			for j < len(list) && tier(list[j]) == tier(list[i]) {
				j++
			}
			out = append(out, spread(list[i:j])...)
			i = j
		}
		list = out
	} else {
		list = spread(list)
	}
	sort.SliceStable(list, func(i, j int) bool { return !list[i].Provider.Backup && list[j].Provider.Backup })
	if pin := r.Catalog.Find(req.Model); pin != nil {
		for i, m := range list {
			if m == pin {
				list = append(append([]*provider.Model{pin}, list[:i]...), list[i+1:]...)
				break
			}
		}
	}
	return list, measured
}

func spread(list []*provider.Model) []*provider.Model {
	seen, round := map[string]int{}, map[*provider.Model]int{}
	for _, m := range list {
		round[m] = seen[m.Provider.Name]
		seen[m.Provider.Name]++
	}
	sort.SliceStable(list, func(i, j int) bool { return round[list[i]] < round[list[j]] })
	return list
}
