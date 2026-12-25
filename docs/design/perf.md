# Performance Notes

## Read-path contract

`Manager.Get()` returns a pointer to the published typed configuration
in O(1), without locks or allocation. Treat the pointer and everything reachable
through it as read-only. A `Map()` view, in contrast, is a detached copy.

`make bench-guard` runs the public [BenchmarkGet](../../bench_public_test.go)
with a default budget of **5 ns/op and 0 allocs/op**. It checks every returned
sample and fails on missing or invalid metrics; it does not gate reloads, B/op,
or tail latency. The [CI job](../../.github/workflows/ci.yml) runs on Ubuntu
with Go 1.26.x. The local release check below used a different toolchain.
`BENCH_TIME`, `MAX_NS_PER_OP` and `MAX_ALLOCS` override the defaults.

## v1.9.0 candidate measurements (2026-12-12)

FastConf `1cf91e83790657e7f7798aa046b7ffe3a62e7166`, Apple M5 Pro,
darwin/arm64, Go 1.27.5, CGO=1, GOMAXPROCS=4, GOGC=100, default JSON,
no race instrumentation. These are medians of five 200 ms runs on a shared
development machine. The separate default `make bench-guard` run passed at
0.3245 ns/op, 0 B/op, 0 allocs/op. Sub-nanosecond numbers measure tight-loop
throughput, not a request's latency or an SLO.

| Benchmark | ns/op | B/op | allocs/op |
| --- | ---: | ---: | ---: |
| `Get` | 0.3146 | 0 | 0 |
| `GetWarmState` | 0.2293 | 0 | 0 |
| `ReloadNoop` | 2,603 | 2,824 | 31 |
| `ReloadCommitSmall` | 8,310 | 7,208 | 116 |
| `ReloadLarge` | 141,921 | 208,920 | 1,320 |
| `ReloadLargeIncremental` | 362,254 | 445,539 | 4,455 |
| `ReloadWide` | 3,254,855 | 2,413,213 | 32,154 |
| `StateMapCold` | 1,336 | 2,698 | 33 |
| `ReloadCacheBoundary/layers=512/full=false` | 289,825 | 421,785 | 2,602 |
| `ReloadCacheBoundary/layers=513/full=false` | 300,392 | 421,938 | 2,607 |
| `ReloadCacheBoundary/layers=512/full=true` | 709,761 | 836,069 | 8,829 |
| `ReloadCacheBoundary/layers=513/full=true` | 702,576 | 846,784 | 8,897 |
| `Deep_Wide/Strict=false` | 201,605 | 0 | 0 |
| `Deep_Wide/Strict=true` | 200,310 | 0 | 0 |
| `Interpolate/1000Keys/0Placeholders` | 12,473 | 0 | 0 |
| `Interpolate/1000Keys/50Placeholders` | 21,881 | 10,147 | 209 |

The table omits the `Benchmark` prefix. In the [root fixtures](../../bench_test.go)
and [public API fixtures](../../bench_public_test.go), `ReloadNoop` and
`ReloadLarge` use unchanged in-memory files; the latter has 256 layers and can
skip the pipeline. `ReloadLargeIncremental` replaces one of those layers and
checks that every change publishes. `ReloadCommitSmall` alternates an override.
`ReloadWide` loads a single provider with 100 × 100 integer leaves. It requires
the pipeline, not a merge of two overlapping trees. `StateMapCold` includes
constructing a fresh internal snapshot and its first diagnostic map.

For `ReloadCacheBoundary`, `full=true` adds a no-op transform that forces the
pipeline. The 513th path exceeds entry capacity, **not** a limit on loadable
files. Small differences between 512 and 513 are not a speedup claim.

### Reproduce the current snapshot

Run from the repository root at the desired commit. Keep profiling, race tests
and concurrent builds separate from timings.

```sh
export GOPROXY=direct GOWORK=off GOMAXPROCS=4 GOGC=100 GOEXPERIMENT=
git rev-parse HEAD
go version
go env GOOS GOARCH CGO_ENABLED GOFLAGS
make bench-guard
go test -mod=readonly -run '^$' \
  -bench '^Benchmark(Get|GetWarmState|ReloadNoop|ReloadCommitSmall|ReloadLarge|ReloadLargeIncremental|ReloadWide|StateMapCold|ReloadCacheBoundary|Deep_Wide|Interpolate)$' \
  -benchmem -benchtime=200ms -count=5 . ./confmap ./transform
```

`make bench` runs the broader root-module suite, not nested modules. For
CPU and memory profiles, use `go test -mod=readonly -run '^$' -bench '^BenchmarkReload' -benchtime=3s -cpuprofile cpu.pprof -memprofile heap.pprof .`
and inspect them with `go tool pprof`.

## Paired merge and interpolation measurements

To isolate the changes from `62d0648` to `1cf91e8`, we ran six pairs per
scenario in alternating order (A/B, B/A) on the same machine. Each sample
targeted 200 ms. The table shows the median of each side, not the best pair.
The four focused cases improved in all six pairs.

| Scenario | ns/op, before → after | B/op, before → after | allocs/op, before → after |
| --- | ---: | ---: | ---: |
| `Deep_Wide/Strict=false` | 325,877 → 198,926 | 240,005 → 0 | 10,000 → 0 |
| `Deep_Wide/Strict=true` | 324,974 → 201,634 | 240,000 → 0 | 10,000 → 0 |
| `Interpolate/1000Keys/0Placeholders` | 85,284 → 12,486 | 147,282 → 0 | 4,007 → 0 |
| `Interpolate/1000Keys/50Placeholders` | 95,361 → 22,323 | 154,862 → 10,149 | 4,157 → 209 |

