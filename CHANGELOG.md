# Changelog

All notable changes to this project are documented in this file. The format
is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this
project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- `/console/mcp` serves what Deck's pages of atoll and isle do as MCP tools, for an AI that works in the name of who signed it in. Each call goes through the API with their token. Changes are logged with the app, the user and a User-Agent that starts with `mcp`, whatever `access_log` says.
- `Service.ConsoleHandler` and `ConsolePath`, to serve the same in a program of your own.

### Dependencies

- Requires `dock v0.3.2-0.20270102174245-3353e4b0f7b3`.

## [sdk/typescript 0.1.1] - 2026-12-31

Released as `sdk/typescript/v0.1.1`.

### Added

- clients: The TypeScript client is on npm: `npm install @luminyra/atoll`.

## [tools 0.2.0] - 2026-12-31

Released as `tools/v0.2.0`.

### Changed

- tools: Permission rules see the commands of a Bash call as keel's own Bash tool does. A command line that keel cannot follow in full asks where a rule might cover it.

### Dependencies

- tools: Requires `keel v0.9.0` and `loom v0.8.0`.

## [sdk/kotlin 0.2.0] - 2026-12-31

Released as `sdk/kotlin/v0.2.0`.

### Added

- clients: The Kotlin client is a Kotlin Multiplatform library for the JVM, Android and iOS.

### Changed

- clients: **Breaking** in Kotlin: `httpClient` is a Ktor `HttpClient` instead of an `OkHttpClient`, network failures are `kotlinx.io.IOException` (still `java.io.IOException` on the JVM and Android), and Android needs API 26.

## [0.16.0] - 2026-12-31

Released as `v0.16.0`.

### Dependencies

- Require `crew v0.6.3`, `dove v0.7.0`, `tide v0.6.0`, `ward/sdk v0.15.0`.

### Changed

- clients: A request takes at most 30 seconds, in Swift 30 seconds without data, plus the wait of a long poll. TypeScript waited without a limit; set `timeoutMs` for another one. File transfers have none.
- clients: The clients are generated from `clients/openapi.json`, which a Go test compares with the handlers. Names and signatures stay.

### Fixed

- clients: `waitForLease` in Swift waits through `queued`, as the other languages do. It returned at once for a lease that had to wait for a machine.
- clients: Kotlin refuses an enrollment key with a service prefix, such as `berth_enroll_`, as TypeScript and Swift do.

## [sdk 0.4.0] - 2026-12-31

Released as `sdk/v0.4.0`.

### Added

- sdk: `Sandbox.ListPreviews` returns the open previews with the mode of the preview edge, also when there are none, and `Preview.Mode` has it too.
- sdk: `Credential.Header` and `Credential.Scheme` tell how a template's credential is sent.

## [0.15.0] - 2026-12-30

Released as `v0.15.0`.

### Added

- Serve authenticated sandbox previews over a private Unix socket with the same host, origin and cookie checks as TCP previews.

## [0.14.1] - 2026-12-30

Released as `v0.14.1`.

### Fixed

- Limit Docker engine responses and lease requests to one bounded JSON value.

## [0.14.0, tools 0.1.1] - 2026-12-29

Released as `v0.14.0`, `tools/v0.1.1`.

### Dependencies

