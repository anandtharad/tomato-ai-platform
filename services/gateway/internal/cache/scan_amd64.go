package cache

import "golang.org/x/sys/cpu"

//go:noescape
func scanAVX2(q *int16, rows *int8, n int, dots *int32)

var hasAVX2 = cpu.X86.HasAVX2

func scan(q *[dim]int16, rows []int8, dots []int32) {
	if n := len(rows) / dim; hasAVX2 && n > 0 {
		_ = dots[n-1]
		scanAVX2(&q[0], &rows[0], n, &dots[0])
		return
	}
	scanPlain(q, rows, dots)
}
