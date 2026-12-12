package observe_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/fastabc/fastconf"
	"github.com/fastabc/fastconf/observe"
)

func TestMultiSkipsNilInOrder(t *testing.T) {
	var got []int
	observe.Multi(nil, observe.Func(func(context.Context, fastconf.Event) { got = append(got, 1) }), nil,
		observe.Func(func(context.Context, fastconf.Event) { got = append(got, 2) })).Observe(context.Background(), fastconf.ReloadStarted{})
	if !reflect.DeepEqual(got, []int{1, 2}) {
		t.Fatal(got)
	}
}

func TestAsyncCloseDrainsAndRejectsLateEvents(t *testing.T) {
	var count int
	a := observe.Async(observe.Func(func(context.Context, fastconf.Event) { count++ }), 2)
	a.Observe(context.Background(), fastconf.ReloadStarted{})
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	a.Observe(context.Background(), fastconf.ReloadStarted{})
	if count != 1 || a.Dropped() != 1 {
		t.Fatalf("delivered=%d dropped=%d", count, a.Dropped())
	}
}

func TestJSONLinesCommitFields(t *testing.T) {
	var b bytes.Buffer
	o := observe.JSONLines(&b)
	o.Observe(context.Background(), fastconf.ReloadStarted{})
	o.Observe(context.Background(), fastconf.Committed{Prev: 2, Next: 3, Cause: fastconf.ReloadCause{
		Reason: "manual", Trigger: fastconf.TriggerManual, At: time.Unix(1, 123456789), Tenant: "tenant", Revisions: map[string]string{"remote": "rev"},
	}})
	var got map[string]any
	if err := json.Unmarshal(b.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"reason": "manual", "trigger": "manual", "at": time.Unix(1, 123456789).Format(time.RFC3339Nano), "generation": float64(3), "previous": float64(2), "tenant": "tenant", "revisions": map[string]any{"remote": "rev"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v", got)
	}
}

func TestAsync_ConcurrentCloseAccountsForEveryEvent(t *testing.T) {
	const producers, perProducer = 4, 50
	for range 20 {
		var delivered atomic.Uint64
		a := observe.Async(observe.Func(func(context.Context, fastconf.Event) { delivered.Add(1) }), 1)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for range producers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for range perProducer {
					a.Observe(context.Background(), fastconf.EventDropped{Source: "x"})
				}
			}()
		}
		close(start)
		if err := a.Close(); err != nil {
			t.Fatal(err)
		}
		wg.Wait()
		if total := delivered.Load() + a.Dropped(); total != producers*perProducer {
			t.Fatalf("delivered+dropped=%d; want %d", total, producers*perProducer)
		}
	}
}

type metricSink struct{ calls []string }

func (s *metricSink) ReloadFinished(trigger string, _ time.Duration, ok bool) {
	if ok {
		s.calls = append(s.calls, "reload-ok")
	} else {
		s.calls = append(s.calls, "reload-error")
	}
}

func (s *metricSink) StateGeneration(uint64) { s.calls = append(s.calls, "generation") }

func (s *metricSink) LayersTotal(int) { s.calls = append(s.calls, "layers") }

func (s *metricSink) ProviderError(string) { s.calls = append(s.calls, "provider") }

func (s *metricSink) EventDropped(string) { s.calls = append(s.calls, "dropped") }

func (s *metricSink) StageDuration(_, trigger string, _ time.Duration, ok bool) {
	if !ok {
		s.calls = append(s.calls, "stage-error")
	}
}

func TestMetricsEventMapping(t *testing.T) {
	sink := &metricSink{}
	o := observe.Metrics(sink)
	for _, ev := range []fastconf.Event{fastconf.ReloadStarted{}, fastconf.ReloadFinished{},
		fastconf.ReloadFinished{Err: errors.New("failed")}, fastconf.Committed{Next: 3, Layers: 2},
		fastconf.ProviderError{Provider: "remote"}, fastconf.EventDropped{Source: "queue"}, fastconf.StageFinished{Stage: "decode", Err: errors.New("failed")},
	} {
		o.Observe(context.Background(), ev)
	}
	want := []string{"reload-ok", "reload-error", "generation", "layers", "provider", "dropped", "stage-error"}
	if !reflect.DeepEqual(sink.calls, want) {
		t.Fatalf("calls=%v", sink.calls)
	}
}