[Deep_Wide](../../confmap/deep_bench_test.go) overwrites 100 × 100 overlapping
leaves in an existing destination. It excludes tree construction and error
formatting. [Interpolate](../../transform/interpolate_bench_test.go) scans
1,000 keys with static values or restores 50 placeholders each iteration and
resolves them via a local lookup function. Its default 16 MiB budget limits
cumulative positive growth per call, not total output size. Shorter
replacements do not replenish it.

These improvements do **not** translate into a measured end-to-end speedup:
`ReloadWide` went from 3.196 to 3.234 ms/op, with the candidate faster in
only three of six pairs. `Get` measured 0.32085 and 0.3248 ns/op respectively,
with zero allocations on both sides.

To repeat the paired run, use the environment above and export both commits
with `git archive` into separate directories. Copy only
`confmap/deep_bench_test.go` and `transform/interpolate_bench_test.go` from
the candidate into the baseline, which lacks those fixtures. The root public
benchmarks are identical. In each directory compile the three binaries:

```sh
go test -trimpath -mod=readonly -c -o deep.test ./confmap
go test -trimpath -mod=readonly -c -o interpolate.test ./transform
go test -trimpath -mod=readonly -c -o root.test .
```

For each command, run both sides before moving on to the next command.
Repeat the sequence six times, swapping the starting side after each pair:

```sh
set -- -test.run '^$' -test.benchmem -test.cpu=4 -test.benchtime=200ms
./deep.test "$@" -test.bench '^BenchmarkDeep_Wide$'
./interpolate.test "$@" -test.bench '^BenchmarkInterpolate$'
./root.test "$@" -test.bench '^Benchmark(Get|ReloadWide)$'
```

## Input fingerprint and decoded-layer cache

An eligible file-only reload still reads and hashes the input bytes. It does
not trust file timestamps. When the input fingerprint matches the accepted one,
the manager can skip decoding, merging and hashing the typed result.

The shortcut is disabled by providers, generators, overrides, transforms,
secret resolvers, custom typed hooks, validators, policies,
`StageDependentObserver` implementations that return `true` from
`RequireFullPipeline()`, `Defaulter`, or custom JSON/YAML/text encoding methods
anywhere in `T`. Passive observers (metrics, audit logs, event buses) preserve
the shortcut. Plans always run their pipeline.

Changing the bytes does not guarantee a publish. If the typed hash and sensitive
paths are unchanged, the manager can accept the new fingerprint without replacing
the active snapshot. A failed reload does not advance the accepted fingerprint.
Rollback invalidates it.

The decoded-layer cache holds at most **512 path/codec pairs** and charges up to
**16 MiB of source bytes**. This is an admission budget, not a file-size limit,
heap bound or RSS guarantee. Content hash and codec registry generation validate a hit.
Source bytes themselves are not retained. At capacity additional paths are
decoded without admission to prevent sequential scan thrashing. A successful
oversized replacement evicts the stale entry. A failed decode does not
overwrite the entry for that path and codec.

`Plan` is a preview: it can populate this cache or replace a decoded entry, but
does not publish a snapshot or prune to a live scan. The next live scan drops
preview-only paths even when the accepted input fingerprint still matches.
See [cache tests](../../cache_test.go) and [preview tests](../../plan_test.go).

## Retained memory

Snapshots lazily cache one immutable JSON tree for diagnostics. Each returned
view is detached, including custom redactor inputs. `Get` does not create
this tree. History and application-held snapshots extend its lifetime.
Managers compile immutable redaction metadata once, shared by their snapshots,
plans and history. Types without static secrets skip that traversal; configured
path rules still apply. Real JSON paths and conservatively flattened provenance
paths use separate compiled rules. Interface configurations compile runtime
type metadata when needed. `Explain` copies the origin chain; origin containers
with secret descendants are masked as a whole.

Unknown-field warnings retry decoding into a fresh target using the same
encoded bridge bytes. Both JSON and YAML retain the strict/loose decode
order; retries never reuse a partially decoded target.

The final typed value is hashed after decode/defaults whenever the pipeline
runs. Equal values still publish when resolver-sensitive paths change; these
metadata commits advance history/generation and emit Committed with an empty
value diff, without invoking subscribers. Other source/provenance-only changes
retain the previous committed snapshot when the value and sensitive paths match.
Subscriber equality avoids unnecessary value callbacks. RFC 6902 patching
works on a copy of the merged map, retaining untouched leaf types.

## Resource soak

```bash
GOWORK=off GOMAXPROCS=4 FASTCONF_SOAK_DURATION=5m \
  go test -mod=readonly -race -count=1 -timeout=10m \
  -run '^TestResourceSoak$' -v ./tests/soak
```

The soak covers reloads, plans, file caching, history, observers and shutdown.
The manual resource-soak workflow runs the platform matrix. Record actual
platform results for each candidate; earlier runs do not validate a new one.

## Reproducible comparison

The standalone [comparison project](../../benchmarks/compare/README.md) includes
equivalent validated snapshot adapters, direct struct/atomic baselines, three
fixture sizes, file/env startup, concurrent reads and separate latency samples.
Dependencies and raw reports stay outside the released modules.

## Earlier results

For the earlier toolchains and historical workloads, see
`git show 1cf91e8:docs/design/perf.md`. Compare revisions using the same
fixtures rather than subtracting unrelated historical snapshots.
