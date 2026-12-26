# FastConf v1 migration guide

Start at your installed release and apply each later checklist in order. The
older sections document historical APIs. Run these commands in your application
module only after the v1.11.0 root and adapter tags are published:

```sh
go get github.com/fastabc/fastconf@v1.11.0
# Example optional module; update the adapters your application imports.
go get github.com/fastabc/fastconf/providers/s3@v1.11.0
go mod tidy
```

The root now requires Go 1.25 (Go 1.24 through v1.4.0; Go 1.22 in v0.20.0).
Optional modules can require a newer toolchain; check their `go.mod` files.
Import paths remain under `github.com/fastabc/fastconf`.

## Upgrading from v1.10.0 to v1.11.0

**v1.11.0 establishes a new API baseline.** The v1
module path stays the same. Update the following calls before building with
v1.11.0. The old names have been removed.

| v1.10.0 | v1.11.0 |
|---|---|
| `fastconf.WithOnCommit(commit)` | `fastconf.WithAfterReload(commit)` |
| `confmap.Deep(dst, src, opts)` | `confmap.MergeInPlace(dst, src, opts)` |

Pass the commit callback from `Push.Apply` to `WithAfterReload` on the
same reload as the candidate context. For in-place merges, clone the
destination first if an error must leave the published state unchanged.

To reject a configuration when runtime activation fails, move that work out of
validators and post-publication subscribers into [`WithApplier`](sources/push.md)
on `New`. Handle a nil previous value during startup and a retained target
during rollback. Equal-value reloads skip activation unless you add
`WithApplyOnEqual()`.

To load only explicit providers and generators, use `WithoutDirDiscovery()`.
It skips `_meta.yaml` and implicit directory watches. Keep `WithMergeKeys`
for lists that should merge by identity across those layers.

## Upgrading from v1.9.0 to v1.10.0

v1.10.0 only adds APIs; the Go API baseline is v1.9.0 and no call sites need
to change. Update the root module and the adapters you use to the same
version. New entry points: [`source.NewPush`](sources/push.md) with
`fastconf.WithOnCommit`, `confmap.MergePatch`, and the OpenTelemetry
`NewMetricsObserver` in `observability/otel`.

## Upgrading from v1.8.0 to v1.9.0

The Go API baseline is v1.8.0. Recheck these inputs and operational settings
even if your application compiles without changes:

