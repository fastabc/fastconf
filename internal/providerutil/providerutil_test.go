package providerutil

import (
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
