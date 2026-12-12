# Inspecting and dumping a snapshot (`Map` / `Dump` / `Explain`)

FastConf's hot read path is `mgr.Get() *T` — strong-typed, zero-alloc, no
string paths. For debug endpoints, CLI dumps or DI helpers you sometimes want
a generic tree. `State[T]` diagnostic views mask secrets by default;
`Value()` returns the typed plaintext configuration.

| API | Returns | When to use |
|-----|---------|-------------|
| `state.Map()` | fresh `map[string]any`, secrets masked | debug endpoints, diff tools, full-tree inspection |
| `state.RawPath("database.dsn")` | JSON bytes for one dotted path (supports slice indices), secrets masked | single-path lookups without copying the whole tree |
| `state.Dump(format)` | deterministic YAML / JSON / TOML bytes, secrets masked | operator dumps, golden files |
| `state.Explain("database.dsn")` | the layers that wrote a path, values masked for secrets | "where did this value come from?" (needs `WithProvenance`) |
| `state.Unredacted().Map()` / `.RawPath(p)` / `.Dump(f)` | the same without masking | code that must see plaintext — greppable on purpose |
| `&state.Value().Database` | typed pointer into the snapshot | strong-typed DI for a sub-struct (read-only) |

## Examples

```go
state := mgr.Snapshot()

// dotted lookup on the masked tree
dsn, _ := confmap.GetDotted(state.Map(), "database.dsn") // "***REDACTED***" if tagged fc:"secret"

// sub-tree as a fresh map (no shared mutation)
db, _ := state.Map()["database"].(map[string]any)

// strong-typed sub-tree pointer (read-only)
dbCfg := &state.Value().Database
```

Secrets are the fields tagged `fc:"secret"`, any `WithSecretPaths`
matches and resolver-produced values; `WithRedactor` changes how they display.

## Dumping the merged state

Use `State[T].Dump(format)` to inspect the configuration the process is using.
It renders YAML, JSON or TOML from the final typed snapshot, with secrets masked.
Defaults are included; keys dropped during typed decoding are absent. Diagnostic
paths follow JSON tags.

### Library

```go
state := mgr.Snapshot()
b, err := state.Dump(fastconf.YAML) // or JSON / TOML; secrets masked
if err != nil { return err }
if err := os.WriteFile("/tmp/cur.yaml", b, 0o644); err != nil {
    return err
}
```

YAML map keys are sorted lexicographically, so identical diagnostic trees
produce byte-identical YAML. JSON uses two-space indentation; TOML uses
BurntSushi/toml's encoder. Dumps describe the final typed JSON view, not the
original source text or comments.

### `fastconfctl dump --format=yaml`

Starting in v1.2.0, CLI `dump`, `diff` and `explain` mask
common credential keys by default.
Use `-unredacted` only when plaintext output is intended.

```bash
fastconfctl dump --dir conf.d --profile prod --format=yaml > /tmp/prod.yaml
fastconfctl dump --dir conf.d --profile dev  --format=yaml > /tmp/dev.yaml
diff -u /tmp/dev.yaml /tmp/prod.yaml
```

The default format is JSON (use `--format=yaml` for the deterministic YAML form).

`fastconfctl diff -to prod` compares base-only configuration with prod. An empty
`-from` ignores `APP_PROFILE` and metadata profile defaults, including overlays
with negated match expressions. Use `fastconfctl diff -from dev -to prod` to
compare two profiles. Starting in v1.7.0, passing `-profile` to `diff` returns an error.

### CLI providers and samples

`fastconfctl` and `fastconfd` accept repeated `-provider name=value` arguments.
Quote a JSON object as one shell argument. A value starting with `{` after
whitespace must be valid object JSON; malformed input is not a file path.

```bash
fastconfctl validate -dir conf.d -provider 'env={"prefix":"APP_"}'
fastconfctl dump -dir conf.d -provider 'dotenv={"prefix":"APP_","paths":[".env",".env.local"]}'
```

`env=APP_` and `env={"value":"APP_"}` select the same prefix. If both keys
are present, `prefix` wins. An omitted or empty prefix selects the entire
environment. Use a non-empty prefix to keep unrelated variables out of the
snapshot. For dotenv, use either one file (`dotenv=.env` or the `value`
field) or an ordered `paths` array. Later files override earlier entries;
process variables suppress matching dotenv fallbacks. Both providers reject
unknown fields and non-string prefixes. `validate` reports success or failure
without a plaintext output flag.

The separate `fastconfgen` command infers Go structs from a single YAML or
JSON sample, not from a merged snapshot. Empty trailing YAML documents are
allowed. Extra non-empty documents and nested keys that collide when
converted to strings fail before the output file is written.

### Sidecar `/dump` endpoint

`fastconfd` exposes the same artefact over HTTP:

```bash
# YAML (default)
curl -s -H "X-Config-Token: $FASTCONFD_READ_TOKEN" http://localhost:8650/dump

# JSON
curl -s -H "X-Config-Token: $FASTCONFD_READ_TOKEN" http://localhost:8650/dump?format=json
```

### Redaction

`Dump` masks fields tagged `fc:"secret"`, paths matched by `WithSecretPaths` and
resolver-produced values, showing `***REDACTED***` (or whatever `WithRedactor`
returns). Plaintext is an explicit, greppable call:

```go
b, _ := state.Unredacted().Dump(fastconf.YAML)
```

Map-typed configurations have no struct tags. Resolver-produced values are still
masked automatically; use path patterns for other sensitive inputs:

```go
mgr, err := fastconf.New[map[string]any](ctx, fastconf.WithSecretPaths("**.password", "db.dsn"))
if err != nil {
    return err
}
defer mgr.Close()
```

The sidecar uses configured path patterns for its map target; library maps have
no default credential-name patterns. See the [sidecar recipe](../deployment/sidecar.md).

## Diff and provenance

`previous.Diff(next)` returns structured changes; `fastconf.FormatDiff` renders
them as text. Plan and commit events reuse the masked diagnostic diff. Paths
follow JSON field names even when decoding uses YAML tags; compare hashes too
when YAML-only fields can change.

Enable `WithProvenance(ProvenanceFull)` for leaf origin chains or
`ProvenanceTopLevel` for top-level keys. `Explain` shows recorded layer writes,
resolved-secret origins and absent-key defaults (`LayerDefault`, `default://tag`).
It is not a complete trace of arbitrary transforms, typed hooks or `Defaults()`
methods. Secret resolution adds a secret origin rather
than replacing the original layer history.

## History and rollback

Configure `WithHistory(4)` before creating a manager. `mgr.History()` is nil
when history is disabled; `List()` returns retained previous snapshots, oldest
first, excluding the live snapshot. Pass a context and a retained snapshot to
`Rollback(ctx, target)`, which bounds the wait for a writer that may still be busy
with an earlier reload. This fragment imports `context` and `time`:

```go
history := mgr.History()
if history != nil {
    states := history.List()
    if len(states) > 0 {
        rollbackCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
        defer cancel()
        if err := history.Rollback(rollbackCtx, states[len(states)-1]); err != nil {
            return err
        }
    }
}
```

Rollback publishes a new generation with a new cause timestamp and reason
`rollback`; it does not rerun validation or edit source files. A later reload
reads the sources again. See the complete [reload example](../../../examples/reload/README.md).
If the context ends while the request is still queued, the rollback is skipped
and the context error is returned. Publication itself is not interrupted, so
after a context error compare `Snapshot().Generation()` before retrying.
