# Cookbook

Recipes describe the current checkout, including the [v1.9.0 changes](migration-v1.md#upgrading-from-v180-to-v190).
For a released dependency, read the recipe at its installed tag. Start with the
[loading guides](../README.md#start-here) or [complete examples](../../examples/README.md).

Go blocks are integration fragments unless labeled as complete programs.
Files use the same functional directories as the sections below.
Supply the named config type, imports and application context; `return err`
assumes an enclosing function returning `error`. Commands run from the repository
root. Optional modules and local workspace commands are listed in the
[extensions guide](../getting-started/extensions.md).

## Sources and layering

| Recipe | Purpose |
|---|---|
| [Custom providers](sources/custom-provider.md) | Use `providers/support` for bounded reads and sanitized errors; test provider contracts |
| [Files, profiles and patches](sources/layers.md) | Directory layout, profile selection, axes, RFC 6902 patches and RFC 7396 merge patches in code |
| [Environment and dotenv](sources/env-replacer.md) | Key separators, namespaces, coercion and fallback |
| [INI](sources/ini.md) | Sections, typed conversion and mixed-format merge limits |
| [Labels](sources/labels.md) | Dotted configuration, routing DSL and raw Kubernetes metadata |
| [HTTP](sources/http.md) | Remote documents, codecs, conditional requests and polling |
| [Vault KV v2](sources/vault.md) | KV data, metadata polling and authentication choices |
| [Consul KV](sources/consul.md) | Prefix trees, document mode and blocking queries |
| [Embedded files and cloud sources](sources/cloud.md) | `fs.FS`, AppConfig, Parameter Store, Azure App Configuration, Secret Manager, GCS and Azure Blob (added in v1.2.0) |
| [Cloud notifications](sources/cloud-notifications.md) | SNS/SQS, Service Bus and Pub/Sub refresh-before-ack, replica fan-out and recovery |
| [NATS / Redis Streams](sources/cross-process.md) | Transport reference implementations and resume limits |
| [Control-plane push](sources/push.md) | `source.Push` validates in-memory deliveries synchronously for ACK/NACK |

## Merge, conversion and validation

| Recipe | Purpose |
|---|---|
| [Keyed-list merging](processing/strategic-merge.md) | Merge list objects with `mergeKeys` |
| [Generators](processing/generators.md) | Implement `contracts.Generator` for encoded layers |
| [Interpolation](processing/interpolation.md) | Environment defaults and cross-field references (v1.6.0) |
| [Typed hooks](processing/typed-hooks.md) | Duration and scalar conversion before struct decoding |
| [`fc` tags](processing/field-meta.md) | Defaults, constraints, explicit zero values and redaction |
| [Secret resolution](processing/secrets.md) | Ordered resolvers and automatic redaction |
| [Schema and examples](processing/schema.md) | Generate JSON Schema, annotated YAML and env (v1.6.0) |
| [Policies](processing/policy.md) | Go rules and optional OPA/CUE adapters |

## Runtime updates and diagnostics

| Recipe | Purpose |
|---|---|
| [Subscriptions](runtime/subscribe.md) | Compare selected values and signal bounded resource workers |
| [Reload failures and overrides](runtime/reload-policy.md) | Error consumption and one-shot override layers |
| [Plan](runtime/plan.md) | Inspect candidate values and validator/policy findings |
| [Snapshots and history](runtime/introspect.md) | `Map`, `Dump`, `Diff`, `Explain` and rollback |
| [Timeouts and cancellation](runtime/provider-timeouts.md) | Bound provider I/O and understand writer/shutdown limits |

## Observability

| Recipe | Purpose |
|---|---|
| [Observers](observability/observer.md) | Lifecycle events, audit output and bounded async delivery |
| [Metrics and tracing](observability/observability.md) | Prometheus, OpenTelemetry and reload triage |
| [Logging](observability/log.md) | Standard `slog`, zerolog and phuslu/log |

## Deployment

| Recipe | Purpose |
|---|---|
| [Kubernetes](deployment/k8s.md) | Projected volumes and Downward API metadata |
| [Sidecar](deployment/sidecar.md) | `fastconfd` HTTP/SSE, authentication and deployment |
| [Tenants](deployment/tenant.md) | Explicit source selection and one manager per tenant |

## Application features

| Recipe | Purpose |
|---|---|
| [Feature flags](features/features.md) | Ordered targets, percentage rollouts and fallbacks |

## Migration

The [v1 migration guide](migration-v1.md) groups changes by release. Starting
from v1.7.0? Follow the [v1.8.0 breaking changes](migration-v1.md#upgrading-from-v170-to-v180)
before the [v1.9.0 checklist](migration-v1.md#upgrading-from-v180-to-v190).

The [runtime contract](../design/spec.md) owns shared lifecycle, precedence,
decoding and ownership rules. Recipes link to it instead of defining another
version of those rules.

## Runnable recipe coverage

Use [examples/README.md](../../examples/README.md) for the complete command matrix.
The examples pair API usage with fixtures, expected output and verification:

| Topic | Runnable example |
| --- | --- |
| Profiles, keyed lists, patches, env and validation | [basic](../../examples/basic/README.md) |
| Absent defaults, interpolation, lists and named scalars | [config-processing](../../examples/config-processing/README.md) |
| Changed CLI flags and explicit false | [pflag](../../examples/pflag/README.md) |
| Preview, rejection, commit and bounded rollback history | [reload](../../examples/reload/README.md) |
| Resolver chains, redaction and failed rotation | [secrets](../../examples/secrets/README.md) |
| Typed cloud loading, cache/revision behavior | [cloud sources](sources/cloud.md) |
| Notification refresh and settlement | [cloud notifications](sources/cloud-notifications.md) |
| Supervision, missed events and paused delivery | [cloud-reload](../../examples/cloud-reload/README.md) |
| Subtree subscriptions and resource ownership | [resource-update](../../examples/resource-update/README.md) |
| Schema, YAML and env generation | [schema](../../examples/schema/README.md) |

From the repository root, `GOPROXY=direct make example` validates executable API
examples, core programs and optional integrations against local module sources.
