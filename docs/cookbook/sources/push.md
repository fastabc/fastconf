# Control-plane push

`source.Push` holds a document that an external control plane delivers in
memory, for example a signed snapshot from a service mesh configuration
stream. `Apply` validates each candidate with a synchronous reload and keeps it
only when the reload succeeds. Acknowledge a `nil` result and reject a
validation failure. Cancellation during reload can leave the outcome unknown.

Use [`source.NewBytes`](layers.md) for a fixed in-memory document and a
[custom provider](custom-provider.md) when FastConf should pull the document
itself.

## Wiring

```go
import (
    fastconf "github.com/fastabc/fastconf"
    "github.com/fastabc/fastconf/providers/env"
    "github.com/fastabc/fastconf/providers/source"
)

// lastGood is the cached document, or nil for an empty layer.
push := source.NewPush("control-plane", "application/json", lastGood)

mgr, err := fastconf.New[Config](ctx,
    fastconf.WithDir("/etc/myapp"),            // local base files
    fastconf.WithProvider(push, env.New("MYAPP_")), // push priority 30, env 50
)
if err != nil {
    return err
}
defer mgr.Close()

// apply validates and activates one delivery.
apply := func(ctx context.Context, contentType string, payload []byte, revision string) error {
    return push.Apply(ctx, contentType, payload, revision,
        func(ctx context.Context, onCommit func()) error {
            return mgr.Reload(ctx,
                fastconf.WithReason("push:"+revision),
                fastconf.WithOnCommit(onCommit),
            )
        })
}
```

The default priority is `contracts.PriorityKV`: pushed values override files
and static documents, while environment variables and CLI flags still win.
Change it with `WithPriority`. Documents larger than `WithMaxBodyBytes`
(4 MiB by default) fail with `contracts.ErrTooLarge` before any reload runs.
An empty revision is replaced by a content hash. When the manager publishes a
new snapshot, `State.Cause().Revisions` records the revision for each unique
provider name. An equal result can commit a new document without changing the
snapshot. Read `push.Load(ctx)` with a fresh context for the committed revision.

## Commit semantics

`Apply` passes `reload` a context that makes `Push.Load` return the candidate.
Other reloads, such as file events, provider watches or `Reload` calls without
that context, keep reading the last committed document, so they never publish
an unvalidated candidate.

`WithOnCommit` runs the commit callback on the manager's writer goroutine after
the reload succeeds and before the writer handles the next request. Without it,
a file event queued between the publish and the commit could reload the old
document and silently revert the change. `Apply` returns a wiring error if
`reload` reports success without loading the candidate or calling `onCommit`.
Omitting the callback can leave the manager showing the new value until the
next reload. Multiple callbacks run in option order, even if one panics.

| Outcome | Published state | Committed document | `Apply` result |
|---|---|---|---|
| Pipeline succeeds | New state, or unchanged if equal | Candidate | `nil` |
| Decode or provider failure | Unchanged | Unchanged | Error matching `fastconf.ErrProvider` |
| Validator or field constraint failure | Unchanged | Unchanged | Error matching `fastconf.ErrInvalid` |
| Canceled while waiting for another delivery | Unchanged by this call | Unchanged by this call | Context error |
| `ctx` ends during the reload | Unknown | Unknown | Context error |
| Another commit callback panics | Successful reload stands | Candidate | Error matching `fastconf.ErrPanic` |

When `ctx` ends while the reload runs, the writer may still finish and commit
the candidate. Reconcile with the control plane or resend the delivery.
An older snapshot revision alone cannot prove that the writer rejected it.

Concurrent `Apply` calls on one `Push` are serialized. Do not call `Apply` from
subscribers, observers or `WithOnCommit` callbacks: they run on the writer
goroutine and the nested reload would deadlock.

## FastMesh AppConfig

A FastMesh `appconfig/client.Subscriber` handler persists Last-Known-Good and
ACKs the controller when it returns `nil`, and NACKs while keeping the previous
configuration when it returns an error. The `apply` function above has the
same contract:

```go
import appconfigclient "github.com/fastabc/fastmesh/features/appconfig/client"

sub, err := appconfigclient.NewSubscriber(appconfigclient.SubscriberConfig{
    Namespace:            "gateway",
    Identity:             identity,
    AllowedControllerIDs: controllers,
    StateDir:             "/var/lib/myapp",
    Handler: func(ctx context.Context, u appconfigclient.Update) error {
        return apply(ctx, u.ContentType, u.Payload, u.Revision)
    },
})
```

FastConf does not import FastMesh; the glue lives in the application. Updates
restored from the subscriber's cache (`Update.FromCache`) go through the same
handler.
