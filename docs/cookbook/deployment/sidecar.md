# `fastconfd` sidecar

`cmd/fastconfd` is a tiny HTTP+SSE daemon that embeds a `fastconf.Manager[map[string]any]`. Run it next to a polyglot workload that does not want to link the Go SDK.

## Run

Run from the current checkout:

```bash
export FASTCONFD_READ_TOKEN="$(cat /var/run/secrets/read-token)"
export FASTCONFD_RELOAD_TOKEN="$(cat /var/run/secrets/reload-token)"
go run ./cmd/fastconfd -dir /etc/myapp/conf.d -addr 127.0.0.1:8650
```

Check the binary before starting: `fastconfd -version` prints its software version and exits without opening a listener or requiring tokens. On a running instance, `GET /version` reports the same software version alongside the *configuration* generation and hash. A configuration reload changes neither the binary nor its version. For an installed release, use that tag’s documentation.

Prefer environment variables for token configuration. Explicit token flags take
precedence; v1.3.0 applies environment fallbacks after parsing so help
and invalid-argument usage never print environment token values.

`-reload-token` also defaults from `FASTCONFD_RELOAD_TOKEN`, which is easier to
wire from a Kubernetes Secret.
`-read-token` defaults from `FASTCONFD_READ_TOKEN` and is required for
`/config`, `/dump`, and `/events` via `X-Config-Token`. Both tokens are
required at startup. The default bind address is loopback.

The sidecar serves `map[string]any`, which has no `fc:"secret"` tags, so it
redacts by path pattern instead. Keys named `password`, `passwd`, `secret`,
`token`, `api_key`, `apikey`, and `private_key` are masked at any depth; add
more with the repeatable `-secret-path` flag (`*` = one segment, `**` = any).
Plaintext output is off unless `-unredacted-token` (or
`FASTCONFD_UNREDACTED_TOKEN`) is set; requests then pass `?unredacted=true`
with `X-Unredacted-Token`:

```bash
fastconfd ... -secret-path 'db.dsn' -secret-path '**.credentials'
```

## Endpoints

| Method | Path                          | Notes                              |
|--------|-------------------------------|------------------------------------|
| GET    | `/healthz`                    | 200 once first reload OK           |
| GET    | `/version`                    | `{version, generation, hash, loaded_at, trigger, reason}`; no token required, but `reason` (free-form, may name file paths) is included only with `X-Config-Token` when a read token is set; `loaded_at` is an RFC 3339 timestamp string; `trigger` is the bounded `ReloadCause.Trigger` |
| GET    | `/config`                     | Full snapshot (JSON), secrets masked, `X-Config-Token` required |
| GET    | `/config?path=db.host`        | Dotted-path lookup (masked)        |
| GET    | `/config?unredacted=true`     | Plaintext; also needs `X-Unredacted-Token` (`-unredacted-token`) |
| GET    | `/dump`                       | Deterministic YAML rendering, secrets masked, `X-Config-Token` required |
| GET    | `/dump?format=json`           | Same content as JSON (`format=toml` also supported) |
| POST   | `/reload`                     | `X-Reload-Token: <secret>` required; send no body (up to 4 KiB ignored, larger requests return 413) |
| GET    | `/events`                     | Server-Sent Events, `X-Config-Token` required |

## Kubernetes sidecar

The image names below are placeholders for images built and published by your
organization; the release workflow distributes binaries, not container images.
The `myapp-config` ConfigMap must provide an `app.yaml` key containing the
application YAML; the volume maps it into the scanned base directory.

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: fastconfd-reload
type: Opaque
stringData:
  token: change-me
  read-token: change-me-read
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: myapp
spec:
  replicas: 2
  selector:
    matchLabels:
      app: myapp
  template:
    metadata:
      labels:
        app: myapp
    spec:
      containers:
        - name: app
          image: example/myapp:latest
          env:
            - name: FASTCONFD_ADDR
              value: http://127.0.0.1:8650
            - name: FASTCONFD_READ_TOKEN
              valueFrom:
                secretKeyRef:
                  name: fastconfd-reload
                  key: read-token
        - name: fastconfd
          image: example/fastconfd:dev
          args:
            - -dir=/etc/myapp/conf.d
            - -addr=127.0.0.1:8650
          env:
            - name: FASTCONFD_RELOAD_TOKEN
              valueFrom:
                secretKeyRef:
                  name: fastconfd-reload
                  key: token
            - name: FASTCONFD_READ_TOKEN
              valueFrom:
                secretKeyRef:
                  name: fastconfd-reload
                  key: read-token
          ports:
            - name: http
              containerPort: 8650
          volumeMounts:
            - name: config
              mountPath: /etc/myapp/conf.d
              readOnly: true
      volumes:
        - name: config
          configMap:
            name: myapp-config
            items:
              - key: app.yaml
                path: base/00-app.yaml
```

The application image must use `FASTCONFD_ADDR` and send `FASTCONFD_READ_TOKEN`
in the `X-Config-Token` header; these environment variables do not configure an
HTTP client automatically.

The example omits probes because the listener binds to loopback. Add an
image-specific exec probe for `http://127.0.0.1:8650/healthz` if the image has
an HTTP client. A Pod-IP HTTP probe requires an address reachable through the
Pod network. See the Kubernetes
[probe configuration reference](https://kubernetes.io/docs/concepts/configuration/liveness-readiness-startup-probes/#http-probes).

Do not create a Service or Ingress for `fastconfd` unless another workload
genuinely needs cross-pod access. If `/reload` is exposed outside the pod,
require TLS and rotate the token through the Secret.

## Client behavior

SSE events carry a reload cause, not the configuration or a durable cursor.
Fetch `/config` at startup and after notifications or reconnects; account for
changes between fetching and subscribing. A subscriber that falls behind
is disconnected rather than silently missing events. Ignore the SSE comment
`: keepalive` sent every 25 seconds; it is not a reload.

`-max-sse-clients` sets the maximum number of concurrent streams (default 256,
positive values only). At capacity, authenticated requests receive HTTP 503
with `Retry-After: 5`. Wait at least that many seconds before reconnecting.
Ordinary responses have a 15-second write deadline. On `/events` the deadline
applies to each write and flush, not the time between events.

`/healthz` indicates an available snapshot; it does not mean the latest
reload succeeded.

## Examples

```bash
# Watch reloads land in real time
curl -N -H "X-Config-Token: $FASTCONFD_READ_TOKEN" http://localhost:8650/events

# Trigger a manual reload
curl -X POST -H "X-Reload-Token: $FASTCONFD_RELOAD_TOKEN" \
  http://localhost:8650/reload

# Diff the live state against your repo
curl -s -H "X-Config-Token: $FASTCONFD_READ_TOKEN" http://localhost:8650/dump > /tmp/live.yaml
fastconfctl dump -dir conf.d -profile prod -format yaml > /tmp/expected.yaml
diff -u /tmp/expected.yaml /tmp/live.yaml

# Fetch a redacted config snapshot for an incident report
curl -s -H "X-Config-Token: $FASTCONFD_READ_TOKEN" http://localhost:8650/config | jq .
```

## HTTP integration tests

[`cmd/fastconfd/main_test.go`](../../../cmd/fastconfd/main_test.go) exercises
the daemon's authentication, redacted views and SSE commit delivery.
Run it with `go test ./cmd/fastconfd -run '^TestServer_'`.
