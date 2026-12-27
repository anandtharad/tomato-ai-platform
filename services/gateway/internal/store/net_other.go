//go:build !linux

package store

import "time"

func limitUnanswered(uintptr, time.Duration) {} // keep-alive alone has to do