func TestAsync_RecoversTargetPanicAndContinues(t *testing.T) {
	var panics atomic.Int32
	var delivered atomic.Int32
	a := observe.Async(observe.Func(func(_ context.Context, e fastconf.Event) {
		if _, ok := e.(fastconf.ReloadStarted); ok {
			panic("boom")
		}
		delivered.Add(1)
	}), 4, observe.WithPanicHandler(func(_ fastconf.Event, recovered any, stack []byte) {
		if recovered == "boom" && len(stack) > 0 {
			panics.Add(1)
		}
	}))
	a.Observe(context.Background(), fastconf.ReloadStarted{Reason: "first"})
	a.Observe(context.Background(), fastconf.EventDropped{Source: "second"})
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if panics.Load() != 1 || delivered.Load() != 1 {
		t.Fatalf("panics=%d delivered=%d, want 1 and 1", panics.Load(), delivered.Load())
	}
}

type stageDepStub struct{ want bool }

func (stageDepStub) Observe(context.Context, fastconf.Event) {}
func (s stageDepStub) RequireFullPipeline() bool             { return s.want }

func TestMultiAndAsync_PropagateStageDependentObserver(t *testing.T) {
	m := observe.Multi(observe.Metrics(nil), observe.JSONLines(nil), stageDepStub{want: true})
	sd, ok := m.(fastconf.StageDependentObserver)
	if !ok || !sd.RequireFullPipeline() {
		t.Fatalf("Multi did not propagate StageDependentObserver")
	}
	a := observe.Async(m, 2)
	defer func() { _ = a.Close() }()
	if !a.RequireFullPipeline() {
		t.Fatalf("Async did not propagate StageDependentObserver")
	}
	m.Observe(context.Background(), fastconf.Committed{Next: 1})
}

func TestAsync_ContinuesAfterPanicHandlerFails(t *testing.T) {
	var reported, delivered atomic.Int32
	a := observe.Async(observe.Func(func(_ context.Context, e fastconf.Event) {
		if _, ok := e.(fastconf.ReloadStarted); ok {
			panic("target panic")
		}
		delivered.Add(1)
	}), 2, observe.WithPanicHandler(func(_ fastconf.Event, recovered any, stack []byte) {
		if recovered == "target panic" && len(stack) > 0 {
			reported.Add(1)
		}
		panic("handler panic")
	}))
	a.Observe(context.Background(), fastconf.ReloadStarted{})
	a.Observe(context.Background(), fastconf.EventDropped{Source: "after panic"})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := a.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if reported.Load() != 1 || delivered.Load() != 1 {
		t.Fatalf("reported=%d delivered=%d", reported.Load(), delivered.Load())
	}
}

func TestMulti_IsolatesChildPanic(t *testing.T) {
	var logs bytes.Buffer
	var seen []string
	child := func(name string, fails bool) fastconf.Observer {
		return observe.Func(func(_ context.Context, e fastconf.Event) {
			if _, ok := e.(fastconf.Committed); !ok {
				return
			}
			seen = append(seen, name)
			if fails {
				panic(name)
			}
		})
	}
	_, err := fastconf.Load[map[string]any](t.Context(),
		fastconf.WithFS(fstest.MapFS{"conf.d/base/app.yaml": {Data: []byte("key: value\n")}}),
		fastconf.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))),
		fastconf.WithObserver(observe.Multi(child("first", true), nil, child("second", true), child("third", false)), child("last", false)),
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(seen, ","); got != "first,second,third,last" {
		t.Fatalf("delivery order = %s", got)
	}
	if strings.Count(logs.String(), "observer panic recovered") != 1 || !strings.Contains(logs.String(), "panic=first") {
		t.Fatalf("expected Manager to report the first panic once: %s", logs.String())
	}
}

func TestMulti_PreservesDirectPanic(t *testing.T) {
	for _, value := range []any{errors.New("first"), nil} {
		var delivered, returned bool
		var got any
		m := observe.Multi(
			observe.Func(func(context.Context, fastconf.Event) { panic(value) }),
			observe.Func(func(context.Context, fastconf.Event) { delivered = true }),
		)
		func() {
			defer func() { got = recover() }()
			m.Observe(t.Context(), fastconf.ReloadStarted{})
			returned = true
		}()
		if returned || !delivered || (value != nil && got != value) {
			t.Fatalf("panic(%v): recovered %v, delivered=%t, returned=%t", value, got, delivered, returned)
		}
	}
}
