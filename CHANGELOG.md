# Changelog

See the [migration guide](docs/cookbook/migration-v1.md) for upgrade steps by version.

## [Unreleased]

## [v1.11.0]

### Breaking changes

v1.11.0 establishes a new Go API baseline on the existing v1 module path.
Two functions were removed without compatibility wrappers. Update callers
before upgrading, following the [migration guide](docs/cookbook/migration-v1.md#upgrading-from-v1100-to-v1110).

- Replace `fastconf.WithOnCommit(fn)` with `fastconf.WithAfterReload(fn)`.
  Callbacks still run in registration order after a successful reload.
- Replace `confmap.Deep(dst, src, opts)` with `confmap.MergeInPlace(dst, src, opts)`.
  The merge still modifies the destination in place.

### Added

- `WithApplier[T]` can reject activation before startup, reload or rollback
  publishes a snapshot. `ApplyInfo` supplies the trigger, reason, generation
  and provider revisions. Failures match `ErrApply` and preserve their cause.
  A second activation owner is rejected before initialization.
  `WithApplyOnEqual()` also runs the applier for equal values. One-shot loads and
  previews skip activation. See the [push guide](docs/cookbook/sources/push.md).
- `WithoutDirDiscovery()` skips directory layers, metadata and implicit
  watches while retaining explicit sources, watch paths and `WithMergeKeys`.

### Dependencies

- Refresh optional modules to current compatible AWS, Azure, Google Cloud,
  CUE, age, OPA, logging and OpenTelemetry dependencies; update their
  transitive dependency graphs and checksums. Benchmark dependencies were
  refreshed independently.
- Keep the root SDK on Go 1.25.0 with its existing dependency graph and
  keep all optional module Go minimums unchanged. Retain `golang.org/x/sys`
  v0.47.0 in the root and `github.com/lestrrat-go/dsig` v1.4.0 in the OPA
  module, as newer versions exceed those minimums.

## [v1.10.0]

### Added

- `source.NewPush` holds a document pushed by an external control plane.
  `Apply` validates each delivery with a synchronous reload, commits it only on
  success and returns the reload error, so callers can acknowledge or reject
  the delivery. Other reloads never read an uncommitted candidate.
- `fastconf.WithOnCommit` runs callbacks in registration order on the writer
  after a successful reload, including unchanged results. A panic reports
  `ErrPanic` after the remaining callbacks run and leaves the new state in place.
- `confmap.MergePatch` and `confmap.MergePatchInPlace` apply RFC 7396 JSON
  Merge Patch objects.
- `observability/otel` records reload, stage, generation, layer, provider-error
  and dropped-event metrics through an OpenTelemetry `metric.Meter`
  (`NewMetricsSink`, `NewMetricsObserver`).

## [v1.9.0]

### Security

- Update network dependencies in the affected adapters to x/net v0.64.0 for
  GO-2026-7051 and GO-2026-7052. The declared Go minimums are unchanged.

### Added

- Cloud notification consumers expose stable low-cardinality names for
  reload and provider-event diagnostics.
- `transform.InterpolateWithLimit` controls the cumulative positive byte
  growth of substitutions without changing the shape of `InterpolateOptions`.

### Fixed

- JSON defaults and typed hooks agree on folded field names, including Unicode
  aliases. An explicitly supplied zero is not replaced by a default.
- Use the YAML parser to enforce a single non-empty document consistently.
  Inputs containing a second non-empty document return a decoding error instead
  of silently using the first.
- Explicit files and filesystem-backed providers use the literal registered
  filename extension. A suffix such as `.json;draft` is not a MIME type;
  HTTP content types such as `application/json; charset=utf-8` are unchanged.
- A custom decoder's borrowed configuration tree is not mutated by later
  merge, transform, or defaulting steps.
- Fix duration enum validation and precise integer bounds so generated JSON
  Schema and runtime validation agree. Schema generation rejects invalid
  collection-element defaults and enum labels that cannot round-trip.
- HTTP and Vault watchers that cannot resume a nonempty cursor mark the first
  delivered change as a gap. The normal initial subscription is unchanged.
- Serialize the first render and reconcile updates during registration.
  Cancel context-aware hooks when the worker stops, and avoid logging webhook
  URLs or draining unbounded responses.
- Bound fastconfd event stream admission and writes, send idle heartbeats, and
  keep slow streams from interfering with short requests.
- Preserve literal Consul/Vault key paths, avoid invalidating a newly rotated
  Vault token on a stale response, and bound error-response cleanup.
- Limit interpolation expansion and reduce allocations in interpolation and
  deep merging. Failed transforms leave the last published snapshot intact.
- Reject ambiguous fastconfgen YAML input and malformed provider CLI JSON,
  honor environment prefixes, and remove the unused validate plaintext flag.
- Isolate notification and observer callback failures without weakening the
  established public Go API or existing provider option defaults.

### Tooling

- API checks compare against v1.8.0 by default and reject missing or renamed
  published modules before comparing public Go symbols.
- Repository checks and release packaging now use the unified Python tooling
  entry point; public Make targets are unchanged.

## [v1.8.0]

**Breaking Go API changes from v1.7.0.** v1.8.0 deliberately establishes a new
API baseline (`BASE=none`); it is not a source-compatible minor update. Use the
[migration checklist](docs/cookbook/migration-v1.md#upgrading-from-v170-to-v180)
and compile the application with matching root/adapter versions before rollout.

### Removed

- `providers/s3/s3events` (deprecated in v1.3.0); use `integrations/notify/sns`.
- `providers/s3`: static `Credentials`, `NewWithClient`, `FromURL`, and the
  standalone `providers/s3/CHANGELOG.md` (consolidated into this root changelog).
- `providers/vault.TokenAuth`; pass static tokens directly to `vault.New`.
- `observability/metrics/prometheus`: `(*Sink).ReloadStarted()` no-op shim.
- `WithSecretResolvers` (merged into variadic `WithSecretResolver`). The singular
  option now appends rather than replaces; first matching resolver wins.
- `codec.WithJSONFields()` (JSON field selection is now the default),
  `codec.TypedHookWithTarget`, `codec.IPHook`, and `codec.RegexHook`.
- `transform.RawCapture`, `transform.CaptureRaw`, `transform.EnvSubst`, and
  `transform.EnvSubstWith` (use `transform.Env()` or `transform.Interpolate`).
- `confmap.LabelOptions.Separator` (use `Separators`).
- `History.RollbackContext` (merged into `History.Rollback(ctx, target)`).
- Unused `-watch` flag on one-shot `fastconfctl` subcommands.

### Changed

- `WithValidate[T]` is renamed to `WithValidator[T]`.
- `WithStrictMerge(bool)` is now zero-argument `WithStrictMerge()`.
- `PrefixSecretResolver` now returns `(SecretResolver, error)`.
- `Format` zero value is now `FormatUnspecified` instead of `YAML`; `CoalesceProfile`
  adds `ProfileUnspecified`.
- Obtain history through `Manager.History()`. Its former type conversion from
  `*Manager` is no longer valid, and rollback requires a context.
- `codec.TypedHook.Convert` now receives `(raw any, target reflect.Type) (any, error)`;
  user hooks registered via `WithTypedHook` run before `DefaultTypedHooks()` (which now
  includes `URLHook` and `NamedPrimitiveHook`).
- `policy.Func[T]{N, Fn}` is replaced by `policy.NewFunc[T](name, fn)`.
- `observe.MetricsSink` adds the bounded `trigger` label to `ReloadFinished` and
  `StageDuration` (propagated to `observability/metrics/prometheus`).
- `providers/s3.New(cfg, client, opts...)` requires an application-owned S3 client,
  reduces its default body limit from 10 MiB to 4 MiB, and serializes loads with
  `support.LoadGate`.
- `providers/env`: `EnvKeyReplacer` / `EnvKeyReplacerFunc` are renamed to
  `KeyReplacer` / `KeyReplacerFunc`.
- `ReloadCause.Key` is renamed to `ReloadCause.WatchDir`; `dotenv.AutoDotEnvPaths`
  to `dotenv.AutoPaths`; `k8s.DownwardProvider` to `k8s.Provider`; `cliflag.New`
  deep-clones input maps; pass `cliflag.WithPriority(n)` at construction rather than chaining `.WithPriority(n)`.
- Move v1.7.0 calls to `contracts.ReadAllMax` and `contracts.SafeError` to
  `github.com/fastabc/fastconf/providers/support` (`package support`). The old
  names are not retained in `contracts`, which keeps interfaces, types and constants.
- `integrations/render.Wire` returns initial render/write errors synchronously and
  cleans up subscriptions on failure.
- `policy/opa` compiles policies with Rego v1 (`ast.RegoV1`) and preserves JSON
  numbers via `UseNumber()`.
- `integrations/log/phuslu.Options` and `integrations/log/zerolog.Options` alias
  the shared `integrations/log/slogbridge.Options`.
- `cmd/fastconfd` enforces explicit HTTP methods on routes (`GET` for read/stream
  endpoints, `POST /reload`), adds `-version`, and adds `IdleTimeout` /
  `MaxHeaderBytes` hardening.

### Added

- `fastconf.Version()` reads the linked FastConf module version without a hardcoded release constant. For a FastConf main module with no Go version but with VCS metadata, it falls back to `dev-<12-char revision>[-dirty]`; absent metadata or a local dependency replacement yields `dev`. The CLIs honor a distribution build’s injected version first; use `fastconfctl version`, `fastconfd -version` or `fastconfgen -version`. The generator remains a separate module.
- `providers/support` exports bounded reads (`ReadAllMax`), sanitized errors
  (`SafeError`) and cancelable serialization (`LoadGate`, `NewLoadGate`). HTTP
  transport, polling, retries, event delivery and stream caches stay private;
  existing provider-specific `Doer` interfaces remain available.
- `contracts.Snapshot.Owned` lets providers transfer exclusive ownership to avoid redundant deep clones.
- `LoadFile[T](path, opts...)` accepts optional `Option` values, honors `WithFS`,
  checks regular files, and skips full `Manager` / `canonicalHash` allocation.
- `WithBaseOnly()` to load only base layers, ignoring profile overlays and env defaults.
- `State.RawPath` and `Unredacted.RawPath` for dotted-path JSON lookups with slice
  indexing and ancestor-secret isolation (adopted by `fastconfd /config?path=`).
- `StageDependentObserver`, `observe.Async` variadic `AsyncOption`, `observe.WithPanicHandler`,
  and `(*AsyncObserver).Shutdown(ctx)`.
- `transform.Env()` convenience wrapper over `transform.Interpolate`.
- `confmap.SetStrict` for strict tree insertion rejecting key/branch conflicts.
- `providers/consul.WithErrorHandler` and `integrations/render.Options.Async`.

### Fixed

- Panics in an application logger or tracer no longer turn a successful
  configuration commit into a reload error or suppress change subscribers.
- Provider watches keep resume cursors per registration, not per display name.
  `Cause.Revisions` omits names shared by multiple providers; the per-layer
  revisions are still available in `Sources()`.
- Rendering isolates panics in the renderer, post-write hooks, and
  `OnError`. Each hook gets its own deadline; a failed hook does not skip the
  next one. HTTP, Consul and Vault polling also continue if a polling error
  handler panics.
- The tag-triggered workflow scans the exact release candidate with
  `govulncheck` before GitHub Release asset publication. A separate publish job
  verifies the validated bundle's commit and checksums.
- Explicitly watched hidden files such as `.env` now trigger native file reloads; unrelated hidden files, including editor swap files, remain ignored.
- A panic in a user decoder while checking a `default:` tag no longer lets a subsequent manager of the same type skip that check; ordinary static defaults still use the cache.
- OPA rejects defined query results that are not a denial string or a collection of strings, including mixed-type arrays. Undefined results and empty collections remain valid.
- S3 and Azure Blob reject an unsolicited `304 Not Modified` instead of returning empty or unvalidated cached data.
- `fastconfgen` rejects the blank identifier as a package name and preserves `uint64` when repeated object fields in an array share that inferred type.
- Resolved concurrency, security, and correctness issues across file coalescing,
  directory reload slot cleanup, `ErrPanic` wrapping in subscribers/notifiers,
  `fieldmeta` NaN/Inf rejection, Vault nanosecond TTL and login gating,
  `parameterstore` sanitized errors, bounded reads in `dotenv`/`k8s`/`fastconfgen`,
  `confmap/patch` provenance truncation, `transform.NewChain` validation, and
  nil-option handling across packages.
- Concurrent HTTP, Consul and Vault loads no longer let an older completion
  overwrite a later accepted result. An async observer continues after a panic
  in its panic handler. On kqueue, watched projected-volume directories also
  detect a change of the `..data` symlink target.
- Performance improvements including zero-alloc `feature` rollout hashing,
  single-pass `envsubst`, `RedactPath` partial diff redaction, pre-indexed tag
  defaults, Consul keys-only watch, and precompiled `scan.GlobalMatch`.

## [v1.7.0]

### Removed

- `fc:"default=…"` zero-value defaults. A field that still declares the directive,
  including one inside a collection element, now fails `New`, `Load`, `LoadFile` and
  the `schema` generators with an error naming the field. `LoadFile` validates
  declarations before reading the file. Use `default:"…"` for
  absent keys or a `Defaults()` method for computed and zero-value defaults; see
  the migration guide.

### Added

- `History.RollbackContext(ctx, target)` bounds the wait for a writer that is
  busy with an earlier reload, such as a slow provider Load. A context that ends
  while the request is queued skips the rollback and returns the context error.
  `Rollback(target)` keeps its behavior and calls it with `context.Background()`.
- `ReloadCause.Trigger` and `ReloadError.Trigger` classify every commit and `Errors()`
  entry into a bounded `ReloadTrigger` (`initial`, `manual`, `file`, `provider`,
  `notify`, `resync`, `rollback`, `plan`), so metrics and audit tooling no longer
  parse free-form reasons. `observe.JSONLines` writes it as `trigger`, and fastconfd
  adds it to `/version` and SSE causes.
- `ReloadStarted.Trigger`, `ReloadFinished.Trigger` and `StageFinished.Trigger` carry
  the same classification, so observers can count failed reloads per trigger and tell
  Plan stages (`plan`) from reload stages. Reload and stage spans gain a `trigger`
  attribute.
- `providers/http.WithErrorHandler` and `providers/vault.WithErrorHandler` report
  polling failures, which Watch previously discarded until an explicit reload
  failed. The handler receives the error when polls start failing and nil when
  they recover; repeated failures and canceled watches are not reported.

### Fixed

- A panic in user code on the reload writer (transform, secret resolver, typed hook,
  `Defaults()`, validator, policy, provider, generator, Plan or rollback work) no
  longer crashes the process. It fails that operation with the new `ErrPanic`, which
  names the stage and panic value, keeps the current snapshot and reaches `Errors()`;
  `New`, `Load` and `LoadFile` return it for initial pipeline and default-tag
  validation panics. `LoadFile` also recovers from a file decoder panic.
  A panicking observer is logged and skipped.
- Vault metadata polling suppresses duplicate notifications for a version while
  its load is in flight and retries after a failed read or a Watch restart.
- The Pub/Sub notifier and the GCS and Secret Manager providers now use OpenTelemetry v1.47.0,
  which fixes GO-2026-6974 and GO-2026-6975.
- The Azure Blob provider uses LZ4 v4.1.34, which fixes silent data loss
  in `Reader.WriteTo` after a partial read.
- All schema generators now reject removed `fc:"default=…"` declarations inside
  collections and skipped fields, consistent with manager construction.
- `fastconfctl diff` reports an error for `-profile` and directs callers to `-from` and `-to`.
- Plan reports a diagnostic JSON encoding error when it cannot compare snapshots.
- The HTTP provider refreshes automatically decoded documents after codec registration or extension remapping.
- `WithDecodeFormat(YAML)` rejects a reachable `UnmarshalYAML(*Node)` built on a YAML
  library other than `go.yaml.in/yaml/v3`, such as `gopkg.in/yaml.v3`, naming the
  field, including inline hooks and map keys. Earlier versions silently skipped
  these hooks. YAML hooks from any library now disable the file input shortcut.
- A generator that fails with a context error (a `Reload(ctx)` timeout or
  cancellation) now returns that error unwrapped, like providers, instead of
  wrapping `ErrProvider`.
- A provider snapshot with a nil `Map` now keeps the provider in `Sources()` and
  its revision in `Cause().Revisions` instead of being dropped.
- A secret reference that appears at several paths is resolved once per reload,
  as the `SecretResolver` contract states, instead of once per path.
- File events that rearm a pending timer now get their full coalescing window, bounded by MaxLag.
- Expired file event bursts allow the watcher to keep reading while a reload runs.
- Graceful shutdown of fastconfd closes idle SSE streams.
- fastconfd disconnects an SSE subscriber whose buffer is full instead of silently
  dropping events, so the client reconnects and refetches.
- fastconfd `/version` includes `reason`, which can name file paths, only for
  requests with the read token when one is configured; `trigger` stays public.
- A provider Watch channel that closes before cancellation now emits `ProviderError`
  and resubscribes with exponential backoff. The backoff resets only after 30 seconds
  of uptime, so a provider whose stream closes immediately no longer reconnects
  several times per second without reporting an error.
- A Plan that selects different files, such as one using `WithPlanHostname`, no longer
  evicts the live reload's decoded layers from the file cache.

### Changed

- YAML documents, discovery metadata, generated examples, `State.Dump` and the
  typed YAML bridge use the maintained `go.yaml.in/yaml/v3` parser (v3.0.6);
  fastconf no longer depends on `gopkg.in/yaml.v3`. Node hooks for
  `WithDecodeFormat(YAML)` must take a `go.yaml.in/yaml/v3` `*yaml.Node`, and
  types that skip `default` tags or emit YAML nodes are recognized only through
  that library's `Unmarshaler` and `Marshaler`.
- Updated INI to v1.68.0, CUE to v0.18.0, OPA to v1.22.4, pflag to v1.1.0,
  go-playground/validator to v10.30.6 and the Pub/Sub adapter's Protobuf to v1.36.12.
- Checking an explicit leaf with a `default` tag avoids sorting the input object on each reload.
- `Errors()` no longer reports requests whose context ended, or whose manager
  closed, before the writer started them. Their callers still receive the context
  error, and a batch of timed-out calls can no longer evict real failures from the
  bounded channel. Cancellation of running work is still reported.
- `LoadFile` syntax errors wrap `ErrDecode`, as in directory discovery, instead of
  `ErrProvider`. Missing and unreadable files still wrap `ErrProvider`.
- The assembly failure log message is renamed from `fastconf reload shadow_failed`
  to `fastconf reload assemble_failed`, matching `commit_failed`.

## [v1.6.0] - 2026-11-15

### Added

- `PlanResult.Err()` aggregates validator failures and policy denials while
  preserving error classification; warnings remain non-blocking.
- Runnable examples cover the post-v1.5.0 APIs: defaults, interpolation, typed KV
  values, resolver chains, Vault/age, JSON Azure settings and supervised notifications.

- `schema` package for Draft 2020-12 JSON Schema and annotated YAML/env examples,
  using `desc`, `default` and existing `fc` field metadata.

- Vault KV v2 field resolver and independent `secrets/age` decryption module.

- `WithSecretResolvers` and `PrefixSecretResolver` for ordered decrypter chains.

- `contracts.Notifier`, `WithNotifier` and `WithResync` for manager-owned
  consumer supervision and periodic reconciliation.

- `transform.Interpolate` with environment defaults, escapes, required values and
  optional scalar configuration references with cycle/depth checks.

- Absent-key `default` struct tags and `LayerDefault` provenance, with literal
  validation during manager construction.

- `codec.WithListCoercion` for scalar lists and `codec.NamedPrimitiveHook` as a
  fallback after application hooks; `azappconfig.WithJSONValues` for JSON settings.

### Changed

- The new optional `secrets/age` module requires Go 1.26 and uses the fixed
  `golang.org/x/crypto` v0.58.1-0.20261009181718-2f1f834330b2 and `x/sys` v0.49.0,
  clearing its three module-only vulnerability findings. The root stays at Go 1.25 with `golang.org/x/sys` v0.47.0;
  optional modules retain their own dependency-driven Go minimums.

- Secret resolver options share one ordered chain; the legacy single-resolver
  fallback was removed. Its unused option field remains for v1 API compatibility.

- File-only unchanged reloads skip source decoding before the pipeline. The
  decoded-layer cache retains active entries without sequential-scan thrashing,
  releases removed paths and limits admission to 512 entries / 16 MiB of source
  document sizes (not a decoded-heap limit).

- Resolver-produced plaintext is automatically masked in diagnostic `Map`, `Dump`,
  `Diff` and `Explain` views; `Get` and `Unredacted` retain plaintext access.

- The reload pipeline and stage metrics now include `defaults` after `secret`.

- Default typed hooks now accept comma-separated lists, JSON array strings,
  contiguous index maps and named numeric/boolean string inputs that previously
  failed decoding. Byte lists and custom unmarshalers keep their wire semantics.

### Fixed

- Recursive slice schemas retain array element types instead of rejecting valid arrays.
- Tagging validates the exact changelog section before creating or pushing immutable tags.

- Absent-key defaults follow the selected decoder's field names, JSON exact-name
  precedence and YAML case sensitivity; merged JSON aliases preserve explicit children.
- Manager typed hooks follow the selected bridge's input names, ignoring
  other-bridge aliases and fields tagged `yaml:"-"`; standalone plans can opt
  into strict JSON field selection with `codec.WithJSONFields()`.
- HTTP automatic codec selection rechecks changed Content-Type values even when
  the response bytes are unchanged, including polling without ETags.
- AppRole login rejects failed or oversized response reads instead of accepting
  truncated responses, and hides decoder response values while preserving error causes.
- Documentation distinguishes absent-key defaults from legacy zero-value defaults
  in the single-file guide and aligns cloud dependency/refresh/JSON settings guidance.

- Invalid `WithUnknownFields` and `WithProvenance` enum values now fail
  construction before reading sources instead of selecting undefined behavior.

- HTTP, Consul, Vault and AppRole errors hide credential-bearing URLs, response
  bodies and transport/decoder details while preserving `errors.Is`/`errors.As`.
- Vault document numbers and field references retain exact JSON numeric literals
  instead of rounding through float64.
- Typed hooks follow JSON's exact/case-insensitive field selection, convert every
  matching input key and apply direct values in decoder order; YAML stays case-sensitive.
- Generated env examples retain commas, whitespace and empty list elements via
  JSON arrays when comma-separated values would change the defaults.
- Duration schemas accept signed/fractional/zero literals, and legacy `fc`
  nanosecond defaults produce readable duration defaults in generated artifacts.
- Release notes come from the exact non-empty changelog version section;
  resource-soak CI now tests the supported Go 1.25 minimum.

- Interface-root configurations retain resolved-secret masking in Map, Dump,
  Diff and Explain; diagnostic views share the snapshot's compiled plan.
- Rollback rechecks history membership on the writer, rejecting targets evicted
  while the request was queued without changing the current snapshot.
- Notifier refreshes requested while paused return `ErrPaused`, preventing
  consumers from acknowledging updates that have not been loaded.

- Equal-value reloads publish updated resolved-secret paths so diagnostic output
  is masked after switching a plaintext value to an equivalent secret reference.
  These metadata commits advance generation/history and emit `Committed` without
  invoking value subscribers.

- File watches are registered before initial/dynamic directory reads, including
  inactive overlay matching metadata. Failed construction releases its watcher.

## [v1.5.0]

**Go 1.25 is now required by the root module.** This is a minor release because
the minimum supported Go version increased from 1.24; the public API is unchanged.

### Security

- Update dependencies to clear vulnerabilities reported by govulncheck; FastConf
  code does not call the affected functions:
  - `golang.org/x/sys` v0.44.0 (GO-2026-5024) in the root module.
  - `golang.org/x/net` v0.62.0 (GO-2026-6860, GO-2026-6866) in `cue`, notify
    `azservicebus` and `pubsub`, and providers `azappconfig`, `azblob`, `gcs`
    and `secretmanager`.
  - `golang.org/x/crypto` v0.58.1-0.20261009181718-2f1f834330b2 (GO-2026-5932,
    deprecated `openpgp`; no tagged release yet) in notify `pubsub`, `policy/opa`,
    providers `gcs` and `secretmanager`, and `validate/playground`.
  - `github.com/klauspost/compress` v1.20.2 (GO-2026-6865) in `providers/azblob`.

### Changed

- The root module and the optional modules that depend on it (`integrations/cli/pflag`,
  `integrations/log/phuslu`, `integrations/notify/sns`, providers `appconfig`,
  `parameterstore` and `s3`) now require Go 1.25; the fixed `golang.org/x/sys`
  no longer supports Go 1.24. `cmd/fastconfgen` still requires Go 1.24.

## [v1.4.0]

### Changed

- v1.4.0 establishes a new API compatibility baseline; later releases are
  checked against it. Fields of the unexported option struct, which gorelease
  reaches through `Option`, were renamed. Applications cannot name these fields
  and need no source change.
- Internal file layout and identifier names now follow each component's role.
  Runtime behavior is unchanged.

## [v1.3.0]

### Added

- `contracts.ReadAllMax` and `contracts.SafeError` for custom providers. Old
  providerutil entry points and logging internals remain compatible with v1 modules.

### Fixed

- YAML fields named `inline` retain typed hooks; only tag options enable inlining.
- Axis values cannot traverse outside their overlay directory.
- Root metadata paths are normalized for virtual filesystems, including `WithDir(".")`.
- fc range and enumeration constraints validate pointed-to scalar values.
- File-triggered reloads retain one pending refresh per directory while busy.
- Consul changes remain pending until Load succeeds, including decoding failures.
- Dotenv path conflicts resolve in file and line order, with later entries winning.
- Expanded Kubernetes metadata resolves conflicting keys in lexical key order.
- `fastconfctl diff` starts from base only when `-from` is empty.
- fastconfd exits on listen failure and shuts down on unexpected serving errors.
- Secret maps named `inline` no longer mask unrelated provenance paths.
- String schema versions no longer cause already-applied migrations to run again.
- Playground validation errors omit field values, preventing secret disclosure.
- conf.d special files cannot block discovery; files and metadata are bounded at 4 MiB.
- Discovery errors wrap `ErrDecode`; oversized files retain `ErrTooLarge`.
- fastconfd help and invalid-argument usage hide environment token values.
- fc defaults and constraints apply to promoted fields from unexported embeds.
- Routing labels preserve equals signs inside map-form keys.
- s3events logs one sanitized warning per receive outage, resetting on recovery.
- API checks distinguish candidate dependency pins from the intended minor release;
  cross-module dependency checks also inspect untracked Go files.

### Changed

- fc `min`, `max` and `oneof` dereference non-nil pointers and skip nil pointers;
  `required` continues to check the pointer itself for nil.
- An empty diff `-from` ignores environment and metadata profile defaults.
- `transform.CurrentVersion` accepts decimal integer strings with surrounding
  whitespace, all built-in signed/unsigned integer widths and integral floats.
- Playground validation messages retain field names and rules without `got=` values.
- Reflection plans share field/type primitives; tests use compiled production paths.
- Provider retry backoff and fastconfctl dump loading share one implementation each.
- Root providers use the public bounded-read helper; old internal entry points
  remain compatibility shims. Routing normalizes copied label pairs in place.

### Deprecated

- `providers/s3/s3events`: use `integrations/notify/sns` for refresh-before-ack delivery.

## [v1.2.0]

### Added

- `LoadFile[T]` loads one required file (up to 4 MiB) with unknown fields rejected.
- `source.NewFS` loads a required document from `fs.FS`, including embedded files.
- Independent AWS Parameter Store, GCS and Azure Blob provider modules accept
  application-owned SDK clients; cloud SDKs stay outside the root module.
  Parameter Store expands recursive paths; GCS/Azure cache decoded versions.
- Independent AppConfig, Azure App Configuration and GCP Secret Manager loaders
  add deployed-session, prefix/label and version/CRC32C-aware document loading.
- Independent SNS-over-SQS, Azure Service Bus and Pub/Sub notification consumers
  wait for successful refresh before acknowledgement. Examples document dedicated
  replica subscriptions, retry/dead-letter policies and periodic reconciliation.

### Changed

- `fastconfctl dump`, `diff` and `explain` mask common credential keys by default;
  pass `-unredacted` for plaintext. Diff now reuses snapshot diagnostics.
- File caches retain only the latest decoded version per path/codec. Unchanged
  file reloads avoid cloning; snapshots share compiled redaction metadata and
  lazily cache diagnostic trees. Unknown-field retries reuse encoded input.
- Examples and documentation clarify defaults, unknown fields and provider usage.
- All 20 release modules use coordinated v1.2.0 tags. Lint covers every Go
  module, including the separate benchmark module; formatting checks also cover
  build-tagged examples.

### Fixed

- `Explain` masks secret fields loaded through YAML even when `json:"-"` omits
  them from diagnostic trees or `yaml:",inline"` flattens their input paths.
- Azure/GCP cloud modules pin the HTTP/2 security fixes in `golang.org/x/net`
  v0.60.0. Azure App Configuration, Blob and Service Bus now require Go 1.26.
  Security validation uses Go 1.26.10 to include the crypto/x509 trust fix.

- Azure Blob errors hide SAS URLs and document contents while preserving
  `errors.Is`/`errors.As`. The legacy `s3events.Watch` remains best-effort;
  reliable refresh-before-ack delivery uses the new SNS integration.
- S3 and GCS loading errors hide document and transport details while preserving
  error classification. AppConfig, GCS and Azure Blob honor cancellation while
  waiting for another load to finish.
- SQS acknowledgements use a separate five-second budget within the visibility
  margin. Pub/Sub documentation now describes asynchronous acknowledgement
  reporting accurately, and secret resource selectors reject malformed paths.
- OPA uses the current SDK import path with existing Rego v0 syntax compatibility.

- TOML dumps identify the path of null array elements without duplicate error prefixes.

- `fastconfd` logs reload/dump error details and returns only a generic HTTP error.

- Diagnostic diffs resolve literal dotted map keys by path segments, preserving correct values.

- Mismatched `WithValidate` / `WithPolicy` types fail construction with both type names.

- nil `Option` and `ReloadOption` values are ignored instead of panicking.

- Provider events dropped on a full queue now schedule one compensating refresh.

## [v1.1.0]

This release establishes a new stable API baseline. The previously published
v1.0.0 Go module version remains unchanged; its immutable checksum record cannot
be rewritten.

### Added

- S3 `WithMaxBodyBytes` for configurable object limits; the default remained
  10 MiB until v1.8.0. Both constructors accepted options, with non-positive limits
  restoring the default. (The standalone S3 changelog was merged into this file in v1.8.0.)
- Built-in INI input for directory layers and document providers, with literal
  section/key names, string values and existing typed-hook conversion.
- Runnable `examples/ini` and a recipe covering syntax and strict mixed-format merging.
- Runnable basic, local multi-tenant, reload/Plan/rollback and feature rollout
  examples with complete configuration and scenario tests.
- Direct Plan, History and Pause/Resume APIs; application-owned tenant managers
  labeled with `WithTenant`, and function-based transforms and validators.
- A unified Observer interface for reload/stage events, metrics, audit and
  commit diffs, with caller-owned asynchronous delivery through `observe.Async`.

### Changed

- `.ini` files in configuration directories now participate in loading. Invalid
  INI fails the load; failed reloads retain the previous snapshot. INI support
  does not add an output format or `ini` struct tags.
- Stable constructor and type names across providers; document decoding uses
  `contracts.Decoder`, struct decoding uses `WithDecodeFormat`.
- Providers return `contracts.Snapshot`; native notifications use optional
  `contracts.Watcher`, and optional `Describe` supplies priority/watch paths.
- Snapshot diagnostics, Plan/commit diffs and sidecar output mask secrets by
  default. Plaintext views require explicit opt-in.
- Event timestamps use `At time.Time`; HTTP/SSE timestamps use RFC 3339 strings.
- Struct defaults always apply, unknown fields warn by default, and negative
  history capacities fail construction.
- Root requires Go 1.24. Eleven discovered modules release at one version;
  optional integrations retain their own dependency and toolchain requirements.
- NATS/Redis Streams moved to examples. HTTP documents use `providers/http`;
  the unused bus and OpenFeature imitation were removed.

### Fixed

- YAML bridge hashes now use YAML encoding of the final typed value, so changes
  to fields tagged `json:"-"` publish snapshots and notify subscribers. JSON
  diagnostic views still omit those fields; custom marshalers must be deterministic.
- Consul KV queries respect directory boundaries, and both KV and Blob decoding
  reject sibling prefixes while Blob preserves exact-key documents.
- `render.HTTPGet` documentation now matches its 10-second request timeout.
- Axis/source precedence, keyed-list merging, file-watch refresh and source
  ownership now preserve deterministic layer ordering and isolated snapshots.
- Reload cancellation, shutdown and failed validation preserve the last good
  snapshot; bounded queues prevent slow consumers from blocking error delivery.
- Secret provenance masks historical/container values; JSON Patch rejects invalid
  operations without mutating input. HTTP readers reject redirects by default
  and bound document sizes.
- Typed hooks handle recursive/container fields and URL assignment. File caches
  respect user hooks and codec-registry changes; read paths remain allocation-free.
- Render serialization, async observer shutdown, routing index bounds and
  generated Go identifier collisions are covered by regression tests.

## [v0.18.0] — 2026-05-19

First public release.

### Breaking changes (import path migration)

Three sub-module paths have changed. Update your `go.mod` and import statements:

| Old import path | New import path |
|---|---|
| `github.com/fastabc/fastconf/policy/cue` | `github.com/fastabc/fastconf/cue/policy` |
| `github.com/fastabc/fastconf/validate/cue/cuelang` | `github.com/fastabc/fastconf/cue/cuelang` |
| `github.com/fastabc/fastconf/providers/s3events` | `github.com/fastabc/fastconf/providers/s3/s3events` |

The `cue/` top-level module (`github.com/fastabc/fastconf/cue`) replaces the two former
CUE sub-modules (`policy/cue` and `validate/cue/cuelang`), merging them under a single
shared `cuelang.org/go` runtime. `providers/s3events` is now a subpackage of `providers/s3`
(same `go get github.com/fastabc/fastconf/providers/s3@latest` install).

### Breaking changes (API)

- **Bucketed options:** 11 flat `With*` setters replaced by
  `WithProfile(ProfileOptions{…})`, `WithWatch(WatchOptions{…})`, and
  `WithCoalesce(CoalesceOptions{…})`. The old names are deleted.
- **`WithDefaulterFunc` → `WithDefaults`.**
- **`Sub` → `Extract`.**
- **`State[T].Diff` now returns `[]DiffEntry`.** Use
  `fastconf.FormatDiff(entries)` to get the previous `[]string` line list.
- **`provider.NewCLIChanged` removed.** Use `provider.NewCLI`.
- **`OverlayAxis`, `Transformer`, `MigrationApplier`, `MigrationFunc`,
  `CodecBridge` are now root-native types.** Field names are
  unchanged; existing struct literals compile without modification.

## [v0.15.0] — 2026-05-16

First numbered pre-public release.

### Reload pipeline

- **`Reload(ctx)` now threads the caller's ctx through the running
  pipeline.** A timeout / cancellation actually aborts slow
  `provider.Load`, secret resolvers, and transformers — `ctx.Err()` is
  returned raw (no `ErrDecode` wrapping) so `errors.Is(err,
  context.DeadlineExceeded)` works. fsnotify / provider-watcher
  triggers continue to use `context.Background()`.
- Failure-safe contract unchanged: a cancelled reload preserves the
  previous `*State[T]`, does not advance `Generation`, and publishes
  the ctx error on `Errors()`.

### DiffReporter backpressure

- Per-reporter bounded queue + dedicated worker goroutine replaces the
  prior unbounded `go func()` fan-out. Queue-full → drop +
  `MetricsSink.EventDropped("diff-reporter:<idx>")`.
- New `WithDiffReporterQueueCap(n int)` Option (default 64).
- New optional `DiffReporterMetricsSink` extension interface —
  framework samples `(depth, capacity)` after every enqueue so a
  Prometheus gauge can show how close each reporter is to its drop
  threshold.

### Provider-by-name registry

- New `*ProviderRegistry` type + `NewProviderRegistry()` constructor +
  `WithProviderRegistry(r)` Option. Lookup order: Manager-local →
  process-wide default. Lets multi-tenant tests and sub-systems
  isolate factories without mutating global state.
- `WithProviderByName` resolution is now deferred to after every
  Option has applied, so `WithProviderRegistry` may appear in any
  order relative to it. Existing zero-config `RegisterProviderFactory`
  callers are unaffected.

### State / API hygiene

- `State.MarshalYAML(redactor)` honours the redactor — secret-marked
  fields are properly masked in the YAML output when a non-nil
  redactor is supplied. (Previously the parameter was reserved /
  ignored.)
- `State.Redacted` / `Origins` / `Explain` / `Lookup` now tolerate a
  nil receiver the same way `Diff` / `MarshalYAML` / `Introspect`
  already did. Pinned by `TestState_NilSafety`.

### Provider defaults

- `providers/consul`: no longer uses `http.DefaultClient` (blocking
  queries up to 5 m are incompatible with a shared global client).
  Default client is an isolated `&http.Client{}` governed by ctx;
  configure transport-level limits via `WithClient` when needed.
- `providers/vault` (`AppRoleAuth` fallback): same treatment — replaces
  `http.DefaultClient` with an isolated `&http.Client{Timeout: 10s}`
  matching the main vault default. New cookbook page:
  `docs/cookbook/provider-timeouts.md`.
