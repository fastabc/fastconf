# Changelog

## [v1.8.0]

### Removed

- `providers/s3/s3events` (deprecated in v1.3.0); use `integrations/notify/sns`
  for refresh-before-ack delivery.

## [v1.3.0]

### Fixed

- `s3events` emits one sanitized warning per receive outage and resets the warning
  after recovery.

### Deprecated

- `s3events`: use `integrations/notify/sns` for refresh-before-ack delivery.

## [v1.2.0]

### Fixed

- Loading errors hide document values and transport credentials while preserving
  `errors.Is`/`errors.As` classification.
- Client ownership and credential documentation now covers production use of
  `NewWithClient`. Reliable refresh-before-ack notifications use the independent
  SNS integration; the legacy `s3events` watcher remains best-effort.

## [v1.1.0]

### Added

- `WithMaxBodyBytes(n)` configures the maximum object body accepted by `Load`.
  Pass it to `New(cfg, opts...)` or `NewWithClient(cfg, client, opts...)`.
  The default remains 10 MiB; zero and negative values restore that default.
  Oversized responses wrap `contracts.ErrTooLarge` and do not update the cache.

### Changed

- Body limits use the shared bounded reader. Existing constructor calls remain
  valid; code assigning a constructor to a fixed-signature function variable
  must account for the new variadic `...Option` parameter.
