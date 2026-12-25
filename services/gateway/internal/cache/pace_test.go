package cache

import (
	"testing"
	"time"

	"tomato/gateway/internal/cpu"
)

func TestPace(t *testing.T) {
	p := newPace(float64(cpu.Threads()), cpu.Threads()) // one lane, and work that takes all the processor
	done, ok := p.start(true)
	if !ok {
		t.Fatal("the first should run")
	}
	if _, ok := p.start(true); ok {
		t.Error("a second at the same time should not")
	}
	if _, ok := p.start(false); !ok {
		t.Error("in quiet times everything runs")
	}
	time.Sleep(20 * time.Millisecond)
	done()
	if _, ok := p.start(true); ok {
		t.Error("it should rest for as long as it worked")
	}
	time.Sleep(40 * time.Millisecond)
	if _, ok := p.start(true); !ok {
		t.Error("it should have rested enough")
	}
}
