# Examples

Run the following complete programs from the repository root with Go 1.25+.
These programs need no external services or credentials and follow the current
checkout. `single-file` and `fs` use APIs added in v1.2.0. The linked READMEs
provide source/fixture links, expected output and verification commands.

## v1.9.0 upgrade checks

Run these focused tests from the repository root before installing the new
module tags. They exercise local fixtures, not cloud services.

| Behavior to verify | Command |
|---|---|
| Over-budget interpolation preserves the live snapshot | `go test -count=1 ./tests/integration -run '^TestInterpolateBudgetBlocksReload$'` |
| Invalid provider flags and explicit env prefixes | `go test -count=1 ./cmd/internal/cli -run '^Test(ProviderFlagsRejectInvalidSpecs\|EnvProvider_AcceptsPrefixJSON)$'` |
| Second YAML document and key collision rejection | `go -C cmd/fastconfgen test -count=1 -run '^Test(DecodeSingleYAML_RejectsSecondDocument\|NormalizeYAMLValue_RejectsCollidingKeys)$'` |
| Observer isolation and direct panic handling | `go test -count=1 ./observe -run '^TestMulti_(IsolatesChildPanic\|PreservesDirectPanic)$'` |

See the [v1.9.0 checklist](../docs/cookbook/migration-v1.md#upgrading-from-v180-to-v190)
for the corresponding application and CLI changes.

## v1.8.0 upgrade checks

Run these offline examples and tests in this checkout. The optional S3 example
uses the local adapter and an in-process SDK endpoint, not a cloud account.

| Behavior to verify | Command from the repository root |
|---|---|
| Policy constructor, rejection, `Plan`, and context-aware history rollback | `go run ./examples/reload` |
| Deadline while a writer is busy | `go test . -run '^ExampleHistory_Rollback_timeout$' -v` |
| Ordered resolver composition, masking, failed rotation | `go run ./examples/secrets` |
| Single-file load from an `fs.FS` without an OS file | `go test ./tests/integration -run '^TestLoadFileRespectsWithFS$' -v` |
| S3 constructor with an application-owned client | `python3 tools/fc.py modules exec go -C providers/s3 run ../../examples/s3/main.go` |

For v1.7.0's trigger and polling contracts, run `go test . -run '^TestReloadTrigger'`
and `go test ./providers/http ./providers/vault -run 'ReportsPollFailureTransitions'`.
See the [v1.8.0 checklist](../docs/cookbook/migration-v1.md#upgrading-from-v170-to-v180)
for changes to custom hooks, sinks, and provider implementations.

## Features introduced in v1.6.0

These examples exercise features introduced in v1.6.0 against the current checkout. Optional modules are
validated against local sources through the temporary workspace commands below.

| Feature / API | Runnable example |
| --- | --- |
| Absent-key `default` tags, `LayerDefault`, explicit false/zero preservation | [config-processing](config-processing/README.md) |
| Comma lists, JSON array strings, contiguous index maps, named scalar conversion | [config-processing](config-processing/README.md) |
| `transform.Interpolate`: environment fallback/required/escape and scalar references | [config-processing](config-processing/README.md) |
| `WithSecretResolver`, `PrefixSecretResolver`, automatic diagnostic redaction and rotation | [secrets](secrets/README.md) |
| Vault KV v2 `NewResolver`, application-owned client | [secrets](secrets/README.md) |
| `age.NewDecrypter`, real age round trip and masked output | [age](age/README.md) (optional module) |
| `contracts.Notifier`, `WithNotifier`, restart, refresh-before-ACK, `ErrPaused` | [cloud-reload](cloud-reload/README.md) |
| `WithResync`, missed-notification recovery and worker shutdown | [cloud-reload](cloud-reload/README.md) |
| `schema.JSONSchema`, `ExampleYAML`, `ExampleEnv`, `desc` metadata | [schema](schema/README.md) |
| `azappconfig.WithJSONValues` and typed object loading | [azappconfig](azappconfig/README.md) (optional module) |
| `PlanResult.Err`, validation/policy rejection and expired rollback targets | [reload](reload/README.md) |

The decoded-file cache and pre-read watch registration are internal optimizations;
their boundary and concurrency regressions are covered by root tests rather than
new application APIs. The existing [dynamic](dynamic/README.md) example exercises
file-watch usage.

## Loading and source conversion

| Example | Demonstrates | Command |
|---|---|---|
| [single-file](single-file/README.md) | One YAML file, strict keys, startup validation | `go run ./examples/single-file` |
| [fs](fs/README.md) | One embedded YAML document through `source.NewFS`, typed loading and validation | `go run ./examples/fs` |
| [dynamic](dynamic/README.md) | File watching, rejection and shutdown | `go run ./examples/dynamic` |
| [basic](basic/README.md) | Typed layering, keyed lists, JSON Patch, env overrides and validation | `go run ./examples/basic` |
| [schema](schema/README.md) | JSON Schema, annotated YAML and env from a struct (v1.6.0) | `go run ./examples/schema` |
| [config-processing](config-processing/README.md) | Defaults, provenance, interpolation and typed KV values | `go run ./examples/config-processing` |
| [ini](ini/README.md) | INI base/prod layering, typed scalars and preservation of leading zeros | `go run ./examples/ini` |

## Runtime changes and application behavior

| Example | Demonstrates | Command |
|---|---|---|
| [tenant](tenant/README.md) | Editable local files, shared defaults, isolated tenant files/env, redaction and failed reload isolation | `go run ./examples/tenant` |
| [resource-update](resource-update/README.md) | Bounded updates, failed connection retention and draining | `go run ./examples/resource-update` |
| [reload](reload/README.md) | Local file changes, Plan findings, rejection, commit and history rollback | `go run ./examples/reload` |
| [secrets](secrets/README.md) | Resolver chains, Vault KV v2, safe diagnostics and failed rotation retention | `go run ./examples/secrets` |
| [features](features/README.md) | Ordered targeting, deterministic 30% rollout and fallbacks | `go run ./examples/features` |
| [cloud-reload](cloud-reload/README.md) | Missed-notification recovery, periodic reload and consumer supervision | `go run ./examples/cloud-reload` |

```sh
export GOPROXY=direct
FC_EXAMPLE_SERVER_PORT=9090 go run ./examples/basic
FC_TENANT_A_DATABASE_POOL=12 go run ./examples/tenant
go test -race ./examples/...
```

`basic`, `features` and `fs` embed YAML; `ini` embeds INI. `single-file`, `dynamic`
and `tenant` read local files; `reload` writes only to a temporary directory.
Use copies for watch/edit exercises and wait for each observed update before
writing the next one; filesystem coalescing can combine rapid writes.

## Executable API examples

Core API examples live in [example_api_test.go](../example_api_test.go).
Run them with `go test . -run '^Example' -v` from the repository root:

| Example | Demonstrates |
| --- | --- |
| `ExampleNew` / `ExampleLoad_profiles` | Live typed reads and one-shot profile overlay loading |
| `ExampleWithProvider` | Inline documents combined with a structured provider |
| `ExampleSubscribe` / `ExampleManager_Errors` | Change callbacks and reload failures |
| `ExampleManager_Plan` / `ExampleHistory_Rollback` | Preview and recovery |

## Transport reference implementations

[NATS](nats/README.md) and [Redis Streams](redisstream/README.md) are packages
with transport tests, rather than standalone commands. Copy and adapt them to
connect a real client. Their tests run with `go test ./examples/...`.

## Optional integration programs

The optional integration examples below use their adapter module's dependencies.
Run the commands from the repository root:

| Example | Demonstrates | Command |
| --- | --- | --- |
| [pflag](pflag/README.md) | Typed CLI precedence, omitted defaults and explicit false | `go -C integrations/cli/pflag run ../../../examples/pflag/main.go` |
| [s3](s3/README.md) | Load and validate typed YAML from a local S3-compatible endpoint | `go -C providers/s3 run ../../examples/s3/main.go` |
| [parameterstore](parameterstore/README.md) | Load two SSM pages into a nested string-valued tree | `go -C providers/parameterstore run ../../examples/parameterstore/main.go` |
| [gcs](gcs/README.md) | Load YAML and reuse a decoded generation | `go -C providers/gcs run ../../examples/gcs/main.go` |
| [azblob](azblob/README.md) | Load YAML and reuse cached data on HTTP 304 | `go -C providers/azblob run ../../examples/azblob/main.go` |
| [appconfig](appconfig/README.md) | Data API session and poll-interval cache | `go -C providers/appconfig run ../../examples/appconfig/main.go` |
| [azappconfig](azappconfig/README.md) | Prefix/label selection, JSON settings and typed loading | `go -C providers/azappconfig run ../../examples/azappconfig/main.go` |
| [age](age/README.md) | Local age field decryption with an ephemeral identity | `python3 tools/fc.py modules exec go -C secrets/age run ../../examples/age/main.go` |
| [secretmanager](secretmanager/README.md) | Resolve a version and verify CRC32C without printing secrets | `go -C providers/secretmanager run ../../examples/secretmanager/main.go` |
| [sns](sns/README.md) | SNS/S3 notification and Manager reload before SQS ACK | `go -C integrations/notify/sns run ../../../examples/sns/main.go` |
| [azservicebus](azservicebus/README.md) | Event Grid filtering and refresh before Complete | `go -C integrations/notify/azservicebus run ../../../examples/azservicebus/main.go` |
| [pubsub](pubsub/README.md) | Real Pub/Sub v2 SDK with local gRPC delivery and ACK | `go -C integrations/notify/pubsub run ../../../examples/pubsub/main.go` |

These optional programs use `//go:build ignore` so root tests and `go mod tidy`
keep SDK dependencies isolated. `make example` explicitly runs them in a
temporary workspace against the local adapter modules; naming `main.go` bypasses
the build constraint. No cloud account, external service or real credentials are
needed. Expected output is listed in each README. Cloud examples other than S3
were added in v1.2.0; use each module's `go.mod` for its minimum Go version.

The adapter manifests select their declared root dependency. For validation
against this checkout, use the temporary workspace commands below; `make example`
runs these same optional programs:

```sh
export GOPROXY=direct
python3 tools/fc.py modules exec go -C integrations/cli/pflag run ../../../examples/pflag/main.go
python3 tools/fc.py modules exec go -C providers/s3 run ../../examples/s3/main.go
python3 tools/fc.py modules exec go -C providers/parameterstore run ../../examples/parameterstore/main.go
python3 tools/fc.py modules exec go -C providers/gcs run ../../examples/gcs/main.go
python3 tools/fc.py modules exec go -C providers/azblob run ../../examples/azblob/main.go
```

Run the complete local validation suite with `GOPROXY=direct make example`.
For race checks use `GOPROXY=direct go test -race ./examples/...`; optional
programs run through `make example` because their build constraints isolate SDK
dependencies. The interactive dynamic example is verified by its watcher tests.
