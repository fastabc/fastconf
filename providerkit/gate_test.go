package providerkit

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestLoadGateSerializesAndHonorsCancel(t *testing.T) {
	gate := NewLoadGate()

	if err := gate.Acquire(context.Background()); err != nil {
		t.Fatalf("initial Acquire: %v", err)
	}

	// Second waiter should fail when its context cancels while the gate is held.
	ctx, cancel := context.WithCancel(context.Background())
	waiterDone := make(chan error, 1)
	go func() {
		waiterDone <- gate.Acquire(ctx)
	}()
	cancel()

	select {
	case err := <-waiterDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter err = %v; want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled waiter did not return in time")
	}

	// Third waiter should succeed as soon as the first holder releases.
	acquired := make(chan error, 1)
	go func() {
		if err := gate.Acquire(context.Background()); err != nil {
			acquired <- err
			return
		}
		gate.Release()
		acquired <- nil
	}()
	gate.Release()

	select {
	case err := <-acquired:
		if err != nil {
			t.Fatalf("second holder Acquire: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second holder did not acquire gate in time")
	}
}

func TestLoadGateRejectsAlreadyCanceledContext(t *testing.T) {
	gate := NewLoadGate()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Run repeatedly to exercise the race between select branches when gate is free.
	for range 32 {
		if err := gate.Acquire(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("Acquire(canceled) = %v; want context.Canceled", err)
		}
	}
	// Gate must still be free after canceled calls.
	if err := gate.Acquire(context.Background()); err != nil {
		t.Fatalf("Acquire after canceled calls: %v", err)
	}
	gate.Release()
}

func TestLoadGatePanicsWhenUninitialized(t *testing.T) {
	var zero LoadGate
	assertPanics := func(name string, fn func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Fatalf("%s did not panic on zero LoadGate", name)
			}
		}()
		fn()
	}
	assertPanics("Acquire", func() { _ = zero.Acquire(context.Background()) })
	assertPanics("Release", func() { zero.Release() })
}
