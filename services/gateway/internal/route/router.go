package route

import (
	"sort"
	"sync"
	"time"

	"tomato/gateway/internal/llm"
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

// Plan lists every capable model in the order to try. A known model name is
// pinned first; anything else is ordered purely by policy. After the first
// choice the order alternates providers, so one provider's outage costs at most
// one failed attempt before the request leaves it.
func (r *Router) Plan(req *llm.Request, policy string) []*provider.Model {
	var list []*provider.Model
	for _, m := range r.Catalog.Models {
		if m.Supports(req) {
			list = append(list, m)
		}
	}
	score := func(m *provider.Model) float64 { return m.BlendedPrice() }
	switch policy {
	case "fastest":
		score = r.TTFT
	case "best":
		score = func(m *provider.Model) float64 { return -m.Quality }
	}
	sort.SliceStable(list, func(i, j int) bool {
		a, b := score(list[i]), score(list[j])
		if a != b {
			return a < b
		}
		return list[i].Quality > list[j].Quality
	})
	list = spread(list)
	sort.SliceStable(list, func(i, j int) bool { return !list[i].Provider.Backup && list[j].Provider.Backup })
	if pin := r.Catalog.Find(req.Model); pin != nil {
		for i, m := range list {
			if m == pin {
				list = append(append([]*provider.Model{pin}, list[:i]...), list[i+1:]...)
				break
			}
		}
	}
	return list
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
