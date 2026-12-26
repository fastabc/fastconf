# Control-plane push

`source.Push` holds a document that an external control plane delivers in
memory, for example a signed snapshot from a service mesh configuration
stream. A successful `Push.Apply` means the manager accepted the candidate and
Push kept it in memory. A host that needs to switch listeners before accepting
a delivery must also register an applier. Durable storage and the control-plane
acknowledgement belong to the subscriber.

`source.Push` was introduced in v1.10.0. This guide targets **v1.11.0**.
Its examples use `WithAfterReload`, `WithoutDirDiscovery`
and `WithApplier`. See the [v1.11.0 migration guide](../migration-v1.md#upgrading-from-v1100-to-v1110)
when updating an existing push handler.

Use [`source.NewBytes`](layers.md) for a fixed in-memory document and a
[custom provider](custom-provider.md) when FastConf should pull the document
itself.

## Wiring

This application fragment uses a verified, authorized bootstrap document, a
typed `Config` and a host-owned `engine`. Do not pass bytes read from an
unverified LKG file. Without a trusted starting generation, keep the data
listener unready until the subscriber verifies its first update or restore.
The host may create the manager at that point, or start with an explicit,
validated, non-serving configuration. An empty initial layer is not readiness. See
[`ExampleWithApplier_push`](../../../example_api_test.go) for a runnable
rejection and retry example.

```go
import (
    "context"

    fastconf "github.com/fastabc/fastconf"
    "github.com/fastabc/fastconf/providers/source"
)

push := source.NewPush("control-plane", "application/json", trustedBootstrap)

mgr, err := fastconf.New[Config](ctx,
    fastconf.WithoutDirDiscovery(), // no host file layers in the managed policy
    fastconf.WithProvider(push),
    fastconf.WithUnknownFields(fastconf.UnknownError),
    fastconf.WithApplier(func(ctx context.Context, prev, next *Config, meta fastconf.ApplyInfo) error {
        return engine.ApplyTrafficSpec(ctx, next, meta.Revisions["control-plane"])
    }),
)
if err != nil {
    return err
}
defer mgr.Close()

// Forward both the candidate context and the writer's commit callback.
apply := func(ctx context.Context, contentType string, payload []byte, revision string) error {
    return push.Apply(ctx, contentType, payload, revision,
        func(ctx context.Context, commitCandidate func()) error {
            return mgr.Reload(ctx,
                fastconf.WithReason("push:"+revision),
                fastconf.WithAfterReload(commitCandidate),
            )
        })
}
```

Keep identity, management endpoints and other bootstrap settings separate.
Do not register env/CLI overrides on a manager whose policy belongs exclusively
to the control plane. For hosts intentionally using layered overrides, the default priority is `contracts.PriorityKV`: pushed values override files
and static documents, while environment variables and CLI flags still win.
Change it with `WithPriority`. Documents larger than `WithMaxBodyBytes`
(4 MiB by default) fail with `contracts.ErrTooLarge` before any reload runs.
An empty revision is replaced by a content hash. When the manager publishes a
new snapshot, `State.Cause().Revisions` records the revision for each unique
provider name. An equal result can commit a new document without changing the
snapshot. Read `push.Load(ctx)` with a fresh context for the committed revision.
The initial document has a local content hash, not an authenticated remote
revision. Track the source's issued revision and durable checkpoint separately
from `ApplyInfo.Generation`, which is a process-local publication counter.

## What the manager commits

The manager first decodes the merged configuration and runs validation and
policy checks. Keep validators free of activation work because `Plan` runs
them too. After hashing, `WithApplier` runs synchronously before publication.
It sees read-only values and a private map of candidate revisions. Startup
passes a nil `prev`. Rollback passes the current and retained values, without
repairing the Push document. `Plan`, `Load` and `LoadFile` skip activation.

In the host, prepare all resources, release them on error, then switch traffic
and return nil. FastConf cannot revert an external switch. A second `WithApplier` is rejected
at construction; coordinate related resources in the single callback. Bound preparation
with a timeout derived from the supplied context. A slow callback holds up the
writer and shutdown. After activation, return nil even if cancellation raced
with the switch so the writer can finish the commit.

Equal typed values normally skip activation, even when the revision changes.
`WithApplyOnEqual()` lets an engine inspect or reject every evaluated revision,
including unchanged file reloads. If the value and resolved-secret paths both
match, `meta.Generation` remains current and the snapshot stays in place.
Value subscribers run after publication and cannot veto it.

`Apply` passes `reload` a context that makes `Push.Load` return the candidate.
Other reloads, such as file events, provider watches or `Reload` calls without
that context, keep reading the last committed document, so they never publish
an unvalidated candidate.

`WithAfterReload` runs the commit callback on the manager's writer goroutine after
the reload succeeds and before the writer handles the next request. Without it,
a file event queued between the publish and the commit could reload the old
document and silently revert the change. `Apply` returns a wiring error if
`reload` reports success without loading the candidate or calling `commitCandidate`.
Omitting the callback can leave the manager showing the new value until the
next reload. Multiple callbacks run in option order, even if one panics.

| Outcome | Published state | Committed document | `Apply` result |
|---|---|---|---|
| Evaluation and any required activation succeed | New state, or unchanged if equal | Candidate | `nil` |
| Push cannot parse the document | Unchanged | Unchanged | `fastconf.ErrProvider` |
| Typed decoding or unknown-field rejection | Unchanged | Unchanged | `fastconf.ErrDecode` |
| Validator, policy or field constraint failure | Unchanged | Unchanged | `fastconf.ErrInvalid` |
| Applier rejects or panics | Unchanged | Unchanged | `fastconf.ErrApply` and the cause or `fastconf.ErrPanic` |
| Canceled while waiting for another delivery | Unchanged by this call | Unchanged by this call | Context error |
| `ctx` ends during the reload | Unknown | Unknown | Context error |
| Another commit callback panics | Successful reload stands | Candidate | Error matching `fastconf.ErrPanic` |

When `ctx` ends during activation, the caller can return before the writer.
Treat the outcome as unknown. After the writer finishes, check the active
engine, the committed revision from `push.Load` with a fresh context and the
subscriber's checkpoint. Reconcile or redeliver idempotently. If shutdown interrupts the wait, `ErrClosed` can likewise precede the
writer's final result. Neither an interrupted wait nor an older snapshot
revision proves rejection. Do not acknowledge persistence or retry a
non-idempotent switch based only on the return from an interrupted wait.

Concurrent `Apply` calls on one `Push` are serialized. Do not call `Apply` from
appliers, subscribers, observers or `WithAfterReload` callbacks. They run on the writer
goroutine and the nested reload would deadlock.

## FastMesh AppConfig

Wire the `apply` function above into the host's FastMesh subscriber. The
application provides the node identity and allowed server IDs. FastConf has no
FastMesh dependency.

```go
import appconfigclient "github.com/fastabc/fastmesh/features/appconfig/client"

sub, err := appconfigclient.NewSubscriber(appconfigclient.SubscriberConfig{
    Namespace:        "gateway",
    Identity:         identity,
    AllowedServerIDs: controllers,
    StateDir:         "/var/lib/myapp",
    Handler: func(ctx context.Context, u appconfigclient.Update) error {
        return apply(ctx, u.ContentType, u.Payload, u.Revision)
    },
})
if err != nil {
    return err
}
// Register sub.NodeOption() when constructing the FastMesh node.
```

For a new verified revision, the three steps have different failure modes.

1. **Evaluate the candidate.** With `StateDir` enabled, FastMesh first stages
   a pending journal. The handler passes the update to FastConf. A decoding or
   validation failure rejects the delivery before the engine runs.
2. **Activate and publish.** The host applier prepares and switches resources.
   A bind failure that leaves the old engine running returns an error through
   `Push.Apply` and the handler, allowing an ADS NACK. Success lets FastConf
   publish and commit the Push document before the handler returns nil.
3. **Persist and acknowledge.** FastMesh updates `Subscriber.Current()`, commits
   the Last-Known-Good (LKG) checkpoint when configured, then returns success
   for the ADS ACK. If that checkpoint commit fails, `Subscriber.Apply` returns
   `appconfigclient.ErrPersistAfterActivate` wrapped with its cause. The new
   revision is already active. Redelivering it retries persistence without
   running the handler again. With no `StateDir`, there is no durable checkpoint.

Restores use the same handler with `Update.FromCache`. An ambiguous handler
timeout also needs reconciliation. FastMesh can treat the handler error as a
rejection while the FastConf writer is still completing the switch.
