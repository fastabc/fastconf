# Repository tooling

Run Make targets from the repository root. `python3 tools/fc.py --help` lists
the underlying repository execution commands (Python 3.9+ standard library, Git
and Go). Checks ignore personal workspaces; `modules exec` and workspace tests
create and clean up a temporary one. Read-only module discovery, release
topology planning, tag status and SDK candidate checks run via `fastrelease`
([release-policy.json](release-policy.json)). Pushing a root version tag starts
the release workflow.

For local Go commands, Make targets and scripts that invoke Go, use direct
dependency downloads:

```sh
export GOPROXY=direct
```

Keep checksum verification enabled. Candidate checks prepend their temporary
`file://` proxy and then fall back to this direct setting.

## Development

| Command | Scope |
| --- | --- |
| `make build` / `make test` | Root plus fastconfgen builds / root-module race tests |
| `make test-all` | Every module against its declared dependencies |
| `make test-workspace` | Every module against the local checkout |
| `make test-candidate` | Every module through an isolated candidate proxy/cache |
| `make check` | Formatting, local Markdown file links, dependency boundaries, tidy metadata and tooling regression tests |
| `make lint` | Every module, including benchmarks, in an isolated candidate checkout; uses the Makefile-pinned golangci-lint |
| `make fmt-check` | gofmt and goimports across all Go files, including build-tagged examples |
| `make test-tools` | Exercise CLI, Go candidate, API, archive and tag-order fixtures |
| `make tools-check` | Compile Python sources in memory and run actionlint |
| `make bench` / `make bench-guard` | Benchmarks / hot-read budget |
| `make cover` / `make example` | Root coverage / godoc, scenario tests and optional provider/notifier programs |
| `make soak` | 10-second resource soak test; `FASTCONF_SOAK_DURATION=5m` for an extended run |
| `make tidy` | Update dependency metadata in the root and all submodules, including benchmarks |
| `make tidy-check` | Tidy the same modules in isolation; report metadata drift without editing source files |
| `make module-matrix` | Print module inventory and Go floors via `fastrelease modules` |
| `make fastrelease-check` | Read-only manifest check via `fastrelease` (`RELEASE_CHECK=1` / `PUBLISHED=1`) |
| `make fastrelease-plan` / `make fastrelease-status` | Preview `root-last` tag batches and tag/commit status via `fastrelease` |
| `make fastrelease-prefetch` / `make fastrelease-candidate` | Warm caches and run offline `fastrelease` candidate checks (`--match-go`) |
| `make fastrelease-verify` | Verify published tags via public Go proxy, SumDB and direct provenance |

`make check` includes `make test-tools`. To run a single suite, use
`python3 -B tools/tests/test_tools.py CommandsTest`.

Use `MODULES=". cue"` with `test-all`, `test-workspace`, `test-candidate`, `lint`, `tidy` or `tidy-check` to
select modules. `python3 tools/fc.py modules exec COMMAND ...` runs a command from the
repository root in a temporary workspace containing all modules. Module inventory
comes from tracked and unignored `go.mod` files, not a maintained list.
The inventory uses offline `go mod edit -json` to read module paths, Go floors
and requirements. Published module paths must match root path + directory.
`make deps-check` parses non-test Go files for all platforms and forbids imports
of another module's internal packages, including across nested modules. Lint and
tidy include benchmark-only modules under `benchmarks/`; tests and release inventory
exclude them. Inventory and release tools require a Git checkout; `make test` also works in source archives.

