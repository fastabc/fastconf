# Documentation

These pages describe the current checkout, including the
[changes in v1.11.0](../CHANGELOG.md#v1110). Read the
same path at your installed tag for release-specific behavior. Commands run from the repository
root unless stated otherwise.

## Start here

| Need | Guide |
|---|---|
| Read one required file at startup | [Single file](getting-started/load.md); `LoadFile` was added in v1.2.0 |
| Load layers once | [Basic example](../examples/basic/README.md) with `Load` |
| Manage runtime updates | [Dynamic guide](getting-started/dynamic.md) with `New` |
| Add a source, validator or policy | [Extensions and optional modules](getting-started/extensions.md) |
| Run complete programs | [Examples](../examples/README.md) |
| Generate JSON Schema, YAML and env examples | [Schema and examples](cookbook/processing/schema.md); added in v1.6.0 |
| Find a task-specific recipe | [Cookbook by function](cookbook/README.md) |
| Upgrade from v0.20.0 | [Migration guide](cookbook/migration-v1.md#constructors-and-options) |
| Upgrade from v1.10.0 | [v1.11.0 API removals and activation](cookbook/migration-v1.md#upgrading-from-v1100-to-v1110) |
| Upgrade from v1.9.0 | [v1.10.0 push, merge patch and metrics APIs](cookbook/migration-v1.md#upgrading-from-v190-to-v1100) |
| Upgrade from v1.8.0 | [v1.9.0 input and CLI checks](cookbook/migration-v1.md#upgrading-from-v180-to-v190) |
| Upgrade from v1.7.0 | [v1.8.0 breaking changes and migration checklist](cookbook/migration-v1.md#upgrading-from-v170-to-v180) |
| Upgrade from v1.6.0 | [v1.7.0 upgrade notes](cookbook/migration-v1.md#upgrading-from-v160-to-v170) |
| Upgrade from v1.5.0 | [v1.6.0 upgrade notes](cookbook/migration-v1.md#upgrading-from-v150-to-v160) |
| Upgrade from v1.4.0 | [v1.5.0 upgrade notes](cookbook/migration-v1.md#upgrading-from-v140-to-v150) |
| Upgrade from v1.3.0 | [v1.4.0 upgrade notes](cookbook/migration-v1.md#upgrading-from-v130-to-v140) |
| Upgrade from v1.2.0 | [v1.3.0 upgrade notes](cookbook/migration-v1.md#upgrading-from-v120-to-v130) |

## Reference and development

| Document | Owns |
|---|---|
| [Runtime contract](design/spec.md) | Lifecycle, precedence, decoding, concurrency and ownership |
| [Architecture](architecture.md) | Package responsibilities and dependency direction |
| [Performance notes](design/perf.md) | Read-path budget, caches and measurement commands |
| [Repository tooling](../tools/README.md) | Development checks and module discovery |
| [Release guide](../RELEASING.md) | Coordinated module tags and distribution |
| [API reference](https://pkg.go.dev/github.com/fastabc/fastconf) | Published exported signatures and Go comments |

## Maintaining documentation

Keep each fact in one primary location: behavior in the runtime contract,
module choices in the extensions guide, commands in tooling/release guides,
and complete programs with their fixtures under `examples/`. READMEs summarize
and link to these pages. Recipes explain a specific task and its limits.

When changing behavior or moving code:

1. Check the relevant implementation, exported comments and behavior tests.
2. Update the owning guide, both root READMEs when their summaries change,
   and the affected recipe/example. Mark additions unavailable in a released tag.
3. Use exact API names. Label fragments and application placeholders; handle
   construction errors and show shutdown when a fragment creates a manager.
4. Run `make example` and the affected package tests. Check local paths and
   anchors; each cookbook page must be reachable from its index.

Avoid copied module counts, source-file inventories, benchmark results or
claims that every extension is built in. Discover modules through
`make module-matrix`; keep dated measurements with their environment.
Local `archive/`, `plans/` and review directories are ignored by Git and are
not published API contracts. This index does not depend on those local records.
