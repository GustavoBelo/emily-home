// Package session guards a single voice endpoint. The zero value is locked.
package session

import (
	"sync"
	"time"
)

type Gate struct {
	mu      sync.Mutex
	current *grant
}

type grant struct{ until time.Time }

// Authorize must only be called by the trusted device adapter after authentication.
// The returned check belongs to this grant, so a late reply cannot cross sessions.
func (g *Gate) Authorize(lifetime time.Duration) func() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := &grant{time.Now().Add(lifetime)}
	g.current = s
	return func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.current == s && time.Now().Before(s.until)
	}
}

// Lock invalidates pending replies on mute, disconnect or explicit sign-out.
func (g *Gate) Lock() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.current = nil
}
