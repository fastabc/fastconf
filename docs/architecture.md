# Architecture

This page maps responsibilities in the current checkout. The
[runtime contract](design/spec.md) defines observable behavior; exported Go
comments define API signatures. Prefer those sources over a copied function
inventory when changing implementation files.

## Package boundaries

| Location | Responsibility |
|---|---|
| Root `fastconf` package | `LoadFile`, `Load`, `New`, Manager lifecycle, serialized reload/Plan/rollback and immutable snapshots |
| [`contracts/`](../contracts) | Pure provider, watcher, notifier, decoder and generator interfaces and constants |
| [`providers/support/`](../providers/support) | Shared public provider helpers only: bounded reads (`ReadAllMax`), sanitized errors (`SafeError`), and cancelable serialization (`LoadGate`, `NewLoadGate`) |
| [`codec/`](../codec) | Document decoders, registry and typed hooks |
| [`confmap/`](../confmap) | Merge, patch, paths, cloning and coercion |
| [`transform/`](../transform) | Raw-tree transformations and schema migration chains |
| [`schema/`](../schema) | JSON Schema, annotated YAML and env examples from struct metadata |
| [`providers/`](../providers) | File, env, flag, label and remote sources; remote cloud sources are separate modules |
| [`secrets/age/`](../secrets/age) | Independent age decryption adapter; no root module dependency |
| [`policy/`](../policy), [`cue/`](../cue), [`validate/`](../validate) | Policies and optional validation backends |
| [`observe/`](../observe), [`observability/`](../observability) | Event composition and optional telemetry backends |
| [`feature/`](../feature) | Configuration-backed feature rule evaluation |
| [`integrations/`](../integrations) | Rendering, CLI, logging and cloud notification adapters |
| [`internal/`](../internal) | Private scanning, watching, coalescing, metadata, provenance, secret and shared utilities |
| [`cmd/`](../cmd) | `fastconfctl`, `fastconfd` and `fastconfgen` (separate module, same coordinated release version) |
| [`examples/`](../examples) | Complete programs, fixtures and transport reference implementations |
| [`tests/`](../tests) | Public API integration scenarios and resource soak |
| [`tools/`](../tools) | Repository checks and discovered module inventory |

Keep `Manager[T]` and `State[T]` in the root package: they share private state
and the writer lifecycle. Reusable algorithms belong in domain packages or
`internal/`; choose boundaries by responsibility, not file size. Preserve
exported import paths. Add a module only when dependency isolation requires it.
The [extensions guide](getting-started/extensions.md) lists optional adapters;
`make module-matrix` lists the committed manifests, roles and Go minimums.

## Runtime responsibilities

| Concern | Source entry points |
|---|---|
| Public entry points and options | [`manager.go`](../manager.go), [`options.go`](../options.go), [`errors.go`](../errors.go) |
| File discovery, source assembly and caching | [`assemble.go`](../assemble.go), [`internal/scan/`](../internal/scan) |
| Writer, reload, pipeline and decoding | [`reload.go`](../reload.go), [`pipeline.go`](../pipeline.go) |
| Encoding, decode bridge and canonical hashing | [`encoding.go`](../encoding.go) |
| Snapshots, provenance and diagnostics | [`state.go`](../state.go), [`diagnostics.go`](../diagnostics.go) |
| Preview and recovery | [`plan.go`](../plan.go), [`history.go`](../history.go) |
| File/provider watches, notifiers and reconciliation | [`watch.go`](../watch.go) |
| Lifecycle events, tracing and subscribers | [`observe.go`](../observe.go) |

Initialization loads synchronously. Only `New` starts the writer, configured
watchers, notifiers and periodic reconciliation; later reloads, plans and
rollbacks use that writer. Reload and Plan share assembly and pipeline stages.
After evaluation, a single optional host applier activates the candidate before publication
in `New`, reload and rollback. Plan and one-shot loads skip activation.
Publication updates the snapshot, retains
enabled history and emits commit events; value changes also invoke subscribers.
Equal-value commits that update resolved-secret paths skip value subscribers.
Watchers, notifier refreshes and reconciliation enqueue work instead of modifying
snapshots directly.

The writer owns layer caches, merge metadata and the input fingerprint.
Readers load the snapshot atomically. Subscription registration has a separate
mutex; callbacks run after releasing it. Callback and cancellation limits are
specified in the [runtime contract](design/spec.md#reads-and-writes).

## Dependency direction

```text
fastconf -> contracts, providers/support, codec, confmap, policy, internal/*
providers/support -> contracts
codec -> contracts
transform -> confmap
providers/* (root module) -> contracts, providers/support, codec, confmap, internal/*
independent cloud provider modules -> contracts, providers/support, codec, confmap
observe -> fastconf
```

The root does not import `observe`: applications compose observers and pass
them to options. Domain packages can be used without a manager where their
interfaces permit. Go enforces import cycles and `internal` access boundaries;
optional external dependencies stay in their adapter modules.

## Cross-module internal boundaries

Submodules must use public packages rather than root-module `internal/`
packages. `make deps-check` enforces this boundary, allowing only
each module's own internal packages. Shared logging adapter helpers live in
the public `integrations/log/slogbridge` package. `providers/support` exports only the bounded read, safe error and load gate shared across module boundaries. Transport construction, polling and retry state, event delivery, env helpers and stream caches are private. Applications inject clients via the provider-specific `Doer` interfaces, not a shared transport abstraction.

The `contracts` package restricts direct imports and function declarations in
non-test files. Its only package-level function, `Describe`, dispatches to the
optional `Describer` interface and returns zero metadata when absent. Keep
provider I/O and runtime helpers out of this package.

## Tests and checks

Place unit tests next to their implementation. Cross-package public scenarios
belong in `tests/integration/`; process-wide resource measurements belong in
`tests/soak/`. Shared internal fixtures live in `internal/testutil/`.
Executable Go API examples live in [`example_api_test.go`](../example_api_test.go).
Runnable programs keep fixtures and scenario tests in their example directories.
S3 and pflag programs use `go:build ignore` and are run explicitly with their
adapter modules; see the [example index](../examples/README.md).

| Check | Scope |
|---|---|
| `make test` | Root-module race tests, including public integration scenarios |
| `make test-workspace` | Every local module in a temporary workspace |
| `make test-all` | Modules against their declared dependencies |
| `make example` | Executable API examples, scenario tests and optional programs |
| `make check` | Formatting, dependency metadata and tooling regressions |
| `make soak` | Resource recovery under a mixed workload |

Full commands belong in [repository tooling](../tools/README.md), and benchmark
contracts in [performance notes](design/perf.md). When moving a file, update
this map and its links together; avoid reproducing individual test-name lists.
