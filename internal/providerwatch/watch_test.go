package providerwatch

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/fastabc/fastconf/contracts"
)

func TestLatestAndOffer(t *testing.T) {
	var latest Latest
	if snap := latest.Snapshot(); !snap.Stale || snap.Map == nil {
		t.Fatalf("initial snapshot: %#v", snap)
	}
	latest.Store(map[string]any{"value": 1}, "rev")
	snap := latest.Snapshot()
	snap.Map["value"] = 99
	if got := latest.Snapshot(); got.Stale || got.Revision != "rev" || got.Map["value"] != 1 {
		t.Fatalf("snapshot: %#v", got)
	}
	latest.Store(map[string]any{"value": 2}, "")
	if latest.Snapshot().Revision != "rev" {
		t.Fatal("empty revision replaced resume token")
	}
	ch := make(chan contracts.Event, 1)
	if !Offer(ch, contracts.Event{Source: "first"}) || Offer(ch, contracts.Event{Source: "second"}) {
		t.Fatal("offer should drop only when full")
	}
	if (<-ch).Source != "first" {
		t.Fatal("queued event was replaced")
	}
}

func TestBackoffDoublesAndCaps(t *testing.T) {
	b := Backoff{Min: 250 * time.Millisecond, Max: time.Second}
	var got []time.Duration
	for range 5 {
		got = append(got, b.Next())
	}
	if !slices.Equal(got, []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, time.Second, time.Second}) {
		t.Fatalf("delays=%v", got)
	}
	b.Reset()
	if b.Next() != 250*time.Millisecond {
		t.Fatal("reset")
	}
}

func TestBackoffWaitRespectsContextAndHealthyWindow(t *testing.T) {
	b := Backoff{Min: time.Millisecond, Max: 100 * time.Millisecond}
	// Advance once so Reset on healthyWindow can be observed.
	_ = b.Next()
	if !b.Wait(context.Background(), time.Second, 500*time.Millisecond) {
		t.Fatal("Wait returned false on active context")
	}
	// After reset + one Wait (which consumed Min), the next delay should be 2*Min.
	if next := b.Next(); next != 2*time.Millisecond {
		t.Fatalf("next delay after healthyWindow reset = %v; want 2ms", next)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	long := Backoff{Min: time.Minute, Max: time.Minute}
	if long.Wait(ctx, 0, 0) {
		t.Fatal("Wait returned true on canceled context")
	}
}

func TestPollReporterTransitions(t *testing.T) {
	var seen []error
	r := PollReporter{Handler: func(err error) { seen = append(seen, err) }}
	boom := errors.New("boom")
	ctx := context.Background()

	r.Report(ctx, nil)  // already healthy -> ignored
	r.Report(ctx, boom) // healthy -> failing
	r.Report(ctx, boom) // still failing -> ignored
	r.Report(ctx, nil)  // failing -> recovered
	r.Report(ctx, nil)  // healthy -> ignored

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	r.Report(canceled, boom) // canceled -> ignored

	if len(seen) != 2 || !errors.Is(seen[0], boom) || seen[1] != nil {
		t.Fatalf("transitions = %v; want [boom, nil]", seen)
	}
}

func TestPollReporter_HandlerPanicDoesNotChangePollTransitions(t *testing.T) {
	// Even the logger used to diagnose callback failure may be application code.
	previousLogger := slog.Default()
	var loggerCalls int
	slog.SetDefault(slog.New(panickingLogHandler{onHandle: func() { loggerCalls++ }}))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	failure := errors.New("fixture poll failure")
	var seen []error
	reporter := PollReporter{Handler: func(err error) {
		seen = append(seen, err)
		panic("fixture handler panic")
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	reporter.Report(ctx, failure) // first failure is reported, despite the panic
	reporter.Report(ctx, failure) // same transition is not retried
	reporter.Report(ctx, nil)     // first recovery is still reported
	reporter.Report(ctx, nil)     // repeated success is not reported
	reporter.Report(ctx, failure) // a new failure is still reported
	cancel()
	reporter.Report(ctx, nil) // cancellation is not reported as recovery

	if want := []error{failure, nil, failure}; !slices.Equal(seen, want) {
		t.Fatalf("transitions=%v; want %v", seen, want)
	}
	if loggerCalls != len(seen) {
		t.Fatalf("diagnostic attempts=%d; want %d", loggerCalls, len(seen))
	}
}

type panickingLogHandler struct {
	slog.Handler
	onHandle func()
}

func (h panickingLogHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h panickingLogHandler) Handle(context.Context, slog.Record) error {
	h.onHandle()
	panic("fixture logger panic")
}

func TestColdPublisherOwnsGapUntilFirstSuccessfulSend(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := make(chan contracts.Event, 2)
	out <- contracts.Event{}
	out <- contracts.Event{}
	publish := ColdPublisher(ctx, out, "previous")
	if publish(contracts.Event{}) {
		t.Fatal("accepted notification into full queue")
	}
	<-out
	<-out
	start, done := make(chan struct{}), make(chan bool, 2)
	for _, reason := range []string{"lease-renew", "vault-version"} {
		go func() { <-start; done <- publish(contracts.Event{Reason: reason}) }()
	}
	close(start)
	for range 2 {
		select {
		case ok := <-done:
			if !ok {
				t.Fatal("notification rejected with free queue space")
			}
		case <-time.After(time.Second):
			t.Fatal("concurrent publishers did not finish")
		}
	}
	first, second := <-out, <-out
	if !first.Gap || second.Gap || first.Reason == second.Reason {
		t.Fatalf("unexpected cold events: %+v, %+v", first, second)
	}
	cancel()
	if publish(contracts.Event{}) {
		t.Fatal("published after cancellation")
	}
}
