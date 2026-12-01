package providerkit

import (
	"context"
	"errors"
	"net/http"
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

func TestHTTPClientDoesNotFollowRedirects(t *testing.T) {
	c := HTTPClient(5 * time.Second)
	if c.Timeout != 5*time.Second {
		t.Fatalf("timeout = %v; want 5s", c.Timeout)
	}
	if err := c.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect = %v; want http.ErrUseLastResponse", err)
	}
}
