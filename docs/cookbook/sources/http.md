# HTTP configuration documents

`providers/http` ships with the root module. It loads a remote document during
assembly and optionally polls for changes. Use an explicit import alias to
avoid confusion with the standard `net/http` package:

```go
import httpprov "github.com/fastabc/fastconf/providers/http"

p, err := httpprov.New("remote", "https://config.example.com/app.yaml", nil,
    httpprov.WithHeader("Authorization", "Bearer "+token),
)
if err != nil {
    return err
}
mgr, err := fastconf.New[Config](ctx,
    fastconf.WithProvider(p),
    fastconf.WithUnknownFields(fastconf.UnknownError),
)
if err != nil {
    return err
}
defer mgr.Close()
// Keep the manager alive for the service lifetime.
```

`Config`, `ctx` and `token` are application values. This fragment also imports
`github.com/fastabc/fastconf`. Providers override directory layers; `conf.d`
remains the default directory even when a provider is registered.

## Decoding and updates

A nil decoder selects a registered codec from the response `Content-Type`,
not the URL extension. For a server without a useful content type, obtain an
explicit decoder with `codec.For("yaml")`, check its error, and pass it to `New`.

Polling defaults to 30 seconds and starts with `New` independently of
`WithWatch`, which only enables file watching. `WithInterval(0)` disables
polling while preserving initial and manual loads. `Load` performs one fetch
without starting watchers.

Accepted ETags enable conditional requests; a 304 reuses the accepted document.
Body hashes also detect changes. With automatic codec selection, a changed
`Content-Type` also triggers a reload and redecoding even if the bytes are unchanged;
a registry update also invalidates the decoded cache and forces a fresh body read.
An explicit decoder keeps its cache across registry and content-type changes. A changed response triggers a full reload;
only a successful typed candidate publishes a new manager snapshot. A failed
poll is retried at the next interval without emitting a `ProviderError`;
errors from an actual reload reach `Errors()`.

To see polling failures, pass `WithErrorHandler`. It receives the error when
polls start failing and nil on the first successful poll after that, so an
endpoint that stays down produces one report rather than one per interval.
Errors caused by canceling the watch are not reported. The handler runs on the
polling goroutine and should not block. A panic in the handler is contained
and polling continues:

```go
p, err := httpprov.New("remote", url, nil,
    httpprov.WithErrorHandler(func(err error) {
        if err != nil {
            logger.Warn("config polling failing", "err", err)
        } else {
            logger.Info("config polling recovered")
        }
    }),
)
```

## Limits and verification

The default client has a 10-second timeout and rejects redirects. Documents
are limited to 4 MiB; `WithMaxBodyBytes` changes the limit. Zero restores the
default; `New` rejects negative limits. On HTTP errors the provider discards at
most 4 KiB before closing the body to allow connection reuse for small errors.
A custom `WithClient`
must enforce its own timeout and credential/redirect policy. See
[provider timeouts](../runtime/provider-timeouts.md).

Load errors omit request URLs and decoder/transport details that may contain
credentials or configuration values. `errors.Is` / `errors.As` still expose the
underlying cause for programmatic classification.

Run the local HTTP provider tests, which use test servers and clients:

```sh
go test ./providers/http
```
