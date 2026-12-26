# FastConf Runtime Contract

This document describes the runtime behavior of the current checkout. For a
released version, read this file at the corresponding tag. See the
[v1.11.0 release notes](../../CHANGELOG.md#v1110) and the
[migration guide](../cookbook/migration-v1.md#upgrading-from-v1100-to-v1110)
for the two removed APIs and their replacements.
The root module requires Go 1.25; independent modules declare their own
minimum versions. See [architecture.md](../architecture.md) for package
ownership and [RELEASING.md](../../RELEASING.md) for release checks.

## Reads and writes

`Manager[T]` publishes immutable `State[T]` values through an atomic pointer.
`Get()` is a lock-free, zero-allocation read. Callers must treat its `*T`
(and values reachable through it) as read-only.

With file watching enabled, `New(ctx, opts...)` starts the file watcher before
the first synchronous load. After that load succeeds, it starts the reload loop,
provider watchers and configured notifiers. Its context bounds initialization;
background work retains context values and runs until `Close` or `Shutdown`.
`Load` shares option resolution, typed-hook setup and the initial pipeline
with `New`, without running appliers or starting background workers.
For either entry point, `WithoutDirDiscovery()` disables directory/profile discovery,
metadata reads and implicit directory watches. Explicit sources and generators remain
ordered as usual. Programmatic `WithMergeKeys` rules still apply to those layers
and to reload overrides. A configuration with no inputs returns `ErrNoSources`.

The `LoadFile[T](path, opts...)` convenience entry reads one required regular
file (up to 4 MiB), skips directory/profile discovery, rejects unknown fields
by default and returns a caller-owned `*T`. It uses the extension's input codec
and the JSON struct bridge by default, with optional `Option` overrides (such as
`WithDecodeFormat(YAML)`, `WithValidator` or `WithTypedHook`). It starts no
workers and needs no Close. Use `Load` for full diagnostics, or `New` for live
snapshots. A missing, non-regular or unreadable file wraps
`ErrProvider` (an oversized file also `ErrTooLarge`); an unknown extension, a
syntax error, a value that does not decode into `T` and an unknown key wrap
`ErrDecode`, as syntax errors do in directory discovery.

All later reloads, plans and rollbacks run on one writer goroutine. A caller's
context controls its queued and in-flight work; manager shutdown also cancels
that work. Stages check cancellation at their boundaries. User functions that
do not accept or honor a context must return before the writer can finish.
`Shutdown(ctx)` can time out while the shared close task continues; `Close`
waits for completion.

`Reload(ctx, WithAfterReload(fn))` calls `fn` on the writer after the reload
succeeds, including when the result equals the published state, and before
the writer starts another request. A failed reload, or one that never started,
does not call it. If `ctx` ends while the request runs, `Reload` can return the
context error while the writer still completes and calls `fn`. Non-nil
callbacks run in option order. If a callback panics, the writer runs the
remaining callbacks and reports `ErrPanic`. Publication stands.

The writer queue holds 16 requests. Manual operations and coalesced file
reloads wait for queue space or cancellation. Provider watchers drop a new
trigger when the queue is full and emit `EventDropped`, retaining one pending
`provider:resync` refresh outside that queue. The same writer reloads current
sources, with at most one compensating refresh between ordinary requests.
Overflow during that refresh leaves another token, so stable valid sources
converge once the writer can make progress. This requires successful Load and
validation, terminating callbacks, and a running, unpaused Manager. A failed
refresh reports through Errors and preserves the old snapshot; it does not
retry forever. New events or an explicit Reload can recover. Pause discards
a pending token; Resume requires explicit Reload for changes made while paused.
This is separate from oldest-error eviction in `Errors()`.

## Layer order

| Source, lowest precedence first | Ordering within the source class |
|---|---|
| `base/*` | 1000–1999, filename order |
| `overlays/<profile>/*` | 2000–2999, selected directory and filename order |
| `WithAxes` | 3000–6999, relative axis priority then filename order |
| Generators | `RawLayer.Priority`; reported as 7000 + priority |
| Providers | `ProviderInfo.Priority`; reported as 8000 + priority |
| `WithOverride` | Always last; reported as 9000, one reload only |

Files < generators < providers < overrides is a fixed class order. Generator
and provider priorities only order layers within their own class; arbitrary
negative or large priorities cannot cross that boundary. `SourceRef.Priority`
is diagnostic metadata, not a global sort key. Declaration order breaks ties.

File discovery limits each base directory to
1,000 files and each profile or axis directory to 100 files. At most 10 matched
profile directories and 40 declared axes fit in the file bands. Axis priorities
are relative ranks: higher values win, with declaration order breaking ties.
The scanner assigns each axis a separate priority window and rejects overflow.
Matching profile directories merge in lexical directory order, regardless of
`Profile.Names` order. Files are read directly from each selected directory;
nested directories and names beginning with `.` or `_` are skipped.
See [files, profiles and patches](../cookbook/sources/layers.md) for selection examples.
Root `_meta.yaml` settings live under `spec`; per-overlay `_meta.yaml` uses a
top-level `match` expression. See the [reload pipeline](#reload-pipeline).

The two metadata locations have different shapes. For example, root
`conf.d/_meta.yaml` can contain:

```yaml
spec:
  defaultProfile: prod
  strict: true
  mergeKeys:
    listeners: name
```

The corresponding `conf.d/overlays/prod/_meta.yaml` can contain:

```yaml
match: prod & !dev
```

Root `apiVersion` and `kind` are reserved fields; the current loader does not
validate them or reject unknown metadata fields. `spec.strict: true` enables
strict merging just like `WithStrictMerge()`. Explicit merge keys from
`WithMergeKeys` override metadata entries for the same path. A zero `Profile`
still consults the environment and metadata defaults; use `WithBaseOnly()` to
force base-only loading. See `Profile` for the selection order.

`contracts.Provider` defines `Name` and `Load(ctx) (Snapshot, error)`.
Providers can also implement `contracts.Watcher` with `Watch(ctx, from)` for
native notifications; load-only providers need no Watch method or watch goroutine.
`Snapshot` carries a map, revision and stale flag. Optional `Describe()` supplies
priority and file-watch paths, including for providers without Watcher. A watcher that cannot
resume a non-empty revision marks its first event with `Gap`. The first Watch
call receives an empty revision; reconnects receive the last non-empty
`Event.Revision` from the same watcher registration, regardless of whether
another provider has the same display name. `Snapshot.Revision` is used for
source/commit diagnostics. `Cause().Revisions` includes only unambiguous names;
inspect `Sources()` for the per-layer revisions, including same-name sources.
A Watch error, or a channel that closes before the manager cancels it, emits
`ProviderError` and resubscribes with 250ms–30s exponential backoff and jitter.
The backoff resets only after a subscription stays open for 30 seconds, so a
Watch that returns short-lived channels cannot reconnect in a tight loop.

## Discovery limits

Added in v1.3.0: each discovered file, including root and overlay
`_meta.yaml`, is limited to 4 MiB (exactly 4 MiB is accepted). Discovery follows
symlinks and reads only regular files, preserving Kubernetes ConfigMap volumes.
Non-regular layer entries are skipped unless strict mode is enabled; metadata
that exists but is not regular always fails. Missing metadata remains optional.

Read, file-type, extension and other discovery failures wrap `ErrDecode` and
`ErrFastConf`. Oversized files instead preserve `ErrTooLarge` and `ErrFastConf`
without being reclassified as `ErrDecode`. Any failure preserves the live snapshot.

## Configuration and ownership

Configure providers before registering them with `WithProvider`. Fluent methods
such as `WithPriority`, `WithCoerce` and `At` mutate and return the same provider.
Do not call them concurrently with loading or watching. `Describe` is read once
at registration; changing a provider's priority afterward does not reorder it.
Ownership is constructor-specific. `source.NewBytes` copies its bytes.
`source.NewPush` copies its initial bytes and every `Apply` payload. `Load`
returns the candidate only for the context that `Apply` passes to its reload
function, and the last committed document for every other context. A decoder
receives its own copy. Concurrent deliveries wait for admission until the
previous call returns or their context ends. A successful reload must load
the candidate and invoke its commit callback for `Apply` to acknowledge it.
`cliflag.New` deep-clones its JSON-shaped configuration tree at construction
and returns a new clone in each `Load` snapshot. Changing the original tree
after construction, or changing one returned snapshot, does not affect later
loads. This promise does not extend to arbitrary mutable Go values such as
pointers stored inside a tree.

| Option behavior | Examples |
|---|---|
| Last call replaces the setting | `WithDir`, `WithProfile`, `WithDecodeFormat` |
| Calls accumulate in order | `WithProvider`, `WithGenerator`, `WithTransform`, `WithValidator` |
| At most one owner; a duplicate fails construction | `WithApplier` |
| Entries merge by key; the last value wins | `WithMergeKeys` |

Nil `Option` values passed to `New` or `Load` are ignored. List-taking options
(`WithProvider`, `WithGenerator`, `WithTypedHook`, `WithTransform`,
`WithValidator`, `WithPolicy`, `WithSecretResolver`, `WithObserver`) as well as
`WithLogger`, `WithTracer` and `WithApplier` reject nil entries at construction.

## Decoding

| Stage | API | Meaning |
|---|---|---|
| Source bytes to configuration tree | `contracts.Decoder` | Decode documents; YAML, JSON, TOML and INI are built in |
| Tree values to target field types | `codec.TypedHook` / `WithTypedHook` | Convert values such as duration strings before struct decoding |
| Tree to application struct | `WithDecodeFormat(JSON/YAML)` | Select the JSON (default) or YAML bridge and its struct-tag rules |

File discovery failures use the error mapping in [Discovery limits](#discovery-limits).

Source format and target decoding are independent: a TOML document can use the
default JSON bridge. `WithDecodeFormat(YAML)` honors YAML tags when loading and
hashing `T`. Diagnostic views (`Map`, `Dump`, `Diff`, including Plan and commit
diffs) still use JSON field names and omit `json:"-"` fields. A YAML-only field
change can therefore publish a new snapshot with an empty diagnostic diff.
Compare Hash as well as Diff: differing hashes with an empty diff mean content
changed outside the visible JSON view. Show that fact without exposing hidden
values. Prefer matching JSON/YAML names; use fc:"secret" for masked diagnostics.
The YAML bridge decodes with `go.yaml.in/yaml/v3` and calls only node hooks that
take its `*yaml.Node`. A reachable `UnmarshalYAML(*Node)` built on another YAML
library, such as `gopkg.in/yaml.v3`, fails construction with an error naming
the field, because the bridge would otherwise skip it silently.
Map trees are also public through
provider snapshots, transforms and `State.Map`; they are not solely internal.

INI input: default-section keys map to the root,
other sections to child maps, and leaf values remain strings until typed hooks.
Strict merging checks raw types before those hooks, so an INI string cannot
override a YAML number in strict mode. List coercion and named primitive
conversion do not relax those checks. See the [INI recipe](../cookbook/sources/ini.md)
for syntax and compatibility details; INI is not a dump or struct-tag format.

## Reload pipeline

```text
assemble → merge → transform → secret → defaults → typed-hooks → decode
         → field-meta → validate → policy → hash → optional apply → publish
```

File watches are registered before the initial read. Discovery registers dynamic
directories before reading them, including inactive overlay directories whose
matching metadata can change. Failed construction closes the temporary watcher;
the reload writer starts only after a successful initial pipeline. Plan discovers
its hypothetical inputs without adding watches.

Assembly discovers files, invokes generators and loads providers. Its file decoding
is deferred until after the eligible unchanged-input shortcut; source parsing
errors still report as assembly failures. Merge
applies deep/strategic merge and RFC 6902 patches in layer order. Transforms
include optional schema migration functions. Provenance records layer writes,
resolved secret leaves and absent-key `default` tags. It is not a complete trace
of arbitrary transform or hook mutations. Secret resolution precedes the
`defaults` stage, which injects literal `default:"…"` values only for absent keys;
then typed hooks convert inputs before decode. After decode, `Defaulter` supplies
computed defaults and may replace zero values; `default` preserves explicit false,
0, empty strings and nulls. `fc:"default=…"` was removed in v1.7.0: a field that
still declares it, including inside a collection element, fails construction.
Field metadata, validators and
policies run before publication; see [field semantics](../cookbook/processing/field-meta.md).
UnknownWarn uses the configured logger, whose default discards output. Production
struct examples select UnknownError; permissive callers must supply WithLogger.

`transform.Env` and `transform.Interpolate` limit cumulative positive substitution
growth to 16 MiB per invocation, including intermediate reference expansions.
`transform.InterpolateWithLimit` accepts a byte budget (zero selects the default;
negative limits fail). Exceeding the budget leaves the input tree unchanged and
fails the transform stage. See [interpolation](../cookbook/processing/interpolation.md).

Resolver-sensitive path changes publish a new immutable snapshot even when the
typed hash is unchanged. Such commits refresh source/provenance metadata, advance
generation/history and emit Committed with an empty value diff. Value subscribers
are skipped, including custom equality functions. Existing snapshots keep their
original redaction rules; rollback restores the retained snapshot's rules. If both
the value and sensitive paths match, the previous snapshot and metadata remain:
`Sources()`, `Explain()` and `Cause()` (including `At` and provider `Revisions`)
still describe the last published reload, even when a provider revision has
since advanced. Use `ReloadFinished` or provider events to see that later reload.

Any pipeline failure preserves the current snapshot and generation. Later
reload and plan failures also go to `Errors()` (capacity 16, oldest error
dropped on overflow); initialization failures are returned by `New`/`Load`.
Context cancellation remains recognizable with `errors.Is`. The main
pipeline error categories are available in the root API reference; history has
additional `ErrHistoryDisabled` and `ErrUnknownGeneration` errors.
A panic in user code on the writer (transforms, secret resolvers, typed hooks,
`Defaults()`, validators, policies, providers, generators, Plan and rollback work)
fails that operation with `ErrPanic`. The error names the stage and panic value;
the stack is logged at Error level. The snapshot and generation are kept, the
failure reaches `Errors()`, and the writer goes on serving requests. The
initial pipeline and default-tag validation also return `ErrPanic` through
`New`, `Load` and `LoadFile`. `LoadFile` also recovers from a file decoder
panic. A panicking observer is logged and skipped; it does not fail the
reload or prevent later observers from receiving the event. A panic in an
application logger or tracer is isolated from the operation: it can lose that
telemetry, but it is not a reload failure, does not reach `Errors()` as a
rejected reload, and does not prevent dispatching subscriptions after commit.
Subscriber panics also reach `Errors()` with reason `subscriber-panic`, after
publication; they do not roll back the already-published snapshot. Failures
before an operation enters the writer (such as a closed manager) may return
directly without a channel event. So do requests whose context ends, or whose
manager closes, while they are still queued: the writer skips them without
publishing. Cancellation that reaches running work is still reported.

Commit hashes the final typed value encoded in the selected decode format.
Both encoders sort map keys. Custom `MarshalJSON` / `MarshalYAML` implementations
must produce deterministic output and include every relevant configuration
field; returning a YAML node preserves its supplied order. Marshaling errors
abort publication and preserve the previous snapshot.
Equal hashes and resolved-secret paths do not publish; equal-value security
metadata commits do not notify subscribers. File-only inputs may skip the pipeline under the constraints in
[Performance Notes](perf.md). A published change increments generation, stores
the previous snapshot in enabled history, then emits `Committed` and calls
subscribers. `Subscribe` compares extracted values before invoking a callback. Subscriber
and reload/commit observer callbacks run on the writer. They must not wait on
that manager's `Reload`, `Plan`, rollback, `Close` or `Shutdown`; hand those
operations to the owner or another goroutine.

`Plan` runs the pipeline without activation or publication and collects validator and policy
findings, preserving policy severity. `History().Rollback(ctx, target)` republishes a
retained snapshot as a new generation without rerunning validation. Membership
is checked on the writer immediately before publication; a target evicted while
queued returns `ErrUnknownGeneration` without modifying state. The context
bounds the wait for the writer; a context that ends while the request is queued
skips the rollback and returns the context error. Publication is not
interruptible once it starts.
Plan can return nil error with failing validator reports or error-severity policy
findings; call `PlanResult.Err()` to aggregate rejections, and inspect the reports
for details. Warning-only findings do not reject a preview.
Reload loads sources again, so a preview does not reserve its exact candidate.
Plan still invokes providers, generators and other pipeline hooks, whose external effects
are not rolled back. A proposed state retains the current generation and carries
a cause with reason `plan`, preview time, provider revisions and tenant; it does
not reserve a future generation. Plan accepts PlanOption
values, not ReloadOption values such as `WithOverride`.

### Pre-publication activation

`WithApplier[T]` runs synchronously after validation, policy and hashing. In
`New`, the initial call has a nil `prev` and generation 1. The writer runs
later calls for value-changing reloads (including background refreshes) and
every retained rollback target. Rollback uses the target's provider revisions
and skips revalidation. `Load`, `LoadFile` and `Plan` never call appliers.
Both typed pointers and everything reachable through them are read-only.
The single activation owner receives a private copy of the unambiguous revision map.

By default equal typed hashes skip activation, including commits that only
change resolved-secret paths. `WithApplyOnEqual()` runs the applier on every
successful evaluation, even with identical files. It preserves the publication
rules above. `ApplyInfo.Generation` is the generation that will be active
on success, so it remains current when no snapshot will be published.
Candidate revisions can still differ from the live snapshot's revisions.

If the applier rejects a candidate, its error matches `ErrApply` and the
original cause, or `ErrPanic` for a panic. Failure preserves the snapshot,
generation, history and accepted input fingerprint. No `Committed`, subscription
or `WithAfterReload` callback follows. The `fastconf.apply` span, `StageFinished`
and `ReloadFinished` report the error. Rollbacks that reach activation also
emit `ReloadStarted` and `ReloadFinished` with `TriggerRollback`.

FastConf cannot undo external effects or atomically coordinate disks and external services.
Prepare related resources together, then switch them under a single activation owner. Bound preparation with the supplied
context, clean up on failure and return nil after switching. A successful
activation completes publication even if the caller has stopped waiting.
Never wait on this manager or invoke `Push.Apply` from the writer. See the
[push guide](../cookbook/sources/push.md) for reconciliation after cancellation.

## Watchers and observation

`WithWatch` enables parent-directory file watching, including Kubernetes
symlink swaps. Supplying a non-nil `WithFS` disables the native OS file watcher,
including explicit watch paths and provider-described files. It does not disable
provider-owned watch channels, notification consumers, resync, or explicit reloads.
To watch only explicitly registered files, combine `WithoutDirDiscovery()` with
`WithWatch` and provider watch paths, using the real filesystem. On kqueue
platforms, known projected-volume directories also
reconcile the `..data` link target to recover from coalesced filesystem events.
The default `ProfileK8s` coalesces per directory with a 30 ms
quiet window, 250 ms maximum lag and 5 ms swap hint. Provider watchers run
independently of the file-watch switch. `Pause` suppresses watcher-triggered
reloads; explicit `Reload`, `Plan` and rollback remain available. Pause does not
cancel queued or in-flight work and is not an approval or rollback barrier.

Observers receive reload, stage, provider, drop and commit events. Reload
and commit callbacks are synchronous; provider notifications may be concurrent.
`WithObserverTimeout` cancels each callback context after 2 seconds by default;
it cannot interrupt a callback that ignores cancellation. `observe.Async`
provides a bounded queue with a dropped-event count. A panic in its target
does not stop delivery; `observe.WithPanicHandler` can report it, and a panic
in that handler is also contained. Shutdown is bounded by the caller context
in `Shutdown(ctx)`; `Close()` waits without a deadline.
Closing a manager does not close separately created observers. Async targets
receive an observer-scoped cancellable context (canceled when `Shutdown(ctx)`
times out), so the owner should still supply per-call I/O deadlines; the manager
callback timeout does not bound async delivery.
Tracing exposes the reload, assemble, pipeline-stage and commit spans.

Manager-owned `contracts.Notifier` workers synchronously enqueue reload requests;
paused managers return `ErrPaused` to notifier refreshes so consumers must retain
or negatively acknowledge the event rather than ACK an unapplied update. Early return and panic produce ProviderError
and restart with 250ms–30s backoff. WithResync adds periodic jittered reconciliation.
Both belong to the manager lifetime and are ignored by Load.

## Diagnostic views

`State.Map`, `Dump`, `Diff`, `RawPath`, `Explain` and plan/observer diffs mask
`fc:"secret"` fields, `WithSecretPaths` matches and resolver-produced values. A provenance container
with secret descendants is masked as a whole, including historical values
absent from the final snapshot. Secret changes are detected before masking.
`Unredacted().Map/Dump/RawPath` are the explicit plaintext views. `Value` and `Get`
also expose the typed plaintext configuration for business code.

Returned diagnostic containers, source slices and cause revision maps are
copies. JSON struct tags govern snapshot view names. The first diagnostic
view caches a JSON tree for that snapshot; history can retain these trees.

The sidecar masks `/config` and `/dump` by default. Plaintext needs both
`?unredacted=true` and `X-Unredacted-Token` matching `-unredacted-token`.

### Reload triggers

`ReloadCause.Reason` and `ReloadError.Reason` are free-form: file reasons embed
paths, provider reasons embed event text, and `WithReason` sets any value.
`ReloadCause.Trigger` and `ReloadError.Trigger` classify the same operation into
a bounded `ReloadTrigger`: `initial` (New, Load), `manual` (Reload, including
overrides and custom reasons), `file`, `provider` (including the compensating
`provider:resync`), `notify`, `resync`, `rollback` and `plan`. Use the trigger
for metric labels and audit grouping; later minor releases may add values.
`ReloadStarted`, `ReloadFinished` and `StageFinished` carry the same `Trigger`,
so failed reloads and Plan stages (`plan`) can be grouped without parsing reasons.
Subscriber panics are reported under the trigger of the commit they observed.
The sidecar exposes it as `/version.trigger` and in SSE causes.

### Event timestamps

`ReloadCause.At`, `ReloadError.At`, and `contracts.Event.At` use `time.Time`.
Commit and rollback record publication time; Plan records preview time without
publishing a snapshot. JSON uses RFC 3339 strings with optional fractional
seconds, including sidecar `/version.loaded_at` and SSE cause `At`.