Tidy commands include benchmark modules and run in the disposable candidate
checkout with `GOWORK=off`. Internal dependencies at `VERSION` resolve through its
local proxy, including versions not yet published; other versions and external
dependencies resolve normally. Let Go decide which older checksums are still
needed instead of deleting entries by version.
`make check` includes `tidy-check`, so CI and release checks reject untidy metadata.
Checks compare all of `go.mod` and all `go.sum` entries except exact discovered
internal module paths at `VERSION`, whose generated checksums are synthetic.
`make tidy` writes the resulting real metadata back, retaining original candidate
checksums still needed and never writing synthetic checksums. A failure in any
selected module prevents all writeback. For a coordinated release, follow the
[checksum preparation steps](../RELEASING.md#tagging) before the strict check.
After publication, verify those checksums against the published modules.

Use Go 1.26+ for the full inventory. For a release, align the internal requirements
and the Makefile `VERSION` default, or pass the release version
explicitly to `make tidy`, `make check` and `make api-check`. Checks may download dependencies but do not
rewrite source `go.mod` or `go.sum` files.

`make docs-check` (`python3 -B tools/doc_links.py`) validates local file links
in tracked and unignored Markdown, skipping fenced/inline code and external URLs.
It checks file existence and approximates local heading anchors. Renderer
differences and translation equivalence still need review.
Pass explicit Markdown paths to `python3 -B tools/doc_links.py PATH ...`
to include local ignored plans.

`MAX_NS_PER_OP`, `MAX_ALLOCS` and `BENCH_TIME` configure the benchmark guard.

## Release validation

`VERSION` defaults to the value in the Makefile. Candidate checks copy current tracked and unignored
files into a disposable repository and serve that version through a local Go
module proxy. Dependencies and generated sums stay in the disposable copy.
Only checksum entries for discovered modules at the candidate version are
regenerated in that copy and its proxy archives. Third-party checksums, other
versions and the source checkout's `go.sum` files remain unchanged. This checks
local candidate content; it does not replace a version cached by public Go proxies.
Preparation explicitly downloads required internal modules at `VERSION` to record
their synthetic archive checksums. It avoids preloading unrelated transitive
archives with `go mod download all`; tests, lint and scanners fetch external
dependencies as needed and verify their checksums normally.

- `make test-candidate VERSION=vX.Y.Z`: test candidate modules.
- `make api-check`: compare APIs against the published `BASE=v1.9.0`, targeting
  `API_VERSION` (defaults to `VERSION`). `VERSION` identifies the
  in-repository dependency pins served by the disposable candidate proxy.
  Set `API_VERSION` to the intended release for other comparisons; a patch target
  still rejects additions and a minor target still rejects incompatible changes.
  Use `BASE=none` only when intentionally establishing a new stable API baseline:
  v1.1.0 does so because public v1.0.0 proxy content conflicts with its immutable
  checksum record, v1.4.0 because option fields reached through `Option` were
  renamed, and v1.8.0 for its legacy shim removal and option API cleanup. Advance
  the baseline after each stable release.
- `make vulnerabilities`: scan declared dependencies with pinned govulncheck.
- `python3 tools/fc.py release-notes vX.Y.Z`: preview the exact changelog section
  used as the GitHub Release Note; missing, empty or duplicate versions fail.
- `python3 tools/fc.py candidate -- vuln`: scan candidate dependencies.
- `make fastrelease-plan` / `make fastrelease-status`: preview coordinated
  `root-last` tag batches and remote tag state without modifying Git refs; see
  [release ordering](../RELEASING.md#tagging).

## Distribution

`make dist VERSION=vX.Y.Z` builds fastconfd, fastconfctl and fastconfgen for Linux
and macOS (amd64/arm64) and Windows (amd64). Python creates the tar/zip archives and computes
SHA-256 checksums. Builds disable CGO and embed the version.

Use `TARGETS="linux/amd64"` to replace the platform matrix or `EXTRA_TARGETS` to
extend it. `make dist-fastconfgen` archives one binary; `make
build/fastconfgen-linux-amd64` builds one target; `make
dist/fastconfgen-linux-amd64` archives it. `make dist-verify` verifies the manifest
from the last full `make dist`; only that invocation's matrix enters SHA256SUMS.
`make dist-clean` removes build and dist outputs.

CI reuses these Make targets, tests each submodule at its declared minimum Go
version and runs the root module on Linux, macOS and Windows. The release workflow
verifies that every module tag exists at the same commit, tests candidates, then
builds and publishes archives. Resource soak remains a separate manual workflow.

CI compares the Makefile candidate against `BASE=v1.9.0`.
Removing a published module or changing its module path fails the check. API checks use a reserved prerelease of the next patch (e.g. `v1.10.1-api-check` for `v1.10.0`), or
append `.api-check` to an existing prerelease. The disposable candidate's archives
and internal dependency pins use this version; `API_VERSION` is converted
independently by the same rule before invoking gorelease. This keeps the published
baseline separate from the candidate, allows reruns after publication even with
an explicit API target, and preserves major/minor compatibility rules.
No release or tag is created.
Use a locally available stable tag, not `latest`; the API subcommands require
an explicit `BASE`. Baseline download failures fail the check; never use `BASE=none` as a fallback.

The isolated [comparison project](../benchmarks/compare/README.md) pins competitor
dependencies outside the runtime/release modules. Run its tests separately.

## Read-only release gates via `fastrelease`

[release-policy.json](release-policy.json) declares the committed Go SDK/CLI/benchmark
roles, same-commit `root-last` ordering (`[20 satellite tags, vX.Y.Z]` with the
`v*` root trigger pattern) and explicit `build_only_targets` for `fastrelease`
(`--policy-path tools/release-policy.json`). GitHub Actions installs verified
`fastrelease v0.1.4` via its pinned composite action (`get.sh` + archive SHA-256).
CI uses it for module discovery, a toolchain-free `check` / `plan` / `status`
job, and isolated candidate checks at each distinct SDK Go floor declared in
`go.mod`; `.github/workflows/release.yml` uses it for published tag and
`go.sum` verification.

For independent consumers, set `FASTRELEASE_EVIDENCE` to a new file in a
private directory. `make fastrelease-prefetch` authenticates additional public
dependencies for the selected version and Go floor. Pass its report's
`evidence_sha256` to `make fastrelease-candidate` as
`FASTRELEASE_EVIDENCE_SHA256` while retaining the same file and inputs.
The candidate stays offline. See the [release commands](../RELEASING.md#tagging).

`tools/fc.py` remains responsible for workspace tests, `golangci-lint`,
`govulncheck`, `gorelease` API checks, `bench-guard`, `dist` binary archives,
and changelog `release-notes` extraction; `tools/doc_links.py` and
`tools/check-imports.go` remain standalone repository checks.

## Lint configuration

The lint command and tool version are defined in the [Makefile](../Makefile);
enabled checks live in [`.golangci.yml`](../.golangci.yml). `make lint` discovers each
module and runs independently with that shared configuration in an isolated
candidate checkout, so unpublished internal version pins resolve locally. `make fmt-check`
passes all existing tracked and unignored Go files to the same pinned formatter,
including files excluded by build tags. Both checks are read-only and run in CI.
Override `GOLANGCI_LINT` with a compatible installed binary when needed.

Review findings are point-in-time records, not a maintained inventory of current
failures.
