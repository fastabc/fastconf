# Releasing FastConf

FastConf releases the root library and all independently published Go modules
at one version and one commit. Inspect module roles and Go minimums from the
committed [release-policy.json](tools/release-policy.json) and manifests via
FastRelease v0.2.0:

```sh
make module-matrix
make fastrelease-plan
```

Use `vX.Y.Z` for the root and `<directory>/vX.Y.Z` for a satellite (including
modules such as `secrets/age` and `cmd/fastconfgen` that do not depend on the
root). The benchmark module is not published; the matrix reports module minimums.

## Prepare and verify

The [Makefile](Makefile) sets the current version to `v1.11.0`. The dependency
candidate and API target both use `VERSION` by default. The [API baseline](#api-compatibility)
is pinned separately so that changing the candidate keeps the comparison base stable.

1. Update the changelog and any relevant migration notes. Add a non-empty
   `## [vX.Y.Z]` section for the exact tag, including any prerelease suffix.
   The release workflow uses that section as its Release Note and fails if it
   is missing, empty or duplicated; it never publishes the `Unreleased` section.
2. Align in-repository module requirements and the Makefile `VERSION` default to
   the release version. Update both READMEs, the docs index, runtime contract
   and install examples. Run `make docs-check deps-check` to catch stale
   version references before freezing checksums.
   Keep `BASE=v1.11.0` for this reset and subsequent
   compatibility checks until advancing to a newer stable baseline. Do not
   commit local `replace` directives or synthetic checksums in release modules.
   The standalone benchmark module is excluded from release inventory.
3. Run the checks against the final source, then merge the reviewed release
   commit before tagging. The commands below assume step 2 has aligned pins
   for the v1.11.0 candidate checkout; substitute the actual candidate version.

```sh
export GOPROXY=direct
go version  # use Go 1.27.5 (the CI toolchain) or a newer patched release from PATH
export GOTOOLCHAIN=local
make tidy VERSION=v1.11.0
make check VERSION=v1.11.0
make lint VERSION=v1.11.0
make test-workspace
make test-candidate VERSION=v1.11.0
make api-check API_VERSION=v1.11.0
VERSION=v1.11.0 python3 tools/fc.py candidate -- vuln
```

Tidy uses the isolated candidate proxy for internal dependencies at `VERSION`,
so these checks work before tags are published. It checks `go.mod` and external
or older-version checksums, while excluding exact candidate-version checksums
from comparison. The write command never copies synthetic checksums to the
source checkout. Before tagging, prepare canonical checksums from the signed
source commit as described [below](#tagging).

`test-workspace` tests all modules against local source. `test-candidate` serves
that source through a temporary file proxy with `GOWORK=off`, a fresh module
cache and no replacements. Candidate archives, checksums and temporary Git
commits remain in its disposable checkout. This verifies a source combination
without publishing it. To test one candidate module:

```sh
make test-candidate MODULES=providers/s3 VERSION=v1.11.0
```

After publication, `make test-all` checks independent resolution of the published
module requirements against the recorded checksums. Personal
`go.work` files do not affect these independent tests.

## API compatibility

`api-check` delegates to `fastrelease api-check` (v0.2.0), which compares
committed SDK source trees concurrently via pinned upstream
[apidiff](https://pkg.go.dev/golang.org/x/exp/cmd/apidiff) with offline
same-repository dependency resolution. Patch releases preserve the public API;
compatible additions require a minor release. Breaking changes normally require
a new major module path and migration notes. The deliberate v1 baseline resets
are documented below. Tests and review must also cover
behavioral changes.
`BASE=none` skips compatibility comparison. The v1.1.0 release deliberately
establishes a new baseline because public v1.0.0 proxy content conflicts with its
immutable checksum record. The v1.4.0 release establishes another baseline:
fields of the unexported option struct, which `gorelease` reached through
`Option`, were renamed. For v1.8.0 this repository deliberately used `BASE=none`
while removing legacy APIs. **That skips comparison with v1.7.0 and does not certify backward
compatibility.** See the [v1.8.0 migration checklist](docs/cookbook/migration-v1.md#upgrading-from-v170-to-v180)
before changing dependency pins. Public users following normal Go semantic
versioning should not treat v1.8.0 as a drop-in minor upgrade.

### v1.11.0 baseline reset

v1.11.0 deliberately removes two exported functions on the existing v1 module
path. Update callers using the [migration guide](docs/cookbook/migration-v1.md#upgrading-from-v1100-to-v1110).
The default API base and target are both `v1.11.0`. While preparing that exact
release without a local root tag, the default check reports a skipped
comparison. This does not certify compatibility with v1.10.0. Once the tag
exists, the release workflow and subsequent checks use the tagged API.

An explicit `BASE` or a different API target always uses the normal comparison
unless the caller requests `BASE=none`. To inspect the two intentional removals
before tagging, run the following on the frozen candidate. Expect a nonzero
exit and review the report for any additional incompatible changes.

```sh
make api-check BASE=v1.10.0 API_VERSION=v1.11.0
```

After tagging, verify the new baseline with
`make api-check BASE=v1.11.0 API_VERSION=v1.11.0`. For later releases, set
`API_VERSION` to the candidate version and keep the previous stable tag as
`BASE`.

Pass `API_PREFETCH=1` on a cold module cache (as CI and the release workflow do)
to warm external baseline and candidate dependencies via `fastrelease prefetch`
before running the offline diff. For fast local iteration when satellites only
bumped the root version pin, pass `API_SKIP_PIN_ONLY=1` (explicitly marked in
the JSON report scope; CI and release gates always run the full lossless check).
An explicit `VERSION` sets the API target unless `API_VERSION` overrides it.
Explicit baseline tags must be available locally (`git fetch
--tags` for a shallow checkout). Unchanged modules are skipped losslessly;
newly added SDK modules are validated as first releases, while removing a
published SDK or changing its module path fails before tool execution. Source
manifests stay unchanged and no check tags are created. API checks do not
replace behavior regression tests.

## Go versions and vulnerabilities

The root module requires Go 1.25. Satellite modules declare their own minimums;
CI discovers them via `fastrelease modules --format github-matrix` and tests each at that floor. Use
`make module-matrix` rather than maintaining a separate version table.

Build and scan v1.11.0 with Go 1.27.5, the toolchain used by CI and the release
workflow, or a newer patched release. Go 1.26.10 and earlier are affected by
GO-2026-6859 in net/http. Use the patched Go executable on `PATH` with `GOTOOLCHAIN=local` for candidate
checks. When using asdf, put the directory from `asdf which go` on `PATH` before
the shims so temporary candidate checkouts use the same binary. The library
module Go minimums stay unchanged.

Run the vulnerability check before every release and record the toolchain,
database date and target platform. Require no reachable vulnerabilities in any
module; distinguish module/package-only findings from reachable calls. After
publication, `make vulnerabilities` scans independently resolved dependencies.
Historical scans do not validate a later source or dependency set.

The root-tag workflow checks out the pushed revision, verifies the satellite
tags point to that commit, and runs the same isolated-candidate scan on Linux
with CGO disabled. A scan failure, including an unavailable vulnerability
database, blocks artifact publication. The validation and build job has read
permissions only. Its artifact and commit are carried into the dependent
publish job, which verifies the commit and checksums before uploading. Because
pushing a public module tag already exposes its Go source version, the workflow
is a second gate for release assets, not a substitute for the pre-push checks.

The default scan covers the host platform. Check other release targets with a
host-built scanner; setting `GOOS` while installing the scanner would build a
binary that cannot run on the host. For the Windows root-module target:

```sh
go install golang.org/x/vuln/cmd/govulncheck@v1.8.0
python3 tools/fc.py candidate -- env GOOS=windows GOARCH=amd64 \
  "$(go env GOPATH)/bin/govulncheck" -show verbose ./...
```

## Tagging

From a clean, signed source commit, check that all proposed v1.11.0 tags are
absent locally and remotely. For this same-commit release, use FastRelease
v0.2.0 to preview the canonical checksums before running the strict check.

```sh
make fastrelease-notes VERSION=v1.11.0
make fastrelease-plan FASTRELEASE_VERSION=v1.11.0
fastrelease status --repo . --policy-path tools/release-policy.json \
  --version v1.11.0 --remote-readback
fastrelease prepare-checksums --repo . --policy-path tools/release-policy.json \
  --version v1.11.0
```

Review the proposed same-repository `go.sum` additions, apply them, and sign
the resulting commit. Rerun `prepare-checksums` on that commit and require
`ready: true`. Any further source change requires fresh checksum review.
Repeat the repository checks, plan and status on the final commit. Run the
following checks once per SDK Go floor with its exact Go executable on
`PATH` (see `make fastrelease-matrix`). All three qualification modes below
are read-only. Ordinary CI rehearses the committed **source**, never an existing
tag or a formal candidate. Qualification authenticates and binds external
dependency evidence internally; no caller-managed digest is needed.

```sh
# Ordinary branch/PR: prospective version, no claim about publication.
make fastrelease-qualify QUALIFY_MODE=source
# Before tagging: replace with the exact, still-untagged release version.
make fastrelease-check RELEASE_CHECK=1 FASTRELEASE_VERSION="$NEXT_VERSION"
make fastrelease-qualify QUALIFY_MODE=candidate FASTRELEASE_VERSION="$NEXT_VERSION"
# Only after all tags exist: verify consumers against actual published SDKs.
make fastrelease-qualify QUALIFY_MODE=published FASTRELEASE_VERSION="$RELEASED_VERSION"
```

Do not use a source rehearsal or a locally generated synthetic checksum as
formal or published evidence. The root-tag workflow blocks GitHub Release
publication until published SDK verification passes on every SDK floor.

After CI passes on the final commit and with explicit release authorization,
create signed annotated tags (`git tag -s`)
for the approved commit SHA across every module in `fastrelease plan`, verify
them with `git verify-tag`, then push the 20 satellite tags in one atomic batch
followed by the root tag alone:

```sh
# 1. Push satellite tags atomically (do not trigger the root release workflow)
git push --atomic --no-follow-tags origin <satellite-tag-refspecs...>
# 2. Push the root tag alone to trigger .github/workflows/release.yml
git push --no-follow-tags origin refs/tags/v1.11.0:refs/tags/v1.11.0
```

This ensures the release workflow starts only after satellite tags exist;
[GitHub suppresses tag push events when more than three tags are pushed at once](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#push).
If the root push fails, rerun the root push once the satellite tags are verified;
never force-retag or delete public tags. Go module versions are immutable:
deleting a Git release or tag does not erase cached archives or checksum records.
Publish a new version for changed content; see the official
[Go module publishing guidance](https://go.dev/blog/publishing-go-modules).

Only the root tag triggers `.github/workflows/release.yml`; satellite tags do
not create duplicate binary releases. Test and API checks never create tags.

## Binary distribution

Each root release builds `fastconfd`, `fastconfctl` and `fastconfgen` for
linux/amd64, linux/arm64, darwin/amd64, darwin/arm64 and windows/amd64: 15 archives
plus `SHA256SUMS`. Windows uses ZIP; other targets use tar.gz. Archives contain
the binary, LICENSE and README.md. Builds disable CGO, use `-trimpath`, and embed
the tag through `-X main.version=<tag>`.

```sh
make dist VERSION=v1.11.0
make dist-verify
```

The release workflow also runs `make fastrelease-artifacts`, which requires
exactly these 15 archives and their checksums and inspects archive members.
A custom local target matrix is supported by `make dist-verify` but is not
release proof.

Use `fastconfd -version`, `fastconfctl version`, or `fastconfgen -version` to
inspect binaries. The daemon exposes the same binary version at `GET /version`.
Release archives use the linker's explicit tag; `go install ...@vX.Y.Z` uses
Go's main-module build information. A checkout build may display a Go-generated
revision or `+dirty` suffix. The SDK also supports `dev-<revision>[-dirty]`
when only FastConf's own VCS metadata is available; with neither it shows `dev`.
Applications embedding the library can call `fastconf.Version()` to read the
linked FastConf module version (not the application's own version). Do not
hardcode the release tag in a library version constant.

`make dist-clean` removes build artifacts. Extend the matrix with
`make dist EXTRA_TARGETS="freebsd/amd64 linux/386"`.
