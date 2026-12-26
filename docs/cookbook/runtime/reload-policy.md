# Reload failure policy & one-shot overrides

FastConf's reload semantics are **failure-safe**: any pipeline stage error preserves the previous `*State[T]`, and `Get()` keeps returning the last good value. This is the right default for long-lived workers carrying in-flight requests.

For consumers that want to observe / react to failures, the framework exposes a streaming channel. For ad-hoc operator overrides, `Reload` accepts a one-shot override layer.

## `m.Errors()` — per-failure event stream

Failures processed by the writer, including Plan failures, are also reported
as `ReloadError`. Initialization errors return from `New`/`Load`; errors before
queue admission may return directly. A request whose context ends while it is
still queued is skipped and only returns its context error; cancellation of
running work is reported. The channel closes with the Manager.
It is a work channel, not a broadcast: multiple consumers divide the events.
Subscriber panics also appear after publication and do not undo the snapshot.

```go
import "github.com/fastabc/fastconf"

mgr, err := fastconf.New[Cfg](ctx, fastconf.WithDir("conf.d"))
if err != nil {
    return err
}
defer mgr.Close()

go func() {
    for re := range mgr.Errors() {
        slog.Error("reload failed", "reason", re.Reason, "err", re.Err)
    }
}()
```

`ReloadError` fields:

```go
type ReloadError struct {
    Err     error         // pipeline, cancellation, or subscriber error; inspect with errors.Is
    Reason  string        // "manual" / "override" / "plan" / "provider:vault" / "fs:WRITE:..." / ...
    Trigger ReloadTrigger // bounded: initial, manual, file, provider, notify, resync, rollback, plan
    At      time.Time     // wall-clock when the reload attempt completed
}
```

Capacity is 16 with **oldest-error eviction** — if the consumer cannot keep up, the oldest pending error is dropped. The reload loop is never blocked by a slow consumer. Failure-safe state preservation is unaffected by drops.

### Consumer pattern: "abort after N consecutive failures"

Use one synchronous observer to count failures and reset on every successful
pipeline attempt, including unchanged configurations. `Errors()` alone cannot
report success, and `Subscribe` only runs after a commit.

```go
import "github.com/fastabc/fastconf/observe"

appCtx, stop := context.WithCancel(context.Background())
defer stop()
consecutive := 0
mgr, err := fastconf.New[Cfg](appCtx,
    fastconf.WithDir("conf.d"),
    fastconf.WithObserver(observe.Func(func(_ context.Context, e fastconf.Event) {
        result, ok := e.(fastconf.ReloadFinished)
        if !ok {
            return
        }
        if result.Err == nil {
            consecutive = 0
            return
        }
        consecutive++
        if consecutive >= 3 {
            slog.Error("3 consecutive reload failures", "last_err", result.Err)
            stop() // signal the owner; do not call mgr.Close inside the callback
        }
    })),
)
if err != nil {
    log.Fatal(err)
}
defer mgr.Close()
<-appCtx.Done()
```

Keep this observer local to one manager. Reload events run serially, so the
counter needs no lock. The owner closes the manager after receiving the stop
signal; canceling the initialization context alone does not stop its workers.

## `Reload(ctx, WithOverride(map))` — one-shot override

For "I just want to test this one override" without writing a file or wiring a provider:

```go
err := mgr.Reload(ctx,
    fastconf.WithOverride(map[string]any{
        "server": map[string]any{"addr": ":9090"},
    }),
)
```

Behaviour:

- Full reload pipeline runs with an extra in-memory layer at priority 9000, above all providers.
- The layer is **one-shot** — the next reload, including a watcher-triggered
  reload, reads the natural source set without that layer.
- Values must be JSON-serializable. `Reload` **deep-copies** the map when applying the option; do not mutate it concurrently with the call. The original can be reused after `Reload` returns.
- Useful for integration tests and application-level operator overrides without editing source files.

Additional `ReloadOption` values:

- `fastconf.WithReason(s string)` — overrides the default `"manual"` reason tag used by causes, audit, logs and reload events; the built-in Prometheus
  reload counter has no reason label.
- `fastconf.WithAfterReload(fn func())` — calls `fn` on the writer goroutine after
  this reload succeeds, including when the result equals the published state,
  and before the writer runs any other request. It is not called on failure.
  `fn` must return quickly and must not call the manager. A panic in `fn` is
  returned as the reload error although the state is already published.
  [`source.Push`](../sources/push.md) uses it to commit pushed documents
  without racing file events.

## Why no `mgr.Set(key, value)`?

A partial-mutation API would break:

- hash dedupe (the canonical hash is over the full `*T`),
- provenance (each leaf carries the layer that wrote it),
- subscriber fan-out (every reload must be atomic),
- audit (one cause per state change).

`WithOverride` is the sanctioned shape for "apply just this much change" — it produces a real reload with a real audit entry and is omitted from the next reload. It has no timer-based expiry.