- [`atoll`](https://github.com/luminyra/atoll/compare/v0.13.0...v0.14.0) updates its Go module dependencies, including `crew v0.6.0`, `isle v0.8.0`, `otelcask v0.1.6`, `seal v0.11.0`.
- [`tools`](https://github.com/luminyra/atoll/compare/tools/v0.1.0...tools/v0.1.1) updates its Go module dependencies, including `sdk v0.3.0`, `keel v0.7.1`.

### Removed

- **Breaking:** the command `atoll upgrade-v0.1.0` and the exported function `UpgradeV010`, which converted a v0.1.0 database once. v0.13.0 is the last version with them: upgrade a v0.1.0 installation to v0.13.0 first, by [its instructions](https://github.com/luminyra/atoll/blob/v0.13.0/README.md#upgrade-from-v010), then to this version. The migrations are unchanged, and databases of v0.13.0, converted ones too, need nothing.

## [0.13.0] - 2026-12-29

Released as `v0.13.0`.

### Changed

- Uploads on all four sandbox providers atomically replace a regular file after a complete transfer. An oversized or interrupted upload leaves the destination unchanged.

### Fixed

- Unconfirmed allocation rollback keeps the lease and its quota reserved until the provider confirms removal.
- All four backends accept dotted Atoll template names. Request IDs keep their existing syntax.
- Cube isolation verification requires positive checks of the mapped listeners. Run `atoll verify` again after upgrading.
- Cube creation sends the requested vCPU and RAM. Creation intent is durably published before submission, with recovery diagnostics for damaged legacy records.

## [0.12.0] - 2026-12-28

Released as `v0.12.0`.

### Added

- `atoll upgrade-v0.1.0 BACKEND REVISION EVIDENCE_REF` and `UpgradeV010` archive a drained single-template installation in place. The command checks the original migration checksum and controller binding, keeps the complete lease and resolution history, reserves old request keys and records the upgrade in the audit trail. See [Upgrade from v0.1.0](README.md#upgrade-from-v010) for the offline procedure.
- `GET /v1/leases?active=true` lists active leases before applying the 100-item limit, so ended jobs cannot hide a long-running workspace.

## [0.11.0] - 2026-12-27

Released as `v0.11.0`.

### Added

- The owner of a running Docker lease can read the work container’s CPU, memory, process count and block I/O with `GET /v1/leases/{id}/stats`. The network sidecar is excluded. Programs embedding Atoll can implement `StatsProvider` to support `Service.Stats`.
- **When Ward deletes an app, atoll ends every sandbox of it** and admits no other, in all of its organizations; its limits and its access to templates go too. It hears of it over NATS with `[ward.events]`, or by a webhook of Ward's configuration, and needs a Ward that sends `app.deleted`. `Service.AppDeleted` does it for a program of your own. There is nothing to configure and no database change; apps deleted before are not found by it.

## [sdk 0.2.0] - 2026-12-27

Released as `sdk/v0.2.0`.

### Added

- Sandbox.Stats reads a running lease's workload metrics from a server with the stats endpoint.

## [0.10.0] - 2026-12-27

Released as `v0.10.0`.

atoll now offers what an agent needs to work in a sandbox. The API, the configuration and the schema all changed, and nothing converts a database of an earlier version: drain it and start with an empty one.

### Added

- `atoll caller delete APP [ID...] [-yes]` finds the users and machines whom ward deleted without atoll hearing of it, and with `-yes` ends their sandboxes and quotas as the event would have. It asks ward with the app's key in the new `ward.secret_keys`. `Operator` has `Callers`, `Holdings` and `CallerDeleted` for it.
- Templates with versions, which operators publish, roll back, disable and revoke with `atoll template`. Each says its image, size, lifetime, network and who may use it.
- Commands in the background, with output from any position, a timeout, and cancel. They outlive the caller and atoll.
- Files: upload, download, list and remove.
- Extension of a sandbox, up to its template's `max_ttl`.
- Quotas on sandboxes, CPUs and memory for each tenant, with exceptions by `atoll quota`, and for the whole machine.
- `GET /v1/templates` and `GET /v1/leases`.
- The SDK `github.com/luminyra/atoll/sdk` and keel's tools `github.com/luminyra/atoll/tools`.
- `atoll verify` tries whether the backend contains its sandboxes. The result is stored, and is needed before the first sandbox and after every change of the backend, its version or `network.hosts`.
- The free disk space is read every `disk.interval`, and stops new sandboxes when it is low. Metrics: `atoll.disk.free`, `atoll.lease.start.duration` and `atoll.lease.refusals`.
- An audit trail of operators' changes and of what atoll released by itself.
- `atoll lease list` and `atoll lease stop ID | --actor | --tenant` for operators, with a record of each end in the audit trail. The sandboxes of somebody who lost access run on until they expire; this ends them. Stopping fails if no active lease matches.
- `GET /v1/leases/{id}/files/real` and the SDK's `RealPath` tell where a path leads.
- Previews: links to programs that listen in a sandbox, for browsers. `POST /v1/leases/{id}/previews` and the SDK's `Sandbox.Preview` make one, for templates with `previews = true`. They need `preview.url`, a domain of their own with a TLS proxy in front, and are off without it. The schema grows by a migration.
- `provider = "docker"`: atoll starts the sandboxes on Docker 28 or later by itself, and needs no OpenSandbox server. Every way into a sandbox asks for a token, and a sandbox starts in under a second. A change of the provider is a change of the backend: drain atoll first. While atoll is down, sandboxes that expire stay until it returns.
- `warm` in a template: sandboxes that run in advance, up to that many and only while the template is in use (`leases.warm_for`), are handed out in about 0.1 s. It needs `provider = "docker"`. The migration `0005_warm.sql` applies itself at startup.
- `GET /v1/leases/{id}` takes `wait`, as a command does, and the SDK uses it.
- Credentials: a template can have a header added to some HTTPS requests of its sandboxes, outside of them, with a value from `[credentials]` or `credentials_file`. Nothing in the sandbox reads it. `atoll verify` tries to steal one, and templates with credentials wait until it cannot. They need `provider = "docker"`. The migration `0004_credentials.sql` applies itself at startup.
- The tool Preview, which makes a link after a person approved it, and images in Read.
- The tools Glob and Grep, with the arguments and rules of keel's own.
- atoll ends the sandboxes of the users and machines whom ward deletes, at once and in every organization of the app, with the reason `revoked`, and admits no others for them. Their places in the quota are free once the backend confirmed that the sandboxes are gone. Turn on `ward.events`, over NATS JetStream, or `ward.webhook`, on the internal listener; it needs a ward whose events are on their app's subject, `ward.events.<app>.<type>`. `Service.CallerDeleted` does the same for programs that embed atoll. Previews of their sandboxes close at once, also for whoever has the link or the cookie. The migration `0003_deleted_callers.sql` adds a table and applies itself at startup.
- A deployment guide with samples, in `deploy`, the images by digest and the OpenSandbox server with a hash of all it installs.

### Changed

- **Breaking:** the keys in `ward.secret_keys`, for `atoll caller delete`, must only read, `rk_`, which takes ward's of 26 December 2026 or later. With a full key, `sk_`, atoll does not start, and says which app's it is: make a read-only one at ward, put it in its place, and revoke the old one. `atoll check` asks Ward whether each key is its app's and only reads, and fails, with an error of its own, when Ward does not answer. Without keys it still connects to nothing.
- A sandbox is made as soon as it is asked for, and no longer at the next `leases.reconcile`, up to two seconds later.
- **Breaking:** creating a sandbox names a template. The settings `template`, `image`, `cpu`, `memory_mib` and `leases.ttl` are gone.
- **Breaking:** `users = "internal"`, `network.hosts`, `auth.issuer` and `auth.apps` are required to serve. atoll does not support code of external users.
- **Breaking:** `/exec` is gone; use `/commands`. JSON fields are in lower case with underscores.
- **Breaking:** a sandbox belongs to who created it. Others of the same organization no longer see it.
- **Breaking:** `network.hosts` takes no addresses of examples, and private ones alone only with `network.no_public_address`. `atoll verify` also finds addresses of the machine that are missing, and prints those it tried.
- **Breaking:** an `origin` that is not on loopback needs `allow_remote_origin` and `https`, because OpenSandbox's proxy into the sandboxes checks no key. An `addr` that is not on loopback needs `[identity]` or `behind_tls_proxy`.
- **Breaking:** no sandbox is admitted unless `atoll verify` finds that processes and memory are limited, and either that a disk limit holds everywhere or `disk.separate_partition` is set. It tries `/opt/opensandbox` and a file mounted by Docker too.
- `atoll verify` fails if sandboxes reach their name servers, which OpenSandbox opens on every port. Name public ones in `network.hosts`.
- `probe_image` defaults to a digest.
- Commands no longer appear in Docker's logs. A directory of more than 5000 entries, or whose list is over 1 MiB, is refused.
- atoll checks tokens with Ward's public keys, and asks Ward only for creations and extensions. Machines may call. It needs a ward with `authz.enabled`, which takes the place of `coffer_origin`: no Coffer is needed. While that is off, creations and extensions are answered with 503, and the log says why.
- Every sandbox has a network policy. It is ready only once the policy is in force, which is checked again every 30 seconds; without it, the sandbox is deleted. While a failed check is repeated, calls wait up to ten seconds instead of failing.
- A sandbox is ready only once its agent answers, so that the first command does not fail. One that never does ends as `unreachable`.
- `atoll verify` warns of an agent that keeps memory of every request, as OpenSandbox's `execd:v1.1.0` does. Use `execd:release-1.3.0`.
- Sandboxes are reconciled in parallel, so that a slow one does not hold up the others.
- A lease whose creation has no known outcome is released ten minutes after its expiry when three lookups found nothing. `resolve-absent` remains for a backend that is lost.
- Stopping a sandbox of one's own no longer needs a role.
- A creation that atoll died in the middle of ends as `failed`, about 45 seconds later, when a part of the sandbox was there.

### Fixed

- After a restart of PostgreSQL the first requests no longer fail with an internal error: atoll does not use a pooled connection that the server has closed, with the driver of `cask/postgres`, and begins a transaction again when its connection is lost meanwhile.

### Security

- The configuration that atoll logs as it starts hides `ward.events.nats.url`, which it showed with its password, and the user, password and query of any other address. An error about the configuration no longer quotes a value that is malformed or lacks its quotation marks, which may be a secret.
- **Breaking:** `telemetry.otlp_endpoint` must be `host:port` or a gRPC target such as `dns:///collector:4317`; one with `http://`, `https://` or a password is refused at the start, without quoting it. A `ward.events.nats.url` needs a scheme or a port, as in `nats://nats` or `nats:4222`: a password in its place was looked up as the name of a server, and the log told it.
- `atoll check` finds a malformed `ward.events.nats.url`, such as a host name alone, and so does the start, before it connects to anything. Until now only the attempt to connect did.

## [tools 0.1.0] - 2026-12-27

Released as `tools/v0.1.0`.

### Added

- tools: the module `github.com/luminyra/atoll/tools`, keel's tools for a sandbox of atoll.

## [sdk 0.1.0] - 2026-12-27

Released as `sdk/v0.1.0`.

### Added

- sdk: the module `github.com/luminyra/atoll/sdk`, a client of the HTTP API: sandboxes, commands, files and previews.

## [0.9.0] - 2026-12-23

Released as `v0.9.0`.

### Changed

- **Breaking:** sandboxes carry the neutral labels `isle-owner=atoll`, `isle-request` and `isle-template` instead of `atoll-request` and `atoll-template`, and lookups find only those of the owner `atoll`. Atoll and berth can now share an OpenSandbox server without mistaking each other's sandboxes.

  **Drain every lease with the old version before upgrading.** The new version cannot find or delete sandboxes with the old labels, and the backend stored with each lease now ends in `#atoll`, so it refuses to start with `ErrBackend` while old leases are active, rather than lose them. To upgrade: stop admission, keep the old version running until no lease is active (release them, or wait for `leases.ttl`), resolve what `atoll review` still lists with the old version's `resolve-absent`, then upgrade. Check with:

  ```sql
  SELECT id, actual, external_id, expires FROM leases WHERE actual <> 'gone';
  ```

  An idempotency key used before the upgrade returns `ErrStale` afterwards, as after any change of backend. The isle changelog has a command that lists what is left on the server.
- An embedded `Service` finds a custom provider's backend through `isle.Identifier`; an existing `BackendID() string` method satisfies it. The template revision hashes `Spec.Require`, whose fields changed: on the first start queued leases are retired as superseded, and running ones can be released but not used for new commands.
- Requires isle v0.5.0 and isle/opensandbox v0.3.0.
- `github.com/luminyra/ward/authz` is a module of its own, and atoll no longer requires all of ward.
- The log entry of a request that fails also carries `trans.status`, `public` and a stack trace in its `error` group. The answers are the same.

## [0.8.1] - 2026-12-22

Released as `v0.8.1`.

### Security

- Requires seal v0.9.2, which keeps service tokens on the origin they were sent to when a redirect leaves it.
- Client spans record query values in `url.full` as `REDACTED`, so credentials in URLs no longer reach the trace backend (obs/telemetry v0.9.0).

### Changed

- The `http.server.*` metrics no longer carry `server.address` and `server.port`, which came from the client's `Host` header: update dashboards and alert rules that use them (obs/telemetry v0.9.0).
- Built against ward v0.20.1.

## [0.8.0] - 2026-12-21

Released as `v0.8.0`. The schema is unchanged.

### Removed

- **Breaking:** the `fly` provider is removed; OpenSandbox is the only provider. A configuration with `provider = "fly"` (`ATOLL_PROVIDER=fly`) now fails at startup, and so does a TOML file that still sets `fly_api` or `fly_app`; `ATOLL_FLY_API` and `ATOLL_FLY_APP` are no longer read. The `provider` key stays and must be `opensandbox`. Release or abandon any active Fly leases before switching, since mismatched active backends block startup.

### Changed

- A caller over its Ward request budget (`authz.ErrRateLimited`) is answered with 429 instead of 503.
- Lease observation compares sandbox states with the isle `State` constants.
- Requires the latest Luminyra releases, including isle v0.4.0 and isle/opensandbox v0.2.1.

### Fixed

- crew v0.3.2: a worker whose handler ignores its context no longer hangs `Run`, and commands no longer starve behind more than 100 that an executor cannot take.
- tide v0.4.0: `Engine.Sweep` walks due processes with a cursor, so failing transitions no longer hide deadlines and lease expiries behind them.
- isle/opensandbox v0.2.1: a failing command returns an `*isle.CommandError` with its exit code and output, `ErrUnknown` wraps its cause, and `Pausing`/`Stopping` map to `paused`/`stopped`.
- ward v0.19.0 `authz` client: returns `ErrRateLimited` for Ward's 429 and drains response bodies so connections are reused.
- seal v0.9.1: `workload` accepts the `Bearer` scheme in any case, and a JWKS with a duplicate `kid` ignores only that key.
- cask v0.7.0: batch inserts no longer roll back when the database returns a key spelled differently from the one written.
- conc v0.5.1: a task panicking with an uncomparable value no longer crashes a `JoinErrors` group.
- codec v0.6.0: TOML decoding of the configuration file is bounded by an allocation budget.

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
