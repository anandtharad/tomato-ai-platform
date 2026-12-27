package store

import (
	"time"

	"golang.org/x/sys/unix"
)

// limitUnanswered ends a connection when what we sent is not acknowledged in time.
func limitUnanswered(fd uintptr, d time.Duration) {
	_ = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT, int(d.Milliseconds()))
}
