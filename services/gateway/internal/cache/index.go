package cache

import (
	"container/list"
	"math"
	"sort"
	"sync"
	"time"
)

const (
	dim       = 256
	scopeSize = 2000   // questions compared per team and setting
	indexSize = 40_000 // questions held in memory across all of them, about 25 MB

	// Vectors are unit length times 127, so this is minCosine squared up, less a
	// little for rounding. The exact cosine is not needed beyond ranking.
	minDot = minCosine * 127 * 127 * 0.99
)

// scanPlain is what scan does, one value at a time.
func scanPlain(q *[dim]int16, rows []int8, dots []int32) {
	for i := range len(rows) / dim {
		row := rows[i*dim : (i+1)*dim]
		var sum int32
		for j, x := range row {
			sum += int32(q[j]) * int32(x)
		}
		dots[i] = sum
	}
}

// question is one stored question as held in memory. Its answer stays in Redis.
type question struct {
	id    string
	text  string
	marks uint64
	at    time.Time
}

// scope holds the recent questions of one team under one setting. Vectors sit in
// one block so they can be scanned without following pointers.
type scope struct {
	mu        sync.Mutex
	key       string
	rows      []int8
	questions []question
	next      int    // where the next one goes once full
	last      string // newest stream entry read
	checked   time.Time
	more      bool
	loading   bool
	place     *list.Element
}

func (s *scope) add(q question, vector []byte) {
	if len(vector) != dim {
		return
	}
	if len(s.questions) < scopeSize {
		s.questions = append(s.questions, q)
		for _, b := range vector {
			s.rows = append(s.rows, int8(b))
		}
		return
	}
	s.questions[s.next] = q
	for i, b := range vector {
		s.rows[s.next*dim+i] = int8(b)
	}
	s.next = (s.next + 1) % scopeSize
}

type near struct {
	question
	dot   int32
	close float64 // exact cosine
}

// find returns the closest recent questions that point at the same things.
func (s *scope) find(vector []byte, marks uint64, ttl time.Duration, keep int) []near {
	if len(vector) != dim {
		return nil
	}
	var q [dim]int16
	for i, b := range vector {
		q[i] = int16(int8(b))
	}
	oldest := time.Now().Add(-ttl)
	s.mu.Lock()
	defer s.mu.Unlock()
	var dots [scopeSize]int32
	scan(&q, s.rows, dots[:])
	var out []near
	for i, d := range dots[:len(s.questions)] {
		if d >= int32(math.Floor(minDot)) && s.questions[i].marks == marks && s.questions[i].at.After(oldest) {
			out = append(out, near{question: s.questions[i], dot: d, close: cosine(&q, s.rows[i*dim:(i+1)*dim])})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].close != out[j].close {
			return out[i].close > out[j].close
		}
		return out[i].at.After(out[j].at)
	})
	return out[:min(len(out), keep)]
}

func cosine(a *[dim]int16, b []int8) float64 {
	var dot, aa, bb float64
	for i, y := range b {
		x, y := float64(a[i]), float64(y)
		dot, aa, bb = dot+x*y, aa+x*x, bb+y*y
	}
	if aa == 0 || bb == 0 {
		return 0
	}
	return dot / math.Sqrt(aa*bb)
}

// memory keeps the most recently used scopes.
type memory struct {
	mu     sync.Mutex
	scopes map[string]*scope
	order  list.List
	held   int // rough count of questions, refreshed as scopes grow
}

func (m *memory) scope(key string) *scope {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.scopes == nil {
		m.scopes = map[string]*scope{}
	}
	s := m.scopes[key]
	if s == nil {
		s = &scope{key: key, last: "-"}
		s.place = m.order.PushFront(s)
		m.scopes[key] = s
	} else {
		m.order.MoveToFront(s.place)
	}
	return s
}

// grew records new questions and lets go of scopes unused for longest.
func (m *memory) grew(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for m.held += n; m.held > indexSize && m.order.Len() > 1; {
		old, _ := m.order.Remove(m.order.Back()).(*scope)
		delete(m.scopes, old.key)
		old.mu.Lock()
		m.held -= len(old.questions)
		old.mu.Unlock()
	}
}
