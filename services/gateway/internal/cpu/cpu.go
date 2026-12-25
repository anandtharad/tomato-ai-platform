// Package cpu finds how much processor this container may use. A container sees
// every processor of its host, but is frozen for the rest of each tenth of a second
// once it has used its allowance, so running more threads than that adds delay.
package cpu

import (
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

// Allowed is the allowance in processors, which may be a fraction.
var Allowed = sync.OnceValue(func() float64 {
	return allowed("/sys/fs/cgroup", runtime.NumCPU())
})

func allowed(root string, seen int) float64 {
	read := func(name string) []string {
		b, _ := os.ReadFile(root + name)
		return strings.Fields(string(b))
	}
	f := read("/cpu.max") // cgroup v2: "100000 100000", or "max 100000"
	if len(f) != 2 {
		f = append(read("/cpu/cpu.cfs_quota_us"), read("/cpu/cpu.cfs_period_us")...) // v1: -1 is no limit
	}
	if len(f) == 2 {
		quota, err := strconv.ParseFloat(f[0], 64)
		period, err2 := strconv.ParseFloat(f[1], 64)
		if err == nil && err2 == nil && quota > 0 && period > 0 {
			return math.Min(quota/period, float64(seen))
		}
	}
	return float64(seen)
}

// Threads is how many threads one piece of model work should use.
func Threads() int { return max(1, min(2, int(Allowed()))) }
