# Changelog

All notable changes to this project are documented in this file. The format
is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this
project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.7.1] - 2026-12-20

Released as `v0.7.1`.

### Fixed

- `Attach` returns a database failure as itself, a 5xx, instead of `ErrStale` (409); the Crew session it opened is still closed again.
- `Sweep` stops reconciling once its context ends, returning the context's error with the failures so far, instead of calling the provider for every remaining lease.

## [0.7.0] - 2026-12-20

Released as `v0.7.0`.

### Added

- `Config.Layers`: writ layers that wrap every use case and transition of the controller, outermost first, such as `otelwrit.Middleware`. The standalone service passes otelwrit's, so each gets a span and `writ.call.duration`.

### Changed

- The use cases of Service (`Apply`, `Get`, `Stop`, `Exec`, `Attach`, `Record`, `ResolveAbsent` and the per-lease reconcile of `Sweep`) and the transitions of a lease are commands and queries of writ v0.3.0, each in a file of its own, named like `leases.Apply` and `leases.Claim`. Their signatures, errors and the HTTP API are unchanged. Provider and Crew calls stay outside transactions; each transition is the guarded statement, or transaction, it was before.
- Each use case logs one record through slog's default logger: debug on success, info when atoll refuses it (an error the HTTP API answers with a 4xx status), error otherwise. A reconcile that fails is therefore logged once per lease, besides the job's joined error.

## [0.6.1] - 2026-12-19

Released as `v0.6.1`.

### Fixed

- The image exposes 9148 and 9149, the ports atoll listens on, instead of 8080 and 9100.

## [0.6.0] - 2026-12-18

Released as `v0.6.0`.

### Changed

- On startup, srv v0.8.1 validates `[lifecycle]` (`LIFECYCLE_*`): when `drain_delay` plus `withdraw_timeout` is not less than `shutdown_timeout` (30s by default), atoll exits with a usage error instead of starting with a shutdown that cannot fit its budget. With `[discovery]` announcing and no `withdraw_timeout`, the announce timeout, or 5s, counts as `withdraw_timeout`.
- `atoll version`, and the version atoll reports, come from `srv.Version`: a binary built without a module version reports its VCS revision, with `+dirty` for a modified working tree, instead of `devel`.
- A panic in a lifecycle component, a dependency check or an ioc service is logged as `conc: task panicked: <value>` with its stack instead of `panic: <value>` (srv v0.8.1, ioc v0.3.1, conc v0.5.0).
- Built against the latest Luminyra libraries: disc v0.5.1 and disc/consul v0.5.1 release their retry timers as soon as they stop. Requires srv v0.8.1, ioc v0.3.1, cask v0.6.0, crew v0.3.1, tide v0.3.1, resil v0.7.0, trans/rpc v0.7.0 and trans/ws v0.5.1; trans stays at v0.6.0 (with trans/rest v0.5.0) until obs/oteltrans is released for trans v0.7.0.

## [0.5.0] - 2026-12-18

Released as `v0.5.0`.

### Added

- `Dockerfile`, which builds atoll from the Luminyra workspace root against the libraries of go.work, as the local platform of quay's `examples/platform` does.

### Fixed

- **Security:** `Stop` checks the owner and stops the lease in one statement scoped to the tenant, the actor and the backend, instead of checking first and then updating the lease by id alone.
- A lease id in the path that is not a canonical UUID is a 400, not a database error answered with 503.
- Startup errors keep their cause, with the database URL and password and the provider key redacted, instead of only "database unavailable" or "configuration or migration failed".

### Changed

- A missing lease is reported inside the package by its own error and becomes `authz.ErrDenied` only at `Get` and `Stop`, as before.

## [0.4.0] - 2026-12-16

Released as `v0.4.0`.

### Added

- `[discovery]` registers the lease API in Consul as `atoll` while it is ready, and `ward_origin = "disc:///ward-http"` reaches Ward's instances by name.
- `[identity]`: the API serves mutual TLS with atoll's seal/workload identity and learns the calling service, and atoll calls Ward with it, adding a service token when it has a secret.
- Calls to Ward get a client span, retries, a breaker and a deadline per attempt.
- Require ward v0.15.0, seal v0.8.0, disc v0.5.0, disc/consul v0.5.0 and obs/oteltrans v0.3.0.

## [0.3.0] - 2026-12-16

Released as `v0.3.0`.

- **Breaking:** the configuration file is TOML; `-config` and `ATOLL_CONFIG` name a `.toml` file. Variables and flags are unchanged.
- Require cask v0.5.0, codec v0.5.0, conf v0.5.0, obs/telemetry v0.7.0, sl v0.7.0, srv v0.7.0 and ward v0.13.0.

## [0.2.0] - 2026-12-15

Released as `v0.2.0`.

- `cmd/atoll` runs on srv, conf, ioc, sl and obs like the other Luminyra
  services: settings also come from flags and a YAML file (`-config`,
  `ATOLL_CONFIG`) with the existing `ATOLL_*` variables, are validated at
  startup and logged with secrets redacted. The listen address
  (`ATOLL_ADDR`), CPU, memory, lease limit, TTL and reconcile interval are
  configurable, with the previous values as defaults. `atoll check` and
  `atoll version` are new. An internal listener (`ATOLL_INTERNAL_ADDR`,
  default 127.0.0.1:9149) serves `/livez`, `/readyz` with a PostgreSQL check,
  and `/metrics`; requests, queries and reconcile runs are traced through
  OpenTelemetry, and reconcile runs are counted and timed with
  `obs/oteltick`.
- API errors are `application/problem+json` bodies with the same status
  codes as before, and a handler panic becomes a 500 problem.
- Requires ward v0.12.0.

## [0.1.1] - 2026-12-15

Released as `v0.1.1`.

- Use isle v0.2.0 and its `isle/opensandbox` module for the OpenSandbox provider.

## [0.1.0] - 2026-12-15

Released as `v0.1.0`.

- First release.
