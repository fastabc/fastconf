# Consul KV recipe

```go
import (
    "os"
    "time"

    "github.com/fastabc/fastconf"
    "github.com/fastabc/fastconf/providers/consul"
)

p, err := consul.New(
    "http://127.0.0.1:8500",
    "myapp/",
    consul.WithToken(os.Getenv("CONSUL_HTTP_TOKEN")),
    consul.WithWait(10*time.Second),
)
if err != nil {
    return err
}
mgr, err := fastconf.New[MyApp](ctx,
    fastconf.WithProvider(p),
)
if err != nil {
    return err
}
defer mgr.Close()
```

Provider watches start automatically; `WithWatch` only controls the file
watcher for `WithDir` layers.

The provider uses Consul's blocking-query API (`?index=N`) so updates
trigger reloads after a changed query result; latency depends on Consul and the
network. Omit `consul.WithWait` to use
the default 5-minute blocking window. Use `consul.WithErrorHandler` to observe
watch error transitions (called with the error when blocking queries start
failing and `nil` on recovery). Keep the handler non-blocking because it runs
in the watch goroutine; a handler panic does not stop the watch.

In the default `ModeKV`, `myapp/` selects only keys below that directory, such
as `myapp/db/host`; it excludes siblings such as `myapp2/db/host` and
`myapp-staging/db/host`. Leading and trailing slashes are normalized. An empty
prefix selects the whole KV tree. Supply a literal prefix, not a pre-escaped URL:
both loads and watches encode each segment once, separately from query
parameters such as the datacenter and watch index.

`ModeBlob` requires `WithCodec` and decodes the first non-empty, non-folder
document at the exact prefix key or below its directory. Its recursive query
keeps the exact key accessible; sibling prefixes are filtered before decoding.
Use a prefix containing a single document to avoid ambiguity.

### KV lists and named types

String leaves decode into scalar lists and named numeric/boolean types. Lists
accept comma-separated strings, JSON array strings or contiguous index keys
(such as `hosts/0`, `hosts/1`). Use JSON arrays when elements contain commas.
See [typed hooks](../processing/typed-hooks.md).
