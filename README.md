<img align="right" src="https://images.luminyra.dev/luminyra/github/atoll/logo-v5.webp" alt="A ring of coral around a lagoon." width="96" height="96">

# Atoll

Short-lived sandboxes for the people and agents of your [Ward](https://github.com/luminyra/ward) apps. A caller picks a template that an operator published, gets a sandbox of their own, runs commands and moves files in it, and atoll makes sure that it ends. The controller supports the [isle](https://github.com/luminyra/isle) provider contract. It can run an offline container directly on Docker, use [OpenSandbox](https://github.com/alibaba/OpenSandbox) components on the local Docker Engine, connect to an OpenSandbox server, or run an offline microVM on [Tencent Cloud CubeSandbox](https://github.com/TencentCloud/CubeSandbox).

<p align="center"><img src="https://images.luminyra.dev/luminyra/github/atoll/cover.webp" alt="A red sailboat enters a turquoise lagoon through a gap in the reef." width="640"></p>

> **For code of people you trust.** Docker containers share the kernel of their machine. CubeSandbox uses guest kernels and has its own deployment checks. atoll does not support code of external users, and does not start until its configuration says `users = "internal"`. Run it on a Linux machine with nothing else on it, as [deploy/README.md](deploy/README.md) describes. The whole of it has not run on Linux yet: go through the checklist there before you go live.

## Choose a backend

Set the top-level `provider` in the Atoll TOML file. An existing `provider = "docker"` configuration keeps its current behavior.

| `provider` | Runtime | Suitable workloads |
|---|---|---|
| `cubesandbox` | A microVM on a self-hosted Tencent Cloud CubeSandbox cluster. | Offline commands and files. See the [CubeSandbox guide](deploy/cubesandbox.md) for template binding and cluster verification. |
| `docker-native` | One container on a local Docker Engine. No OpenSandbox installation or images. | Offline commands and file transfers. Includes resource stats. |
| `docker` | Local Docker Engine with the OpenSandbox command agent and network sidecar. | Templates that need outbound policy, injected credentials, previews or warm sandboxes. |
| `opensandbox` | An OpenSandbox server configured through `origin` and `provider_key`. | Installations that manage sandbox creation through the server. See the [server guide](deploy/opensandbox.md) for security restrictions. |

The [offline template](deploy/template-offline.toml) uses a pinned Alpine image and a writable `/work`. Native mode has no outbound network, published ports, warm pool, credential injection or `disk_mib` quota. The [deployment guide](deploy/README.md#switching-providers) covers configuration, draining an existing backend and verifying the new one before admission.

## What it does

- **Templates with versions.** Image, size, lifetime, network and who may use it. A new version serves new sandboxes; those that run keep theirs. Roll back, disable, or revoke a version with its sandboxes.
- **Long commands.** They run in the background and outlive the caller and atoll itself. Read the output from any position, wait, or cancel a command with its children.
- **Files.** Upload, download, list and remove files, up to 512 MiB each. Uploads atomically replace the destination after a complete transfer, so an interrupted stream keeps the previous file.
- **Previews.** A link opens a web page that a program in the sandbox serves, WebSockets included, for a browser and for a limited time. Templates allow them, and they are off by default.
- **Fast starts.** A sandbox is made as soon as it is asked for. A template can also keep some running in advance, which are handed out in about 0.1 s: only as many as were asked for lately, and none while nobody uses it.
- **Credentials that no sandbox sees.** A template can have a password or token added to some HTTPS requests once they left the sandbox, by host, method and path: enough to fetch a private repository and not to push to it.
- **Networks closed by default.** A template opens single domains or the public Internet; never an internal network, the machine or another sandbox. No sandbox is handed out before `atoll verify` has shown that this holds, nor before its own policy is in force.
- **Quotas** on sandboxes, CPUs and memory, for each organization or person and for the whole machine.
- **No leaks.** Every sandbox is a lease in PostgreSQL. A creation or a command is never repeated after a crash, and a place in the quota is free again only when the sandbox is known to be gone, or cannot be there any more.

<p align="center"><a href="https://images.luminyra.dev/luminyra/github/atoll/demo.webp"><img src="https://images.luminyra.dev/luminyra/github/atoll/demo.webp" alt="Twelve applicants compete for one sandbox lease. After a failed deletion the slot remains reserved. Once the provider confirms the instance is gone, the next applicant can use it." width="760"></a></p>

## Use it from Go

The [SDK](sdk) needs the standard library alone:

```go
import atoll "github.com/luminyra/atoll/sdk"

client, err := atoll.New(atoll.Config{URL: "https://atoll.internal", Token: machine.Token})
box, err := client.Create(ctx, atoll.Order{Template: "python"})
defer box.Stop(context.WithoutCancel(ctx))

err = box.Upload(ctx, "/work/main.py", file)
cmd, err := box.Start(ctx, atoll.Run{Command: "python main.py", Dir: "/work"})
_, err = io.Copy(os.Stdout, cmd.Stream(ctx, 0))
result, err := cmd.Wait(ctx)
```

`machine` is a `MachineTokens` of [ward/sdk](https://github.com/luminyra/ward/tree/main/sdk), which signs a machine in; a user's access token works as well.

A [keel](https://github.com/luminyra/keel) agent works in the sandbox with the [tools](tools) Bash, BashOutput, KillShell, Read, Write, Edit, Glob, Grep and Preview, while it runs outside itself. They have the names and arguments of keel's own, so its permission rules hold for them:

```go
import "github.com/luminyra/atoll/tools"

agent := &keel.Agent{Model: model, Tools: tools.All(tools.Options{Sandbox: box}), Dir: "/work"}
```

## HTTP API

Every request carries `Authorization: Bearer` and a Ward access token. Errors are `application/problem+json`. What is not the caller's own answers like what does not exist, with 403.

| Request | |
|---|---|
| `GET /v1/templates` | The templates the caller may use |
| `POST /v1/leases` | Create a sandbox: `{"template","ttl_seconds","env"}`, with an `Idempotency-Key` |
| `GET /v1/leases/{id}/stats` | One sample of the running Docker work container. Includes the UTC sample time (`at`), `cpu` as a percentage of one core (null while warming up), `cpuLimit` in cores, working set `memory` and `memoryLimit` in bytes, `pids` and cumulative block I/O (`readBytes`, `writeBytes`). Excludes the network sidecar. Sampling does not keep an idle lease alive. |
| `GET /v1/leases` | The caller's latest 100 leases. Use `?active=true` to exclude ended leases before applying the limit. Filtered responses include `active_only: true`. |
| `GET /v1/leases/{id}?wait=30s` | One sandbox, once it runs or `wait` is over |
| `POST /v1/leases/{id}/extend` | `{"ttl_seconds"}` from now, up to the template's `max_ttl` |
| `DELETE /v1/leases/{id}` | End it |
| `POST /v1/leases/{id}/commands` | Start `{"command","dir","env","timeout_seconds"}`, with an `Idempotency-Key` |
| `GET /v1/leases/{id}/commands`, `GET …/commands/{cid}?wait=30s` | The commands; one of them, once it ended or `wait` is over |
| `GET …/commands/{cid}/output?cursor=0&wait=30s` | `{"data","cursor","done"}`: output from a position, in base64, and the next position |
| `POST …/commands/{cid}/cancel` | End it with its children |
| `PUT`, `GET`, `DELETE /v1/leases/{id}/files?path=/work/a` | Write, read, remove a file |
| `GET /v1/leases/{id}/files/list?dir=/work` | What a directory holds, up to 5000 entries |
| `GET /v1/leases/{id}/files/real?path=/work/a` | Where a path leads: `{"path"}`, without symbolic links |
| `POST /v1/leases/{id}/previews` | A link to a port: `{"port","ttl_seconds"}`, an hour by default, answers `{"id","url","expires_at"}`. Whoever has the `url` gets in |
| `GET /v1/leases/{id}/previews`, `DELETE …/previews/{pid}` | The open links, without their URLs; close one |

```sh
base=http://127.0.0.1:9148/v1/leases; auth="Authorization: Bearer $WARD_TOKEN"
curl -H "$auth" -H 'Idempotency-Key: one' -d '{"template":"python"}' "$base"
curl -H "$auth" "$base/$id"                       # until its state is running
curl -H "$auth" -H 'Idempotency-Key: c1' -d '{"command":"python -V"}' "$base/$id/commands"
curl -H "$auth" "$base/$id/commands/$cid?wait=30s"
curl -H "$auth" -X DELETE "$base/$id"
```

A command ends as `succeeded`, `failed`, `timed_out` or `canceled`, or as `unknown` when atoll lost track of it. An unknown command may have run: atoll does not start it again, and its caller decides.

Creating and extending needs the Ward role `sandbox_builder`, in the app and in the organization the caller acts in, which atoll asks Ward for each time. Everything else needs a valid token of the one who created the sandbox. Whoever loses the role, or is disabled, thus gets no new sandbox at once, and cannot use the old ones once the token expired. **The old ones, and the commands in them, run on until they expire**, up to 24 hours; an operator ends them with `atoll lease stop --actor`.

**Whom Ward deletes loses their sandboxes at once**, in every organization of the app, and so does a deleted machine. atoll hears of it with `[ward.events]`, over NATS JetStream, or `[ward.webhook]`, on the internal listener, or both; without either, it warns at startup, and the sandboxes run on until they expire. The leases end with the reason `revoked`, and their places in the quota are free once the backend confirmed that the sandboxes are gone. No token of theirs gets another sandbox, the previews of these sandboxes close at once, whoever has the link or its cookie, and the audit trail has `caller.delete`, a `lease.stop` for each and a `quota.clear` where the user had limits of their own, which are gone. The history of their leases stays, without what ran in them, which atoll never keeps.

**When Ward deletes an app**, with `app.deleted`, atoll asks Ward whether the app is gone, and then ends every sandbox of it as above, in all of its organizations, and admits no other. The limits of its own and its access to templates are gone, and the audit trail has `app.delete`. The event comes over NATS, and to a webhook of Ward's own configuration, whose secret goes in `ward.webhook.secrets`; the app's own webhook at Ward cannot hear of it. Take the app out of `auth.apps` when you next change the configuration.

- A sandbox whose creation the backend never confirmed, and which it cannot find either, keeps its place until ten minutes after the lease's time, at most about a day.
- When the backend refuses a creation just as its caller is deleted, the lease ends with `refused`, not `revoked`.
- If atoll missed the event, such as in an outage longer than Ward keeps its events, `atoll caller delete APP` finds it out: it asks Ward about every user and machine of the app who has active sandboxes or a quota of their own, with the app's key in `ward.secret_keys`, which must only read, `rk_` (atoll does not start with a full one, `sk_`, and `atoll check` asks Ward whether each key is its app's and only reads), and lists those whom Ward deleted. With `-yes` it does what the event would have done; IDs after the app limit it to those. bell, till, coffer and mast share [the rules](https://github.com/luminyra/ward/tree/main/sdk#users-deleted-unheard): whoever Ward gives no clear answer about is left alone, and **do not use `-yes` after Ward was restored from a backup** before you compared the lines. It ends with 0 when all was listed or ended, 1 when somebody was left unsettled, and 2 for a mistake in the arguments or the configuration. `atoll lease stop --actor ID` ends somebody's sandboxes without asking Ward.

## Operate it

[deploy/README.md](deploy/README.md) goes through a deployment, with samples of every file. In short:

```sh
atoll -config atoll.toml                     # serve
atoll verify                                 # try the isolation of the backend; needed before the first sandbox
atoll template publish template.toml         # also list, rollback, disable, enable, revoke
atoll quota set APP/org/ORG 10 16 32768      # sandboxes, CPUs, MiB; clear takes it back
atoll lease list                             # who has what; lease stop ID, --actor or --tenant ends it
atoll review                                 # leases whose sandbox nobody can find
```

`atoll -h` lists every setting, each a flag, an `ATOLL_` variable or a line of the TOML file. `/livez`, `/readyz` and `/metrics` are on `internal.addr`. The metrics `atoll.leases`, `atoll.lease.start.duration`, `atoll.lease.refusals` and `atoll.disk.free` tell how full it is and why it refuses. With `[discovery]` atoll registers in Consul and finds Ward by name, and with `[identity]` it serves mutual TLS and proves itself to Ward. Operators' changes are recorded, in the transaction that makes them, in a chained audit trail of [wake](https://github.com/luminyra/wake).

Known limits, which the deployment guide explains: one sandbox can fill the disk of all, so Docker's data needs a partition of its own; atoll uses Docker's socket, which makes it root on the machine; templates cannot open internal networks; a process that leaves its process group survives a cancel until the sandbox ends.

### Upgrade from v0.1.0

This is an offline, one-time upgrade for the original single-template release. Normal startup still refuses its migration checksum. The command accepts only a single completed `0001_init.sql` with SHA-256 `8811a90f78513fc668c71b3f59545117021aaef5fd78472ba2f070c17f8c710f`. Never edit the migration receipt to force a match.

1. Stop new requests. Keep the old controller and its original backend available until every lease has ended. Investigate uncertain creates with the old `atoll review` and follow the old `resolve-absent` procedure with independent evidence. An expiry alone does not prove absence.
2. Stop all controllers, verify with the provider that no creation or sandbox remains, and keep a reference to that check. Back up the database and verify that it restores. Inspect the old schema with the account that owns it.

   ```sql
   SELECT current_database(), current_schema(), backend, revision FROM controller_binding WHERE singleton;
   SELECT id, desired, actual FROM leases WHERE desired <> 'gone' OR actual <> 'gone';
   ```

3. The second query must return no rows. Use the new binary and current configuration with the same database and schema. Pass the exact old binding from the first query, including the provider type prefix. Use a non-secret evidence reference of 1 to 256 bytes. The command checks the database and records the operator's database login and evidence in the chained audit trail. It does not contact the provider.

   ```sh
   atoll upgrade-v0.1.0 "$OLD_BACKEND" "$OLD_REVISION" "$EVIDENCE_REF" -config "atoll.toml"
   ```

4. The archive, migrations 0001–0005, replay protection and `schema.upgrade` event commit together. An error before commit rolls everything back. If the connection drops, check the migration receipts and audit event before proceeding. A second upgrade is refused. To go back after commit, keep controllers stopped and restore the backup before admitting any new leases.
5. Start the new controller with the current configuration. Run `atoll verify` and publish templates with explicit resource limits and access grants. The old schema did not store enough information to reconstruct them.

Operators can query the original rows in `v010_leases`, `v010_lease_resolutions`, `v010_controller_binding` and `v010_cask_migrations`. Keep these read-only tables in the same schema and keep the service account's read access to `v010_leases`. The tenant API shows current leases only. An old request has no reliable input fingerprint. Its original tenant, actor and idempotency key remain reserved even after a restart. Once admission checks pass, reuse returns HTTP 409. Use a new key for a new sandbox.

Run `sh integration.sh -run TestUpgradeV010` for the migration regression tests in a disposable PostgreSQL database. With an existing test server, set `ATOLL_TEST_DATABASE_URL` and run `go test -race -count=1 -tags integration -run TestUpgradeV010 .`. Each test creates and drops its own schema.

## Embed it

`atoll.New` returns the controller for a program of your own, with any `atoll.Provider`. `Service.Handler` serves the API, `Job`, `WatchJob`, `DiskJob`, `ReapJob`, `WarmJob` and `Dispatch` keep it running, and `OpenOperator` is the operators' part. Every use case and transition is a [writ](https://github.com/luminyra/writ) command, which `Config.Layers` wrap. `CallerDeleted` ends the sandboxes of whom Ward deleted. `Attach` and `Record` tie a lease to a worker that connects through a [crew](https://github.com/luminyra/crew) hub.

A provider can implement `isle.StatsProvider` to report workload usage. Atoll
checks the caller and lease, matches the provider instance to that lease and
checks the lease again after sampling. Both local Docker adapters verify container ownership and sample the workload through the Docker Engine.

## Test it

Unit tests for native Docker use a simulated Engine. To also run the lifecycle check against a disposable local Engine, set `ATOLL_NATIVE_TEST_SOCKET` to its absolute Unix socket path and run `go test ./internal/adapter/provider/dockernative -run TestDockerEngineLifecycle -count=1`.

```sh
make check                    # unit tests, and the controller on a PostgreSQL in Docker
sh integration/run.sh -v      # acceptance: real Docker, Ward, PostgreSQL and a keel agent
```

The acceptance tests need Docker 28, start up to four sandboxes of 128 MiB at a time and take about six minutes. `ATOLL_TEST_LONG=10m sh integration/run.sh -timeout 20m -run TestLongCommand` runs the long command for ten.
