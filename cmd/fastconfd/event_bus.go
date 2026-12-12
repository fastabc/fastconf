package main

import (
	"context"
	"sync"

	"github.com/fastabc/fastconf"
)

const defaultMaxSubscribers = 256

// eventBus is a tiny pub/sub fed by the manager's Committed events; SSE
// subscribers read from a buffered channel each.
type eventBus struct {
	mu      sync.Mutex
	maxSubs int
	// A closed stream retains its admission slot until the handler exits.
	subs map[chan fastconf.ReloadCause]bool // true while accepting events
}

func newEventBus(maxSubs int) *eventBus {
	if maxSubs <= 0 {
		maxSubs = defaultMaxSubscribers
	}
	return &eventBus{maxSubs: maxSubs, subs: make(map[chan fastconf.ReloadCause]bool)}
}

// Observe implements fastconf.Observer.
func (b *eventBus) Observe(_ context.Context, e fastconf.Event) {
	if c, ok := e.(fastconf.Committed); ok {
		b.publish(c.Cause)
	}
}

// publish disconnects a subscriber whose buffer is full rather than dropping
// the cause silently: closing its channel ends the SSE stream, and the client
// reconnects and reads the current state.
func (b *eventBus) publish(cause fastconf.ReloadCause) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for c, active := range b.subs {
		if !active {
			continue
		}
		select {
		case c <- cause:
		default:
			b.subs[c] = false
			close(c)
		}
	}
}

func (b *eventBus) subscribe() chan fastconf.ReloadCause {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.subs) >= b.maxSubs {
		return nil
	}
	c := make(chan fastconf.ReloadCause, 8)
	b.subs[c] = true
	return c
}

// unsubscribe closes c unless publish already disconnected it.
func (b *eventBus) unsubscribe(c chan fastconf.ReloadCause) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.subs[c] {
		close(c)
	}
	delete(b.subs, c)
}
