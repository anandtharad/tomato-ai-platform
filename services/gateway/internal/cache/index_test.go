package cache

import (
	"math/rand/v2"
	"testing"
	"time"
)

func randomRows(n int) (*[dim]int16, []int8) {
	var q [dim]int16
	for i := range q {
		q[i] = int16(rand.IntN(255) - 127)
	}
	rows := make([]int8, n*dim)
	for i := range rows {
		rows[i] = int8(rand.IntN(255) - 127)
	}
	return &q, rows
}

func TestScanMatchesPlainCode(t *testing.T) {
	for _, n := range []int{0, 1, 2, 7, 300} {
		q, rows := randomRows(n)
		a, b := make([]int32, n+1), make([]int32, n+1)
		a[n], b[n] = 42, 42 // must stay untouched
		scan(q, rows, a)
		scanPlain(q, rows, b)
		for i := range a {
			if a[i] != b[i] {
				t.Fatalf("%d rows, row %d: %d, want %d", n, i, a[i], b[i])
			}
		}
	}
	var q [dim]int16
	rows, dots := make([]int8, dim), make([]int32, 1)
	for i := range q {
		q[i], rows[i] = -127, -128
	}
	if scan(&q, rows, dots); dots[0] != dim*127*128 {
		t.Fatalf("extremes: %d", dots[0])
	}
}

func BenchmarkScan2000(b *testing.B) {
	q, rows := randomRows(2000)
	dots := make([]int32, 2000)
	b.Run("kernel", func(b *testing.B) {
		for b.Loop() {
			scan(q, rows, dots)
		}
	})
	b.Run("plain", func(b *testing.B) {
		for b.Loop() {
			scanPlain(q, rows, dots)
		}
	})
}

func TestIndexForgetsOldestAndExpired(t *testing.T) {
	var m memory
	s := m.scope("a")
	v := make([]byte, dim)
	for i := range v {
		v[i] = 8 // length 128, close enough to a unit vector times 127
	}
	for i := range scopeSize + 5 {
		s.add(question{id: string(rune(i)), at: time.Now().Add(-time.Hour)}, v)
	}
	if len(s.questions) != scopeSize || len(s.rows) != scopeSize*dim || s.next != 5 {
		t.Fatalf("%d questions, next %d", len(s.questions), s.next)
	}
	if got := s.find(v, 0, time.Minute, 8); len(got) != 0 {
		t.Fatalf("%d expired questions found", len(got))
	}
	if got := s.find(v, 1, 2*time.Hour, 8); len(got) != 0 {
		t.Fatal("a question about something else was found")
	}
	if got := s.find(v, 0, 2*time.Hour, 8); len(got) != 8 {
		t.Fatalf("%d found, want 8", len(got))
	}
	m.grew(scopeSize)
	m.scope("b")
	m.grew(indexSize)
	if m.scopes["a"] != nil || m.scopes["b"] == nil {
		t.Fatal("the scope unused for longest should go first")
	}
}
