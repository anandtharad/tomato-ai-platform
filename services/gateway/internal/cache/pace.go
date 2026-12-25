package cache

import (
	"sync"
	"time"

	"tomato/gateway/internal/cpu"
)

// modelShare is how much of the processor the models may use while the gateway is
// busy. The rest is for passing requests on, which is what callers wait for.
const modelShare = 0.5

// pace decides whether a model may run now. In quiet times it always may. When busy,
// work that does not fit the share is skipped, never queued: a miss costs a little
// money, and a queue would cost everybody time.
type pace struct {
	mu    sync.Mutex
	lanes []time.Time // when each may next be used
	cpus  float64
}

func newPace(cpus float64, threads int) *pace {
	return &pace{lanes: make([]time.Time, max(1, int(cpus*modelShare)/threads)), cpus: cpus}
}

// start returns a function to call when the work is done, or false.
func (p *pace) start(busy bool) (func(), bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	lane := -1
	for i, free := range p.lanes {
		if !now.Before(free) {
			lane = i
			p.lanes[i] = now.Add(time.Minute) // until done
			break
		}
	}
	if lane < 0 {
		return func() {}, !busy
	}
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		took := time.Since(now)
		used := float64(took) * float64(cpu.Threads()*len(p.lanes))
		p.lanes[lane] = time.Now().Add(max(0, time.Duration(used/(p.cpus*modelShare))-took))
	}, true
}
