# Interpolation and cross-field references

```go
fastconf.WithTransform(transform.Interpolate(transform.InterpolateOptions{Refs: true}))
```

Lookup defaults to `os.LookupEnv`; supply `Lookup` for a custom environment.
The [complete processing example](../../../examples/config-processing/README.md)
uses a deterministic lookup and tests required-value failures and literal insertion.

| Syntax | Behavior |
| --- | --- |
| `${NAME}` | Environment value, or an empty string when unset |
| `${NAME:default}` / `${NAME:-default}` | Literal fallback when unset or empty |
| `${NAME:?message}` | Fail when unset or empty, including the config path and message |
| `${server.base_url}` | With `Refs: true`, reference a scalar in the merged tree; the same suffixes apply |
| `$${` | Emit literal `${` |

```yaml
server:
  base_url: https://${HOST:example.com}
oauth:
  callback_url: ${server.base_url}/oauth/callback
dsn: postgres://${DB_USER:admin}:${DB_PASS}@${DB_HOST:127.0.0.1}/app
```

Referenced strings expand recursively; cycles and references deeper than 32
levels fail. Objects and lists cannot be scalar references. Environment values
are inserted literally without another expansion. `Refs: false` preserves dotted
expressions. Fallback literals cannot contain `}`.

Interpolation runs after merge, before secret resolution and absent-key defaults.
Place defaults needed by references in a base layer. Mark environment-expanded
secrets with `fc:"secret"` or `WithSecretPaths`; resolver prefixes introduced by
references are processed by the subsequent secret stage.

`transform.Env()` is a convenience wrapper around `Interpolate(InterpolateOptions{})`
for environment-only expansion (including `:-`, `:default`, `:?`, and `$${` escapes).
Enable `Refs: true` in `Interpolate` for cross-field scalar references.

## Limit substitution growth

`Env` and `Interpolate` allow 16 MiB of growth per invocation, not per key.
For example, to allow 64 KiB across one merged tree:

```go
fastconf.WithTransform(transform.InterpolateWithLimit(
    transform.InterpolateOptions{Refs: true}, 64<<10,
))
```

A zero limit selects the default. A negative limit fails before lookup.
The charge for each substitution is `max(0, len(result) - len(token))` in
bytes. Replacing `${X}` with `hello` costs one byte. Static text costs nothing;
shortening another value does not refund bytes. This is a work budget, not
a limit on the input file, final document size or process memory. Expanding a
referenced string for the cache and expanding its own field are separate work;
each insertion also counts, even when its value comes from the cache.

An over-budget substitution fails before its result is appended. The error
identifies the configuration path, not the replacement value. No partial
edits are applied to the input tree. A failed reload retains the published
snapshot; the next call has a fresh budget.
