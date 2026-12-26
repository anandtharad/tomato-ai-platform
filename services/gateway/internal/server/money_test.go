package server

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestOneTeamCannotTakeEveryPlace(t *testing.T) {
	c := crowd{teams: map[string]*atomic.Int64{}, refused: map[string]refusal{}}
	var leave []func()
	for range 3 {
		l, ok := c.enter("a", 3)
		if !ok {
			t.Fatal("refused below the limit")
		}
		leave = append(leave, l)
	}
	if _, ok := c.enter("a", 3); ok {
		t.Error("a fourth got in")
	}
	if _, ok := c.enter("b", 3); !ok {
		t.Error("another team was refused")
	}
	leave[0]()
	if _, ok := c.enter("a", 3); !ok {
		t.Error("a place was not given back")
	}
}

func TestAKeyOverItsRateIsRemembered(t *testing.T) {
	c := crowd{teams: map[string]*atomic.Int64{}, refused: map[string]refusal{}}
	c.refuse("k", 5, 40*time.Millisecond)
	if c.wait("k", 5) <= 0 || c.wait("other", 5) != 0 {
		t.Error("only that key should wait")
	}
	if c.wait("k", 50) != 0 {
		t.Error("a raised rate must work at once")
	}
	c.refuse("k", 5, 10*time.Millisecond)
	time.Sleep(15 * time.Millisecond)
	if c.wait("k", 5) != 0 {
		t.Error("the wait must end")
	}
}
