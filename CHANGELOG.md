# Changelog

All notable changes to this project are documented in this file. The format
is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this
project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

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
