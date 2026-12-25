//go:build !amd64

package cache

func scan(q *[dim]int16, rows []int8, dots []int32) { scanPlain(q, rows, dots) }