| Check | Action |
|---|---|
| Environment and field interpolation | The default budget is 16 MiB of cumulative positive growth per call, not a cap on document size. If needed, pass `transform.InterpolateWithLimit(opts, bytes)` to `WithTransform`. Zero selects the default. See [budget semantics](processing/interpolation.md). |
| Source files and generators | Keep one non-empty YAML document per file. Use registered filename extensions rather than MIME parameters. `fastconfgen` rejects extra samples and nested keys that collide after string conversion. |
| CLI scripts | Remove `-unredacted` from `fastconfctl validate`. Check `-provider` JSON and use an explicit environment prefix, e.g. `-provider 'env={"prefix":"APP_"}'`. See [CLI examples](runtime/introspect.md#cli-providers-and-samples). |
| Notification dashboards | Match the built-in cause labels `notify:sns`, `notify:azservicebus` and `notify:pubsub` instead of assuming positional labels. See [cloud notifications](sources/cloud-notifications.md#managed-lifecycle-and-recovery). |

Before installing the new tags, run these focused tests from the repository
root. They exercise local fixtures, not cloud services.

| Behavior to verify | Command |
|---|---|
| Over-budget interpolation preserves the live snapshot | `go test -count=1 ./tests/integration -run '^TestInterpolateBudgetBlocksReload$'` |
| Invalid provider flags and explicit env prefixes | `go test -count=1 ./cmd/internal/cli -run '^Test(ProviderFlagsRejectInvalidSpecs\|EnvProvider_AcceptsPrefixJSON)$'` |
| Second YAML document and key collision rejection | `go -C cmd/fastconfgen test -count=1 -run '^Test(DecodeSingleYAML_RejectsSecondDocument\|NormalizeYAMLValue_RejectsCollidingKeys)$'` |
| Observer isolation and direct panic handling | `go test -count=1 ./observe -run '^TestMulti_(IsolatesChildPanic\|PreservesDirectPanic)$'` |

See the [release notes](../../CHANGELOG.md#v190) for the full list.

## Upgrading from v1.7.0 to v1.8.0

**This is not a drop-in upgrade.** The project is deliberately resetting its API
baseline for v1.8.0; keeping the v1 import path does not make these changes
source-compatible. Upgrade the root and the adapters you use together, then
compile your application and exercise the affected paths below. The
[release notes](../../CHANGELOG.md#v180) cover changes outside this checklist.

| v1.7.0 code or behavior | v1.8.0 action |
|---|---|
| `WithValidate[T](fn)`; `WithStrictMerge(true/false)` | Use `WithValidator[T](fn)`. Use `WithStrictMerge()` for strict mode; omit it for the default. |
| `h.Rollback(target)` or `h.RollbackContext(ctx, target)` | Call `h.Rollback(ctx, target)`; pass `context.Background()` explicitly for an unbounded wait. Obtain `h` via `mgr.History()`, not a conversion from `*Manager`. |
| Repeated `WithSecretResolver` calls, or `WithSecretResolvers(a, b)` | Use `WithSecretResolver(a, b)`. Each call now **appends**; the first recognizer wins. Do not rely on a later call replacing a broad earlier resolver. `PrefixSecretResolver` now returns `(SecretResolver, error)`; check the error before registration. |
| Custom `codec.TypedHook.Convert(raw)` and optional `ConvertWithTarget` | Implement `Convert(raw any, target reflect.Type) (any, error)` with the existing `Match` method. User hooks run first; `DefaultTypedHooks()` includes URL and named-primitive hooks. JSON field selection is the default; remove `WithJSONFields`. |
| `policy.Func[T]{N: name, Fn: check}` | Use `p, err := policy.NewFunc[T](name, check)`, handle the error, then pass `p` to `WithPolicy`. |
| `contracts.ReadAllMax` / `contracts.SafeError` | Import `github.com/fastabc/fastconf/providers/support` and call `support.ReadAllMax` / `support.SafeError`. Keep `contracts` for interfaces, snapshots and sentinel errors. If loads need serialization, create a cancelable gate with `support.NewLoadGate()`. |
| `ReloadCause.Key`; a custom metrics sink | Read `ReloadCause.WatchDir` for the directory. Implement `ReloadFinished(trigger string, dur time.Duration, ok bool)` and `StageDuration(stage, trigger string, dur time.Duration, ok bool)`. Update dashboard series/aggregations for the bounded `trigger` label. |
| `cliflag.New(values).WithPriority(n)`; other provider names | Use `cliflag.New(values, cliflag.WithPriority(n))` (input is cloned). Use `env.KeyReplacer` / `KeyReplacerFunc`, `dotenv.AutoPaths`, `k8s.Provider` and `confmap.LabelOptions.Separators`. |
| `transform.EnvSubst()`, `EnvSubstWith(lookup)`, `CaptureRaw` | Use `transform.Env()` for process env or `Interpolate(InterpolateOptions{Lookup: lookup})` with a `func(string) (string, bool)`. Use `State.RawPath` for a **redacted, post-decode snapshot view**; it is not an interceptor for pre-decode bytes. |
| Numeric zero meant YAML / a coalescing preset | Use the named `YAML` / `ProfileK8s` constants when required. Zero now denotes `FormatUnspecified` / `ProfileUnspecified`. |
| S3 provider owned credentials, or `s3.NewWithClient` | Construct the AWS client in the application and call `s3.New(cfg, client, opts...)`. Set region, credentials, endpoint, path style and retries on the client. The default size limit is **4 MiB, formerly 10 MiB**; set `s3.WithMaxBodyBytes(n)` explicitly if needed. Replace removed `s3events` with `integrations/notify/sns`. |

See the [custom provider example](sources/custom-provider.md) for a complete
program using the new import. The development-only top-level `providerkit` path
is not shipped in v1.8.0; no compatibility package is provided.

**Behavior to test before rollout:** Recompile OPA rules with Rego v1 syntax
([policy examples](processing/policy.md)); a defined query result must be a denial
string or an array of strings, not a boolean. Check errors from the initial
`render.Wire` write even with `Options.Async`: only subsequent renders move to
the worker. Pass a static Vault token to `vault.New(addr, path, token, opts...)`
rather than `TokenAuth`. Update one-shot CLI scripts to remove the unused
`-watch` flag; use `POST /reload` for the sidecar. If you implemented custom
field hooks, run a representative load and test overlap with built-ins; if
using multiple secret resolvers, test both selection order and masked output.

Before rolling out, run these offline examples and tests from the repository
root. The S3 example uses the local adapter and an in-process SDK endpoint.

| Behavior to verify | Command |
|---|---|
| Policy constructor, rejection, `Plan`, and context-aware history rollback | `go run ./examples/reload` |
| Deadline while a writer is busy | `go test . -run '^ExampleHistory_Rollback_timeout$' -v` |
| Ordered resolver composition, masking, failed rotation | `go run ./examples/secrets` |
| Single-file load from an `fs.FS` without an OS file | `go test ./tests/integration -run '^TestLoadFileRespectsWithFS$' -v` |
| S3 constructor with an application-owned client | `python3 tools/fc.py modules exec go -C providers/s3 run ../../examples/s3/main.go` |

Use pre-upgrade fixtures for acceptance: an invalid reload
must leave the old snapshot active, and a successful in-memory rollback must
not rewrite its source file.

## Upgrading from v1.6.0 to v1.7.0

- fastconf now uses `go.yaml.in/yaml/v3` for YAML parsing, `State.Dump` and the
  `WithDecodeFormat(YAML)` bridge. Application types that implement node-based
  hooks (`UnmarshalYAML(*yaml.Node)`, or `MarshalYAML` returning a node) must
  import `go.yaml.in/yaml/v3` instead of `gopkg.in/yaml.v3`; the two libraries
  share the same API, so changing the import path is enough. A hook that still
  takes a `gopkg.in/yaml.v3` node now fails construction, naming the field,
  instead of being skipped silently.
- **`fc:"default=…"` is removed.** A field that still declares it, including one
  inside a collection element or on a field skipped by the decoder, fails `New`, `Load` and `LoadFile` with an error
  naming the field; `schema.JSONSchema`, `ExampleYAML` and `ExampleEnv` fail the
  same way. Replace it with `default:"…"` when explicit false, 0 or empty strings
  must survive, or with a `Defaults()` method when zero values must be replaced.
  Keep the other `fc` directives. See the
  [migration table](processing/field-meta.md#migrating-from-fc-defaults).
- `fastconfctl diff` now rejects `-profile`, which earlier versions silently ignored.
  Pass `-from dev -to prod` to compare profiles, or `-to prod` to compare base with prod.
- **`LoadFile` syntax errors wrap `ErrDecode`**, as in directory discovery, and no
  longer wrap `ErrProvider`. Missing and unreadable files still wrap `ErrProvider`.
- **The assembly failure log message is renamed** from
  `fastconf reload shadow_failed` to `fastconf reload assemble_failed`. Update log
  queries and alerts that match the old text.
- `Errors()` no longer reports requests whose context ended before the writer
  started them; their callers still receive the context error.
- A provider Watch channel that closes before cancellation now emits
  `ProviderError` and resubscribes with backoff that resets after 30 seconds of uptime.
- Use keyed literals for `ReloadError`, `ReloadCause`, `ReloadStarted`,
  `ReloadFinished` and `StageFinished`, which now include a `Trigger` field.
  `History.RollbackContext` adds a context-aware rollback.

## Upgrading from v1.5.0 to v1.6.0

When stopping at v1.6.0, pin the root and imported optional modules to v1.6.0. Public
v1 APIs remain compatible and the root still requires Go 1.25. The new optional
`secrets/age` module requires Go 1.26; install it separately if needed.

Review these behavior changes before upgrading:

- `default:"…"` fills only absent input keys before typed decoding and preserves
  explicit false, 0, empty strings and nulls. In v1.6.0 the earlier
  `fc:"default=…"` still replaced decoded zero values (it was removed in v1.7.0).
  Using both forms on one field or an invalid new literal fails construction. Defaults run after transforms and secrets; put defaults
  needed by interpolation or resolvers in a base layer instead. See
  [field metadata](processing/field-meta.md#absent-key-defaults-with-default-tags).
- Default typed hooks now accept comma-separated/JSON scalar lists, contiguous
  index maps and named numeric/boolean string values. Application hooks run
  before the named-primitive fallback. `[]byte` and custom unmarshalers retain
  their wire forms; `WithoutDefaultTypedHooks` also disables list coercion and
  the fallback. See [typed hooks](processing/typed-hooks.md).
- Resolver-produced values are automatically masked in `Map`, `Dump`, `Diff`
  and `Explain`; `Value`, `Get` and `Unredacted` retain plaintext access.
  Equal-value reloads that change resolved-secret paths now advance generation
  and history and emit `Committed`, while skipping value subscribers. See
  [secrets](processing/secrets.md) and [subscriptions](runtime/subscribe.md).
- `WithSecretResolver` replaces the resolver list; `WithSecretResolvers` appends
  in order, with the first recognizer owning each reference. Use the plural
  option to combine application, Vault and age resolvers.
- `WithNotifier` and `WithResync` let Manager own consumer restart, reconciliation
  and shutdown. Remove application-owned workers for consumers moved to Manager.
  While paused, managed refresh returns `ErrPaused` and periodic reconciliation
  is skipped. Consumers must retain or negatively acknowledge those messages.
  See [cloud notifications](sources/cloud-notifications.md).
- Invalid `WithUnknownFields` and `WithProvenance` values fail construction
  before sources are read. Use the declared enum constants.

New opt-in APIs also include `transform.Interpolate`,
`azappconfig.WithJSONValues`, the `schema` package and `PlanResult.Err()` for
aggregating preview rejections. See the [v1.6.0 changelog](../../CHANGELOG.md#v160---2026-11-15)
and [runnable feature examples](../../examples/README.md#features-introduced-in-v160).

## Upgrading from v1.4.0 to v1.5.0

v1.5.0 updates dependencies to clear reported vulnerabilities. The public API is
unchanged. **The root module and the optional modules that depend on it now
require Go 1.25**, because the fixed `golang.org/x/sys` no longer supports
Go 1.24. Applications still building with Go 1.24 must upgrade their toolchain
first. When stopping here, pin the root and imported optional modules to v1.5.0.
The higher minimum Go version is why this update is released as v1.5.0.

## Upgrading from v1.3.0 to v1.4.0

Pin the root and imported optional modules to v1.4.0 for this historical step;
optional modules require the matching root version. No source changes are
needed and runtime behavior is unchanged.

v1.4.0 establishes a new API compatibility baseline. Fields of the unexported
option struct, which `gorelease` reaches through `Option`, were renamed, so
tooling that compares v1.4.0 with v1.3.0 reports incompatible changes even
though applications cannot name those fields. The current baseline is documented in the
[release guide](../../RELEASING.md#api-compatibility).

## Upgrading from v1.2.0 to v1.3.0

Public v1 APIs remain compatible at this step. Pin the root and imported optional modules to v1.3.0 when stopping here. In that release, custom providers can use `contracts.ReadAllMax` and
`contracts.SafeError` without importing frozen internal helpers.

Review these behavior changes before upgrading:

- Directory files and metadata have a 4 MiB limit. Discovery follows symlinks
  but rejects non-regular metadata; strict mode also rejects special layer files.
  Root metadata is honored with virtual filesystem roots such as `WithDir(".")`.
- Non-empty axis values must be single directory names. Unsafe values are
  skipped with a warning; an explicitly empty environment value disables the axis.
- fc `min`, `max` and `oneof` check non-nil pointers' values and skip nil pointers.
  `required` still checks the pointer itself for nil. Promoted fields from
  unexported embedded structs also receive defaults and constraints.
- An empty `fastconfctl diff -from` selects base only, ignoring profile environment
  variables and metadata defaults. fastconfd exits if it cannot bind its address.
- Dotenv conflicts resolve in file/line order; expanded Kubernetes metadata
  resolves conflicts in lexical key order. Later entries win in those orders.
- `transform.CurrentVersion` accepts decimal string versions, including INI
  input. Playground validation errors omit field values and retain field/rule names.
- `providers/s3/s3events` was deprecated in v1.3.0 and is removed in v1.8.0. Use `integrations/notify/sns` for
  refresh-before-ack delivery.

See the [v1.3.0 changelog](../../CHANGELOG.md#v130) for the complete fixes,
including file-reload backpressure, Consul retries and YAML `inline` handling.

## Constructors and options

| v0.20.0 | v1.1.0 |
|---|---|
| `env.NewEnv(prefix)` / `env.NewEnvReplacer(prefix, r)` | `env.New(prefix)` / `env.New(prefix).WithReplacer(r)` |
| `dotenv.NewDotEnv(prefix, paths...)` | `dotenv.New(prefix, paths...)` |
| `cliflag.NewCLI(values)` | `cliflag.New(values)` |
| `env.EnvProvider`, `dotenv.DotEnvProvider`, `cliflag.CLIProvider` | `Provider` in each respective package |
| `labels.NewLabels`, `NewLabelMap`, `NewDottedLabels`, `NewDottedLabelMap` | `labels.New(input, labels.Options{...})` |
| `labels.LabelProvider`, `LabelOptions`, `DottedLabelOptions` | `labels.Provider`, `labels.Options` |
| `labels.NewRoutingLabels`, `NewRoutingLabelMap`, `RoutingLabelOptions` | `labels.New(input, labels.Options{Routing: &labels.Routing{...}})` |
| `LabelOptions.Separator` | `Options.Separators` (a slice) |
| `source.FileSource`, `source.BytesSource` | `source.File`, `source.Bytes`; keep `NewFile`, `NewBytes` |
| `ProfileOptions{Single, Multi, Expr, EnvVar, Default}` | `Profile{Names, Match, Env, Default}`; `Single: "prod"` becomes `Names: []string{"prod"}` |
| `WatchOptions{Enabled: true, Coalesce: ..., CoalesceProfile: ...}` | `Watch{Quiet, MaxLag, SwapHint, Profile, Paths}`; calling `WithWatch` enables watching |
| `WithCoalesce(CoalesceOptions{...})` | Put the timing fields in `WithWatch(Watch{...})` |
| `WithMultiAxisOverlays(OverlayAxis{Dir, EnvVar, Priority, DefaultFromHostname})` | `WithAxes(Axis{Dir, Env, Priority, FromHostname})` |
| `WithStrict(b)` | `WithStrictMerge()` |
| `WithCodecBridge(BridgeJSON/BridgeYAML)` | `WithDecodeFormat(JSON/YAML)` |
| `WithStructDefaults[T]()` | Remove; use `default:"…"` tags or `Defaults()` (`fc:"default=…"` was removed in v1.7.0) |
| `WithDefaults[T](fn)` | Implement `Defaults()` on `*T` (`Defaulter`) |
| `WithSecretRedactor(r)` | `WithRedactor(r)` |
| `WithSourceOverride(m)`, `WithReloadReason(s)` | `WithOverride(m)`, `WithReason(s)` |
| `WithProviderOrdered(a, b, c)` | `WithProvider(a, b, c)`; equal priorities keep registration order |
| `WithDotEnvAuto(prefix)` | `WithProvider(dotenv.New(prefix, dotenv.AutoPaths(dir)...))` |
| `PresetK8s`, `PresetSidecar`, `PresetTesting`, `PresetHierarchical` | Register explicit directory, profile, watcher, history, FS and axis options |
| Provider registry/factory APIs and `WithProviderByName` | Construct providers in the application and pass them to `WithProvider` |

`WithProvider`, `WithGenerator`, `WithTypedHook`, `WithValidator` and `WithPolicy`
accept multiple values. Axis priorities are relative to other axes: replace
3000/3100/3200 with 0/100/200. Providers always override directory and generator
layers; a numeric priority only orders providers against each other.

For a former Kubernetes preset:

```go
mgr, err := fastconf.New[Config](ctx,
    fastconf.WithDir("/etc/config"),
    fastconf.WithProfile(fastconf.Profile{Env: "APP_PROFILE", Default: "default"}),
    fastconf.WithWatch(fastconf.Watch{}),
    fastconf.WithStrictMerge(),
)
if err != nil {
    return err
}
defer mgr.Close()
```

Omit `WithWatch` when the old `WatchOptions.Enabled` was false. A zero
`Watch{}` enables watching; it does not disable it.

## Providers and document decoding

| v0.20.0 | v1.1.0 |
|---|---|
| `WithSource(src, parser)` / `Bind(src, parser)` | `WithProvider(src)`; file/byte sources decode their own documents |
| `contracts.Codec`, `codec.Decoder` | `contracts.Decoder` |
| `contracts.Parser`, parser constructors and parser registry | `codec.ByContentType`, `codec.Register`, `codec.RegisterExt` |
| Root `RegisterCodec`, `RegisterCodecExt`, `LookupCodec` | `codec.Register`, `codec.RegisterExt`, `codec.Lookup` |
| `Provider.Priority()` / `WatchPathProvider.WatchPaths()` | Optional `Describe() contracts.ProviderInfo{Priority, WatchPaths}` |
| `Load(ctx) (map[string]any, error)` / `SnapshotProvider.LoadSnapshot` | `Load(ctx) (contracts.Snapshot, error)` |
| Required `Watch(ctx)` / optional `Resumable.WatchFrom(ctx, rev)` | Optional `contracts.Watcher.Watch(ctx, from)` |
| `ErrResumeUnsupported` | Subscribe cold and set `Event.Gap` on the first event when a non-empty revision cannot be resumed |
| `source.*.Read(ctx)` | `Load(ctx)` returns decoded data; read raw bytes through application I/O |
| `source.NewHTTP(url)` | `httpprov.New(name, url, nil, httpprov.WithInterval(0))` from `providers/http` |

A static provider needs only Name and Load:

```go
func (p *Provider) Name() string { return "application" }
func (p *Provider) Load(ctx context.Context) (contracts.Snapshot, error) {
    data, err := p.loadMap(ctx) // application-owned loader
    return contracts.Snapshot{Map: data}, err
}
func (p *Provider) Describe() contracts.ProviderInfo {
    return contracts.ProviderInfo{Priority: contracts.PriorityKV}
}
```

Remove empty Watch methods. Native watchers receive the last observed revision;
file-backed providers can supply WatchPaths without implementing Watcher.
Provider watchers run independently of `WithWatch`, which controls file watching.
Document codecs and struct decoding are separate: `WithDecodeFormat` selects
the JSON/YAML bridge into `T`; diagnostic field names always follow JSON tags.

HTTP's nil decoder selects from Content-Type. `WithInterval(0)` retains
manual-only fetching; omit it for 30-second polling. Replace HTTP source setters
with constructor options `WithClient`, `WithPriority` and `WithMaxBodyBytes`.
Root file/byte and HTTP/KV provider readers default to a 4 MiB limit and reject
oversized input with `ErrTooLarge`; S3 also defaults to 4 MiB as of v1.8.0 (10 MiB in earlier releases). Directory discovery
is a separate reader path. Adjust provider limits for larger documents.
Multi-document YAML is rejected rather than silently truncated.

## Manager and snapshot APIs

| v0.20.0 | v1.1.0 |
|---|---|
| `MustNew(ctx, opts...)` | `New` and explicit error handling |
| `mgr.Plan().WithHostname(h).Run(ctx)` | `mgr.Plan(ctx, WithPlanHostname(h))` |
| `mgr.Replay().List()` / `.Rollback(s)` | `mgr.History().List()` / `.Rollback(s)`; History is nil when disabled |
| `mgr.Watcher().Pause()` / `.Resume()` / `.Paused()` | `mgr.Pause()` / `.Resume()` / `.Paused()` |
| `Extract(state, pick)` | `pick(state.Value())` |
| `state.Introspect().Settings()` / `.Keys()` / `.At(p)` | `state.Map()` and `confmap.GetDotted` |
| `state.Redacted()` / `.Redact(r)` | `state.Map()`; configure the redactor with `WithRedactor` |
| `state.Origins()` / `.LookupStrict(p)` | `state.Explain(p)` with `WithProvenance` |
| `state.Dump(f, nil)` | `state.Unredacted().Dump(f)` for plaintext |
| `state.Dump(f, redactor)` | `state.Dump(f)` for the configured masked view |
| `DumpFormat`, `DumpYAML`, `DumpJSON`, `DumpTOML` | `Format`, `YAML`, `JSON`, `TOML` |
| `state.LoadedAt()` | `state.Cause().At` (`time.Time`) |
| `ReloadCause.At` Unix nanoseconds / `ReloadError.When` | `At time.Time`; use `At.UnixNano()` only for integer consumers |
| `ErrValidation`, `ErrValidator`, `ErrPolicyDenied` | `ErrInvalid`; use `errors.As` for `*fastconf.PolicyError` findings |
| `ErrPatch`, `ErrGenerator` | `ErrMerge`, `ErrProvider` respectively |
| `ErrNoOrigin`, exported reflection/overlay helpers and priority bands | Removed; use `Explain`, options and source `Kind`, `Priority`, `Profile`, `Path` |

`Get()` and every reachable map or slice remain read-only. Constructor context
cancellation only bounds initialization; stop workers with `Close` or
`Shutdown`. Negative `WithHistory` capacities are errors; zero disables history.
Pause suppresses watcher triggers; Resume does not replay them. Reload explicitly
after a paused batch. `Plan` collects validator/policy findings without publishing;
a nil error is not an acceptance decision. See [Plan](runtime/plan.md).

`Map`, `Dump`, `Diff` and `Explain` now mask tagged/path-matched secrets by default.
Unknown struct keys warn by default; choose `WithUnknownFields(UnknownError)` to
reject them or `UnknownIgnore` to keep the v0.20.0 silent-drop behavior. Defaults
and constraints on collection element fields require `Defaulter` / `WithValidator`.
Sidecar `/config` and `/dump` require `X-Config-Token`. Plaintext additionally
requires `?unredacted=true` and a matching `X-Unredacted-Token`. Publication times
in `/version.loaded_at` and SSE causes are RFC 3339 strings rather than numbers.

## Transforms and observation

| v0.20.0 | v1.1.0 |
|---|---|
| `WithTransformers(t...)`, `transform.Transformer` | `WithTransform(fns...)`, plain `func(map[string]any) error` values |
| `transform.New(target, migrations...)` | `transform.NewChain(target, migrations...)` |
| `WithMigrations(fn)` | Put the migration first in `WithTransform` |
| `WithRawMapAccess(fn)` | A final read-only transform wrapping `fn` and returning nil |
| `transform.MergeByKey(path, key)` | `WithMergeKeys(map[string]string{path: key})` before transform execution |
| `transform.Defaults`, `SetIfAbsent` | `default:"…"` tags or `Defaulter` |
| `transform.ExpandLabels` | A label provider or `confmap.ExpandLabels` in a transform; see [labels](sources/labels.md) |
| `WithMetrics`, `WithAuditSink`, `WithDiffReporter` | `WithObserver` with `observe.Metrics`, `observe.JSONLines`, or a `Committed` handler |
| `DiffEvent` | `Committed`: use `Prev`, `Next`, `Cause` and `Diff()` |

Stateless built-in transforms return functions directly; remove their `.Transform`
selector. `Chain.Run` returns `(int, error)`, so wrap it before passing it to `WithTransform`:

```go
fastconf.WithTransform(func(m map[string]any) error {
    _, err := chain.Run(m)
    return err
}, transform.Env())
```

Observers run synchronously unless wrapped in caller-owned `observe.Async`.
Close the manager before closing an async observer. `Committed` also fires on
initial load (`Prev == 0`); skip that event when replacing an old diff reporter.
Subscriber comparison is unchanged from v0.20.0: callbacks run only when the
extracted value changes. Callbacks now follow registration order.

## Tenant, feature and module changes

- Replace `TenantManager` with an application-owned registry of managers tagged
  by `WithTenant(id)`. Files, env prefixes and credentials must be selected per
  tenant. See the [complete local tenant example](../../examples/tenant/README.md).
- Replace `WithFeatureRules`, root `Eval` and `State.FeatureRules()` with
  `feature.Eval(mgr.Get().Features, key, attrs, fallback)`. The return type is
  `any`; assert the application type. Use `feature.EvalContext` and `feature.Rule`.
- NATS and Redis Streams implementations live in `examples/nats` and
  `examples/redisstream`; copy and adapt them. `integrations/bus` and the
  OpenFeature imitation are removed; the rule evaluator is not an SDK provider.
- `cmd/fastconfgen` is an independent module. Logging adapters, Prometheus and
  OTel retain their leaf module paths; release modules use coordinated version tags.
- Remove `no_provider_*` build tags; Go links only imported packages. Replace
  dotenv replacer exports with `providers/env` equivalents.

Run `go test ./...` in the application and exercise its reload/rollback paths.
Use the [runtime contract](../design/spec.md) and [examples](../../examples/README.md)
for current behavior and configuration. The API tables target v1.1.0;
later upgrade sections above and the [changelog](../../CHANGELOG.md) cover subsequent changes.

## Preserve explicit zero values

`fc:"default=…"` was removed in v1.7.0. For a switch or limit that must accept
false, 0 or an empty string, use an absent-key `default:"…"` tag, or supply the
default through a lower-priority base layer. Review custom `Defaults()` methods
as well, since they can replace zero values. See
[the missing/zero/null matrix](processing/field-meta.md#missing-zero-and-null).
Use UnknownError for new struct configurations, or supply WithLogger explicitly
when retaining UnknownWarn during a migration.
