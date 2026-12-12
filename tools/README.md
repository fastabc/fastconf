# Repository tooling

Run `make` targets from the repository root. Scripts resolve the root from their
own location and support Bash 3.2 or newer. Checks use `GOWORK=off` and read-only
dependencies; workspace tests create and remove their own temporary workspace.
No command publishes a release unless `tag-release.sh --push` is explicitly used.
Pushing a root version tag starts the release workflow.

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
| `make test-tools` | Run the Shell and Python regression suites under `tools/tests/` |
| `make tools-check` | Lint shell scripts (including tests) with ShellCheck and GitHub Actions workflows with actionlint |
| `make bench` / `make bench-guard` | Benchmarks / hot-read budget |
| `make cover` / `make example` | Root coverage / godoc, scenario tests and optional provider/notifier programs |
| `make soak` | 10-second resource soak test; `FASTCONF_SOAK_DURATION=5m` for an extended run |
| `make tidy` | Update dependency metadata in the root and all submodules, including benchmarks |
| `make tidy-check` | Tidy the same modules in isolation; report metadata drift without editing source files |
| `make module-matrix` | CI JSON from discovered submodule Go floors |

`make check` includes `make test-tools`. To run a single suite, use
`bash tools/tests/modules-test.sh` or `python3 tools/tests/test_tools.py ReleaseNotesTest`.
The published-baseline negative test has a separate command under [Release validation](#release-validation).

Use `MODULES=". cue"` with `test-all`, `test-workspace`, `test-candidate`, `lint`, `tidy` or `tidy-check` to
select modules. `bash tools/modules.sh exec COMMAND ...` runs a command from the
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
selected module prevents all writeback. Before publication, candidate checksums
may be absent; after publication, ordinary `GOWORK=off go mod tidy` in each module
can record the published checksums.

Use Go 1.26+ for the full inventory. For a release, align the internal requirements
and the Makefile `VERSION` default, or pass the release version
explicitly to `make tidy`, `make check` and `make api-check`. Checks may download dependencies but do not
rewrite source `go.mod` or `go.sum` files.

`bash tools/check-repo.sh docs` validates local file links in tracked and
unignored Markdown, skipping fenced/inline code and external URLs. It checks file
existence and approximates local heading anchors. Renderer differences and
translation equivalence still need review.
Pass explicit Markdown paths to `python3 tools/check-doc-links.py PATH ...`
to include local ignored plans.

`bash tools/profile-reload.sh OUTPUT_DIRECTORY` records benchmarks and profiles.
`MAX_NS_PER_OP`, `MAX_ALLOCS` and `BENCH_TIME` configure the benchmark guard.

## Release validation

`VERSION` defaults to `v1.8.0`. Candidate checks copy current tracked and unignored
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
- `make api-check`: compare APIs against the published `BASE=v1.8.0`, targeting
  `API_VERSION` (defaults to `VERSION`). `VERSION=v1.8.0` identifies the
  in-repository dependency pins served by the disposable candidate proxy.
  Set `API_VERSION` to the intended release for other comparisons; a patch target
  still rejects additions and a minor target still rejects incompatible changes.
  Use `BASE=none` only when intentionally establishing a new stable API baseline:
  v1.1.0 does so because public v1.0.0 proxy content conflicts with its immutable
  checksum record, v1.4.0 because option fields reached through `Option` were
  renamed, and v1.8.0 for its legacy shim removal and option API cleanup. Advance
  the baseline after each stable release.
- `make vulnerabilities`: scan declared dependencies with pinned govulncheck.
- `python3 tools/release-notes.py vX.Y.Z`: preview the exact changelog section
  used as the GitHub Release Note; missing, empty or duplicate versions fail.
- `bash tools/check-candidate.sh make vulnerabilities`: scan candidate dependencies.
- `bash tools/tag-release.sh vX.Y.Z --dry-run`: validate and list coordinated tags.
- `bash tools/tag-release.sh vX.Y.Z [--push]`: create immutable annotated tags;
  `--push` sends satellite tags atomically to origin, then sends the root tag
  alone to trigger the release workflow. A failed second push can be retried.
  Requires a clean checkout; see [release ordering](../RELEASING.md#tagging).

## Distribution

`make dist VERSION=vX.Y.Z` builds fastconfd, fastconfctl and fastconfgen for Linux
and macOS (amd64/arm64) and Windows (amd64). It requires Go, tar and zip; checksums
use sha256sum or shasum. Builds disable CGO and embed the version.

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

CI compares the Makefile candidate (currently `VERSION=v1.8.0`) against `BASE=v1.8.0`.
Removing a published module or changing its module path fails the check. API checks use a reserved prerelease of the next patch (`v1.8.1-api-check`), or
append `.api-check` to an existing prerelease. The disposable candidate's archives
and internal dependency pins use this version; `API_VERSION` is converted
independently by the same rule before invoking gorelease. This keeps the published
baseline separate from the candidate, allows reruns after publication even with
an explicit API target, and preserves major/minor compatibility rules.
No release or tag is created.
Use a locally available stable tag, not `latest`; the bare API scripts require
an explicit `BASE`. Baseline download failures fail the check; never use `BASE=none` as a fallback.

`make api-check-negative` runs the same gate in an isolated candidate checkout
with one root export and one pflag export removed. It requires both specific
removal diagnostics from the published baseline, not just a command failure.
This optional negative control does not replace a successful `make api-check`.

The isolated [comparison project](../benchmarks/compare/README.md) pins competitor
dependencies outside the runtime/release modules. Run its tests separately.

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
