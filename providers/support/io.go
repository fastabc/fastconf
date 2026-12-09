package support

import (
	"context"
	"fmt"
	"io"
	"math"

	"github.com/fastabc/fastconf/contracts"
)

// ReadAllMax reads at most max+1 bytes and rejects oversized documents with contracts.ErrTooLarge.
// Non-positive max uses contracts.DefaultMaxBodyBytes.
func ReadAllMax(r io.Reader, max int64) ([]byte, error) {
	if max <= 0 {
		max = contracts.DefaultMaxBodyBytes
	}
	limit := max
	if limit < math.MaxInt64 {
		limit++
	}
	b, err := io.ReadAll(io.LimitReader(r, limit))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%w: limit=%d bytes", contracts.ErrTooLarge, max)
	}
	return b, nil
}

// SafeError displays only a caller-chosen message while preserving the cause
// for errors.Is/As. SDK errors can contain credentials or document contents.
func SafeError(message string, cause error) error { return &safeError{message, cause} }

type safeError struct {
	message string
	cause   error
}

func (e *safeError) Error() string { return e.message }
func (e *safeError) Unwrap() error { return e.cause }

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
		panic("providers/support: uninitialized LoadGate; use NewLoadGate")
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
		panic("providers/support: uninitialized LoadGate; use NewLoadGate")
	}
	<-g.ch
}
