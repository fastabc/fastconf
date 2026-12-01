package providerkit

import "context"

// LoadGate serializes concurrent Load or login operations while honoring caller
// context cancellation.
type LoadGate struct {
	ch chan struct{}
}

// NewLoadGate creates a ready-to-use LoadGate.
func NewLoadGate() LoadGate {
	return LoadGate{ch: make(chan struct{}, 1)}
}

// Acquire blocks until the gate is acquired or ctx is canceled.
// LoadGate must be created with NewLoadGate.
func (g LoadGate) Acquire(ctx context.Context) error {
	if g.ch == nil {
		panic("providerkit: uninitialized LoadGate; use NewLoadGate")
	}
	select {
	case g.ch <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	// Cancellation may race with acquisition of an available gate.
	if err := ctx.Err(); err != nil {
		<-g.ch
		return err
	}
	return nil
}

// Release frees the gate acquired by a prior Acquire call.
func (g LoadGate) Release() {
	if g.ch == nil {
		panic("providerkit: uninitialized LoadGate; use NewLoadGate")
	}
	<-g.ch
}
