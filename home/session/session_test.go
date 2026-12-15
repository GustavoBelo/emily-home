package session

import (
	"testing"
	"time"
)

func TestGrantLifetime(t *testing.T) {
	var g Gate
	first := g.Authorize(time.Minute)
	if !first() {
		t.Fatal("fresh grant rejected")
	}
	g.Lock()
	if first() {
		t.Fatal("reply allowed after lock")
	}
	second := g.Authorize(time.Minute)
	if first() || !second() {
		t.Fatal("reply crossed sessions")
	}
	if g.Authorize(0)() || second() {
		t.Fatal("expired or replaced grant accepted")
	}
}
