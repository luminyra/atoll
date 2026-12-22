<img align="right" src="https://images.luminyra.dev/luminyra/github/atoll/logo-v5.webp" alt="A ring of coral around a lagoon." width="96" height="96">

# Atoll

A loopback service and embeddable controller for one immutable template per
PostgreSQL schema. Go 1.27, Docker and the
[Isle prerequisites](https://github.com/luminyra/isle#readme) are required.

<p align="center"><img src="https://images.luminyra.dev/luminyra/github/atoll/cover.webp" alt="A red sailboat enters a turquoise lagoon through a gap in the reef." width="640"></p>

## Reproduce

```sh
docker pull alpine:3.23
docker pull opensandbox/execd:v1.1.0
make check
git clone https://github.com/luminyra/isle.git ../isle
sh ../isle/opensandbox/local.sh sh integration.sh -v
```

Expect TestRecovery and TestLocal to pass. The first injects provider failures,
uses a real Crew Hub with memory storage and races twelve applicants. The
second uses real Docker, OpenSandbox, PostgreSQL, the HTTP handler, Tick and
Ward HTTP decisions backed by live role tables and simulated login identities. Two submissions yield the same ID. A command
reads back atoll. The test reconstructs the service, shortens the database
lease to one second and checks for provider absence and a free slot.
Scripts remove temporary service data and the PostgreSQL container. See Isle
for cleanup after interruption. A deployed Worker is not exercised.

<p align="center"><a href="https://images.luminyra.dev/luminyra/github/atoll/demo.webp"><img src="https://images.luminyra.dev/luminyra/github/atoll/demo.webp" alt="Twelve applicants compete for one sandbox lease. After a failed deletion the slot remains reserved. Once the provider confirms the instance is gone, the next applicant can use it." width="760"></a></p>

## Configuration and example

Run `go run ./cmd/atoll` with ATOLL_DATABASE_URL for a dedicated PostgreSQL
database, ATOLL_WARD_ORIGIN, ATOLL_PROVIDER=opensandbox (the only provider),
ATOLL_PROVIDER_KEY, ATOLL_TEMPLATE (immutable revision), ATOLL_IMAGE,
and ATOLL_ORIGIN (OpenSandbox origin). The defaults
allow one sandbox per app and organization or individual, one CPU, 256 MiB
and 15 minutes; change them with ATOLL_LEASES_LIMIT, ATOLL_CPU,
ATOLL_MEMORY_MIB and ATOLL_LEASES_TTL. The API listens on ATOLL_ADDR
(127.0.0.1:9148) and `/livez`, `/readyz` and `/metrics` on
ATOLL_INTERNAL_ADDR (127.0.0.1:9149). Every setting can also come from a
flag or the TOML file that `-config` or ATOLL_CONFIG names;
`go run ./cmd/atoll -h` lists them, and `atoll check` validates them. Set
ATOLL_TELEMETRY_OTLP_ENDPOINT to export traces, metrics and logs. Errors
are `application/problem+json` responses. Use trusted builders and images. No private network guarantee.
Ward must expose authz and assign sandbox_builder in the app and current
organization. Never include tokens or secrets in images, task data or logs.

**Discovery and service identity.** With `[discovery]`
(ATOLL_DISCOVERY_ENABLED, ATOLL_DISCOVERY_ADDRESS such as `atoll:9148`,
ATOLL_DISCOVERY_CONSUL_ADDR), atoll registers its API in Consul as `atoll`
while it is ready and withdraws it before it drains, and
`ward_origin = "disc:///ward-http"` reaches Ward's HTTP instances by name.
With `[identity]` (a [seal/workload](https://github.com/luminyra/seal/tree/main/workload)
certificate, key and the platform's authorities), the API serves mutual TLS
as `spiffe://<trust_domain>/atoll`, and atoll calls Ward with its
certificate and, with `identity.tokens.client_secret`, a service token; Ward
then admits only coffer and atoll to its delegation API. Calls to Ward get a
span, retries and a breaker either way.

```sh
base=http://127.0.0.1:9148/v1/leases
curl -H "Authorization: Bearer $WARD_TOKEN" -H "Idempotency-Key: demo1" -X POST "$base"
# Set id to the returned ID, then poll until Actual is running.
curl -H "Authorization: Bearer $WARD_TOKEN" "$base/$id"
curl -H "Authorization: Bearer $WARD_TOKEN" -d '{"Command":"pwd"}' "$base/$id/exec"
curl -H "Authorization: Bearer $WARD_TOKEN" -X DELETE "$base/$id"
```

OpenSandbox supports short commands. For long-lived workers embed Service
with a persistent Crew Hub. A trusted gateway calls Attach after worker
authentication, uses the lease ID as executor and calls Record with the
active session and a result reference. Crew fences reconnects. Desired gone
rejects results immediately. Sweep closes the session before deletion.
The standalone controller does not expose a public Worker gateway.

**Commands.** Every use case of Service (Apply, Get, Stop, Exec, Attach,
Record, ResolveAbsent and the Reconcile of each lease in Sweep) and every
transition of a lease (Expire, Retire, Claim, Abandon, Observe, DeferLookup,
MarkMissing, Release, ConfirmAbsent) is a [writ](https://github.com/luminyra/writ)
command named like `leases.Apply` or `leases.Claim`. Config.Layers wrap them
all, outermost first; the standalone service passes `otelwrit.Middleware`, so
each gets a span and `writ.call.duration`. Each use case writes one record to
slog's default logger: debug on success, info when atoll refuses it with a
4xx answer, error otherwise. Provider and Crew calls run outside
transactions, and a transition changes a lease only while it is still in the
state it was read in.

## Backends and recovery

Cask applies `migrations/0001_init.sql` at startup. Built-in adapters bind a
lease to the provider kind, endpoint and owner; atoll's sandboxes carry the
label `isle-owner=atoll`, which tells them from those of other applications
on the same server. Set a
stable ATOLL_BACKEND_ID for accounts or clusters sharing an endpoint.
Custom providers must supply Config.BackendID or implement isle.Identifier.
Do not put secrets in these identifiers.

Mismatched active backends block startup. A changed
template on the same backend can stop and reclaim old leases. Queued work
from a superseded revision is retired without starting it. New short tasks
require the current revision. Use immutable image digests.

A claim becomes uncertain before dispatch. Lookup by lease UUID backs off
from one second to 256 seconds. Three unsuccessful checks raise a warning
and place the lease in the operator list. Retry continues. A later match
is adopted and reclaimed if expired. No automatic replacement is created.

Run these commands with the matching provider configuration and dedicated
operator database login. Use a tracked incident ID without secrets.

```sh
go run ./cmd/atoll review
go run ./cmd/atoll resolve-absent "$LEASE" "$CHECKS" "$CASE_ID"
```

Only resolve after independently verifying no live instance or in-flight
creation. The command requires expiry, repeated checks, an unchanged review
count, a last missing result and a fresh missing lookup. It records the
database login, evidence reference and time in lease_resolutions in the
same transaction that releases quota. Permissions failures never count as
confirmation of absence. For an embedded operator console use OpenReviewer.
The tenant API does not expose these operations.

To roll back, stop admission, drain all leases, verify provider inventory
and stop the scheduler. Retain audit tables. Do not run an older controller
against live leases after changing provider. Reconcile restored backups
against provider inventory before reopening.
