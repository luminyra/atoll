# Deploying atoll

atoll runs sandboxes for **people and agents that you trust**, on **a Linux machine that does nothing else**, with Docker.

**Code of external users is not supported.** Containers share the kernel of the machine: whoever finds a hole in it leaves the sandbox and controls the machine, with every other sandbox on it. An agent that you trust may be talked into running something hostile, and this setup is meant to hold that in; it is not meant for people who attack it on purpose. That takes a virtual machine for each sandbox, such as Kata Containers, which atoll does not verify yet. `users = "internal"` in atoll's configuration confirms that you read this. atoll does not start without it, and takes no other value.

**This setup is not ready for production until you have checked it on your machine.** It was developed and tested on a Mac with Docker in a virtual machine. The whole of it has never run on Linux. Go through [Before going live](#5-before-going-live) on the target machine first.

## 1. The machine

- Nothing else runs on it: no database, no Ward, no Coffer, no CI. No credentials lie on it but atoll's own. atoll controls Docker, which makes it root.
- **Nobody logs in but its operators.** Whoever may use Docker is root in every sandbox, and on the machine.
- It uses cgroup v2, as current distributions do. `atoll verify` reads the limits there.
- It has no way into other machines: no SSH keys, no cloud role. If it is a cloud instance, turn its metadata service off or require tokens with a hop limit of 1.
- **Docker's data has a partition of its own**, such as `/var/lib/docker` on a separate disk, and `disk.separate_partition = true` tells atoll so. Do not go live without it. A sandbox that fills the disk then does not take the machine down. It still leaves nothing for the other sandboxes: see [Disk](#disk).
- Docker limits its logs, which it does not by default. In `/etc/docker/daemon.json`:

  ```json
  { "log-driver": "json-file", "log-opts": { "max-size": "10m", "max-file": "3" } }
  ```

  It holds for containers created after Docker was restarted.
- The firewall lets in what your operators need and atoll's TLS port, and nothing else. Mind that Docker opens the ports it publishes past `ufw`; atoll publishes the ports of sandboxes on loopback alone.

As a second line behind the sandboxes' own policy, forbid Docker's network the machine and the internal networks. These rules are an example that has not been tested; the policy that atoll verifies does not depend on them:

```sh
iptables -I INPUT -i docker0 -m conntrack --ctstate NEW -j DROP
for net in 10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 169.254.0.0/16 100.64.0.0/10; do
  iptables -I DOCKER-USER -i docker0 -d "$net" -m conntrack --ctstate NEW -j DROP
done
```

If the machine's name server is in one of these networks, allow port 53 to it first.

## 2. Select the sandbox provider

The top-level TOML setting `provider` selects the runtime at startup. Both local modes use `docker.socket` and `docker.pids`. Access to this socket gives the controller administrator privileges on the Docker host.

| Value | Runtime | Configuration |
|---|---|---|
| `docker` | Local Engine with OpenSandbox agent and network sidecar | Existing local Docker configurations retain their behavior. Docker Engine 28 or later is required. |
| `cubesandbox` | MicroVM on a self-hosted Cube cluster | Follow the [CubeSandbox guide](cubesandbox.md) for CubeAPI, CubeProxy, template IDs and disk monitoring. |
| `docker-native` | One offline workload container, managed through the Engine API | Local Unix socket and Docker Engine 25 or later, supporting API 1.44. Omit `docker.agent_image`, `docker.sidecar_image`, preview URLs and credentials. |
| `opensandbox` | OpenSandbox server | Configure `origin` and `provider_key` as described in the [server guide](opensandbox.md). |

All four providers publish uploads by renaming a fully transferred file from a private directory inside the destination's parent. Workload images must provide a POSIX shell, GNU or BusyBox-compatible `stat -c` and `mv -T`, and the standard `mkdir`, `rmdir`, `rm`, `chmod` and `chown` utilities. The upload identity needs write access to the parent directory and any existing destination. A final symlink, directory or special file is rejected. Existing owner, group and ordinary permission bits are preserved. A replacement is a new inode, so hard links still refer to the old file and extended attributes, ACLs and privilege bits are not copied. New files use the helper's umask. A controller or guest crash can leave a hidden `.atoll-upload-*` staging directory until the sandbox is deleted.

### Native Docker for offline work

Keep the common Ward, database, network, capacity and disk settings in [atoll.toml](atoll.toml). Change the existing top-level `provider` to `"docker-native"` and point `docker.socket` at your local Unix socket. On a development Mac the socket path can be read with `docker context inspect --format '{{.Endpoints.docker.Host}}'`. Enter the absolute path following `unix://`. **Confirm the Docker data partition on the deployment host before setting `disk.separate_partition = true`.** Native mode has no verified writable disk quota, so Atoll requires this confirmation for admission.

Choose the Ward app ID in [template-offline.toml](template-offline.toml), then use that template in the deployment commands below. Its official Alpine image is pinned by digest. Docker pulls missing images from the registry. To run a disconnected host, preload the template and probe images by digest. A running sandbox has only loopback. Bake compilers, interpreters and dependencies into your template image ahead of time.

- The container runs as UID/GID 65534. Its root filesystem is read-only. The default directory is `/work`. It and `/tmp` are writable tmpfs mounts, each capped at half of `memory_mib`. Files, command output and processes share the sandbox's memory allowance. These files are lost when Docker stops the container. A controller restart leaves a running container intact.
- Use a Linux image with `/bin/sh` and the command and file utilities provided by Alpine 3.23 BusyBox. An image that declares Docker `VOLUME` is rejected because the anonymous volume would fall outside the sandbox's storage limits. Docker receives CPU, memory and PID limits, all Linux capabilities are dropped, privilege escalation is disabled, and no ports or host volumes are requested.
- Command execution needs the Alpine BusyBox shell and utilities, including `/bin/sh`, `setsid`, `mkfifo`, `head -c`, `tail -c`, `wc`, `sleep`, `timeout`, `date`, `touch`, `mv` and `env`. For file operations the image must also provide `mkdir`, `cat`, `rm` and `stat -c` with `%f`, `%s` and `%Y`. Upload and download accept regular files and reject a final symbolic link. Removing a symbolic link removes the link itself. Directories cannot be removed through the file API.
- Offline templates leave `public`, `domains`, `credentials`, `previews`, `warm` and `disk_mib` empty or zero. Requests for these features are refused. Commands, file transfers, lease renewal and workload metrics are available. The controller periodically removes expired containers, including after its own restart.
- `atoll verify` creates two offline sandboxes. It checks loopback-only interfaces, separate network namespaces and cgroup v2 CPU, memory and PID limits. A false `disk` result is expected because per-template disk quotas are unsupported. Credential verification does not run for this mode.

### Local Docker with OpenSandbox components

Install Docker Engine 28 or later. atoll starts the sandboxes itself, with two images of [OpenSandbox](https://github.com/alibaba/OpenSandbox) that it names by their digests: the agent, which runs commands inside a sandbox, and the sidecar, which enforces its network policy. No other service is needed.

- **atoll needs Docker's socket, which makes it root on the machine.** Run it on the machine itself, as a user of its own in the group `docker`, and let nobody else into that group.
- A sandbox is two containers, `isle-…` and `isle-net-…`, with the label `isle-owner=atoll`. The ports they publish are on loopback and ask for a token.
- `docker.pids` limits the processes of a sandbox, 1024 by default.
- To use other images, name them by their digests in `docker.agent_image` and `docker.sidecar_image`. Keep them of OpenSandbox release-1.3.0 or later.

While a sandbox runs, check from another machine that Docker opens nothing to the outside:

```sh
nmap -Pn -p 1024-65535 THE_MACHINE   # must find no open port of a sandbox
```

To let an OpenSandbox server start the sandboxes instead, see [opensandbox.md](opensandbox.md).

### Switching providers

A provider change takes effect when Atoll restarts. Live containers, commands and files remain with the backend that created them. Use the following procedure in either direction.

1. Pause new creates and extensions at your client or ingress. Keep the current controller running with its original configuration so active leases can finish and cleanup can complete.
2. Use `atoll lease list` and `atoll review` with the old configuration. Wait for leases to end or explicitly stop the specific leases you intend to retire. Confirm their removal with the old provider, including any pending creations. Disable incompatible templates before reopening admission.
3. Stop the old controller after draining. Select the new `provider` in the TOML file and run `atoll check -config atoll.toml`. Start Atoll with that same file. The backend identity includes the provider. A lease still bound to a different backend blocks startup. Changing `backend_id` does not migrate a lease.
4. Run `atoll verify -config atoll.toml` against the new backend. Publish a compatible template and test a lease with a Ward caller before resuming traffic. For `docker-native` use `atoll template publish template-offline.toml -config atoll.toml`. Switching back requires draining and verifying again.

## 3. Ward

- Set `enabled = true` under `[authz]` in its configuration. Ward looks nobody up for atoll otherwise: whoever wants a sandbox gets a 503, and atoll's log names the setting.
- Turn on the platform identity, and give atoll its own under `[identity]`. Without it, atoll shares Ward's public rate limit of 60 calls a minute.
- Give the role `sandbox_builder` to the users and machines that may have sandboxes: in the app, and in the organization when they act in one.

## 4. atoll

Fill in [atoll.toml](atoll.toml). In `network.hosts` name **every public address of the machine**, IPv4 and IPv6, and any that a router or the cloud translates to it. atoll denies all internal networks by itself, but cannot find these out. It refuses addresses of examples, and private ones alone unless `network.no_public_address = true` confirms that nothing on the Internet leads to the machine.

For OpenSandbox-backed modes, if the machine's name servers are public, such as 8.8.8.8, name them there too. The sidecar lets every sandbox connect to its name servers, on every port, even one that shall reach nothing: a name server that also answers on port 443 is a way out for data. Names still resolve when the address is denied. `atoll verify` fails until it is.

atoll's own `addr` is on loopback. Requests carry access tokens, so atoll refuses an address that others reach, unless `[identity]` serves TLS on it or `behind_tls_proxy = true` confirms that only a TLS proxy gets there. Then:

```sh
atoll check -config atoll.toml
atoll -config atoll.toml &         # serves, but hands out no sandboxes yet
atoll verify -config atoll.toml    # run against the selected backend
atoll template publish template.toml -config atoll.toml   # docker with OpenSandbox components
# For docker-native, publish template-offline.toml instead.
```

For the OpenSandbox-backed modes, `atoll verify` starts a sandbox of each kind and tries what none may do: reach the machine, the metadata service, the internal networks and each other. It prints each test and stores the result with the time, the operator, the backend and its version: that of Docker, with the two images and `docker.pids`. **Until `network`, `peers` and `resources`, the limits on processes and memory, pass, atoll answers every creation with 503.** So it does while `disk` is false and `disk.separate_partition` is not set. The command then ends with an error. The same happens after a change of that version, of `backend_id` or of `network.hosts`; run it again then, and after every change of the machine's network or of an image. A failure under `limits` only warns.

**Compare `tried` in its output with the machine's addresses.** A connection to an address that nobody has times out, just like one that the policy stops: a wrong address in `network.hosts` looks fine.

After that atoll asks the backend for the policy of each sandbox, before anyone may use it and every 30 seconds. One whose policy is not in force is deleted, with the reason `network_unenforced`.

Keep the login that runs the operators' commands apart from the one that atoll serves with: its name is what the audit trail shows.

### Fast starts

This warm pool is available with the local `docker` provider.

A new sandbox takes a few tenths of a second, and seconds when many are asked for at once. With `warm = 3`, a template keeps up to three that run already, and one of them is handed out in about 0.1 s.

- **They take memory while they wait**: about 13 MiB each, or 70 MiB with credentials, before anything runs in them. atoll keeps as many as were asked for in the last `leases.warm_for`, 30 minutes, up to `warm`, and none after that. The first sandbox after a quiet time is thus made on demand.
- Each counts in full towards `[capacity]`, and none is kept where a sandbox that somebody asks for would not fit.
- A sandbox is never used twice. The next one is ready about a second after one was handed out.
- They stop with atoll. If it crashes, the next one deletes them as it starts, and makes others.

### Previews

A preview is a link to a port of a sandbox, such as a development server's. They are off until you set `preview.url`, and a template must say `previews = true`. They need:

- **A domain with nothing else on it**, such as `*.preview.example.net`: a DNS record for all names beneath it that leads to the proxy, and a certificate for them. The pages are the sandboxes'. On a domain of your other sites they could set cookies for those.
- **A proxy that serves TLS** and passes requests for these names on to `preview.addr`, 127.0.0.1:9150, with the `Host` header as it came, WebSockets, and no cache. It must not log the query of `/.atoll/open`, which holds the secret of a link.
- **Docker on the same machine.** atoll reaches the ports where Docker publishes them on loopback.

Each preview has a name of its own. The link sets a cookie for that name only, and the sandbox does not see it. Try it on your own machine with `url = "http://*.localhost:9150"`.

**Whoever has a link gets in**, without signing in to Ward, until it expires, a day at most, is closed, or the sandbox ends. It also stays open when its maker loses access: end their sandboxes, as [below](#access). **A preview is a way out for data**, whatever the template's network: the page runs in the visitor's browser and can send what the sandbox knows anywhere. Nothing is logged of the visits.

### Credentials

A template can have atoll sign in to a site for its sandboxes, such as to fetch a private repository or package. The sidecar adds a header to the requests that the template names, once they left the sandbox. [template.toml](template.toml) has a sample. The values are in `[credentials]` of atoll's configuration, or better in a file of their own, which only atoll and the operators read:

```toml
# credentials_file = "/etc/atoll/credentials.toml"
github-read = "x-access-token:github_pat_…"
github-read-pack = "x-access-token:github_pat_…"
```

Restart atoll after a change, then publish the template; the operators' commands read the same configuration. Running sandboxes keep the values they started with: to withdraw one, revoke it at its issuer.

- **Nothing in the sandbox reads a value**, and atoll stores and logs none. Whoever may use Docker can get at it, as it is in the memory of the sidecar.
- **Whoever may use the template can use the credential**, for all that its methods and paths allow. Take an account of its own with as few rights as will do, name the narrowest paths, and give the template to nobody else.
- A site that repeats what it was sent gives the value to the sandbox. Name no such path.
- It works for HTTPS on port 443 only, not for Git over SSH. A template with credentials needs `domains`, and cannot be `public`.
- The sandbox trusts a certificate of its sidecar's, with which the sidecar reads the requests to these hosts. Python, Node, Git, curl and what uses the list of the system know it; Java and programs with a list of their own may refuse the connection.
- Such a sandbox takes a second or two more to start, and its sidecar about 60 MiB of memory.

**`atoll verify` tries to steal a credential**, by naming one host to the sidecar and another in the request. OpenSandbox's sidecar falls for it unless an experimental setting is on, which atoll turns on. Until `credentials` is true, templates with credentials are answered with 503; others are not affected.

## 5. Before going live

The native provider has been exercised against a local Docker Engine on macOS. Production acceptance on your Linux host still requires the following checks with its final configuration.

- [ ] Run `atoll verify`. `network`, `peers` and `resources` must be true, and `limits` without warnings.
- [ ] For native Docker, run the opt-in Engine test on a disposable daemon. Set `ATOLL_NATIVE_TEST_SOCKET` to its Unix socket path and run `go test -count=1 ./internal/adapter/provider/dockernative -run TestDockerEngineLifecycle`. Exercise a command, cancellation, file upload/download, stats and lease expiry with a Ward caller using the offline template.
- [ ] For the original local Docker provider, run the acceptance tests of this repository there, before the machine serves anybody: `ATOLL_TEST_LONG=10m sh integration/run.sh -timeout 40m -v`. They take a quarter of an hour, start servers of their own, and refuse to run if atoll has sandboxes on the machine.
- [ ] Compare `tried` in the output of `atoll verify` with the real addresses of the machine, and with those that a router or the cloud translates to it. A wrong address passes: atoll cannot tell it from one that is blocked.
- [ ] If the machine uses public name servers, put them into `network.hosts` and check that a sandbox still resolves names. This was tested with a simulated name server only.
- [ ] Give Docker's data a partition of its own, then set `disk.separate_partition = true`, and limit the size of Docker's logs. The setting is your word: atoll does not check the partition.
- [ ] Scan the machine from another one while a sandbox runs. No port of a sandbox may answer.
- [ ] Check that nobody but atoll and the operators is in the group `docker`, and that nobody else can log in.
- [ ] Turn on the platform identity between atoll and Ward, and create a sandbox through it. This has not been tested together.
- [ ] If you serve previews: open one through the proxy from another machine, with a page that uses a WebSocket. Check that a second browser without the link gets a 401, and that port 9150 does not answer from outside. The proxy has not been tested.
- [ ] If templates have credentials: `credentials` must be true in the output of `atoll verify`. Fetch what they are for in a sandbox, and check that it cannot be changed, such as with `git push`.
- [ ] Check the firewall rules above, if you use them. They have not been tested.

Later, after a change of the probe image, run `atoll verify` again by hand. atoll does not notice such a change.

## What to know

### Network

A template opens domains, or the public Internet, or nothing. **It cannot open an internal network**, not even through a name that resolves into one. A service that sandboxes need, such as a package mirror, must have a public address. An open domain is also a way out for data: whoever can push to GitHub from a sandbox can push anything. It opens every port of the addresses that the name resolves to, and with them perhaps other sites of the same CDN.

In the OpenSandbox-backed modes each sandbox has a sidecar container that enforces its policy. It takes about 6 MiB of memory, 512 MiB at most, which `[capacity]` does not count.

### Disk

**One sandbox can fill the disk of all.** Docker enforces `disk_mib` only on some file systems, such as XFS with `pquota` under overlay2, and there only for the container's own files. Elsewhere it refuses to start a sandbox with a limit. The limit does not hold for files that Docker mounts, such as `/etc/hostname`. `atoll verify` writes past the limit in all of these. Expect `"disk": false`, with every file system: that is why atoll wants the partition confirmed. atoll does not look at what each sandbox uses, so it cannot stop the culprit. It reads the free space every `disk.interval` and admits no new sandbox below `disk.min_free_mib`. That is no protection: a sandbox can write 10 GiB between two readings. Watch the metric `atoll.disk.free`, find the culprit with `docker ps --size` and `docker system df -v`, and stop it with `atoll lease stop`.

### Commands

- **A command that starts as many processes as `docker.pids` allows can lose its own sandbox.** OpenSandbox's agent runs inside, under the same limit, and dies when it cannot start a thread. The sandbox then ends as `failed`, with its files. Other sandboxes are not affected.
- atoll stores no command, environment, output or file content, only states, exit codes, times and a hash. The environment of a sandbox is stored until the sandbox starts.
- **The rest of the system keeps some of it.** atoll turns off the log of the agent, which would have every command line. The sidecar's log in Docker, 1 MiB at most, has the names that a sandbox looked up. If the machine collects logs, leave out the containers `isle-*`.
- Environment variables, commands and files are **no place for secrets**, which [credentials](#credentials) are for: everything in the sandbox reads them, and so does whoever may use Docker.
- Canceling, and the timeout, end a command's process group. A process that leaves it, as `setsid` does, runs on until the sandbox ends.
- The output lies in the sandbox. A command found over `commands.output_mib` is canceled, at most `commands.watch` later; until then it may have written more.

### Access

atoll checks tokens with Ward's public keys and asks Ward itself for creations and extensions only. Whoever loses access gets no new sandbox at once, and can use the ones they have until their token expires, 15 minutes by default. **That does not end the sandboxes.** What runs in them goes on, with its network, until they expire: up to 24 hours. Nobody but an operator can end them before, not even their owner once moved to another organization. So, after disabling somebody in Ward:

```sh
atoll lease list --actor 0198c0de-…        # or --tenant APP/org/ORGANIZATION
atoll lease stop --actor 0198c0de-…        # or one ID, or --tenant
atoll lease stop --actor machine_…         # for a machine
```

The ID of a user is a UUID, such as `0198c0de-0000-7000-8000-000000000001`, and that of a machine starts with `machine_`. **If no active sandbox matches, `atoll lease stop` stops nothing and fails** with a status other than 0: the ID may be mistyped, or there is nothing left to stop. `atoll lease list` tells.

Disable them in Ward first, or they may start another. Each end is in the audit trail as `lease.stop`, with the operator's name, and the lease's `end_reason` is `operator`. `atoll template revoke` ends every sandbox of a template's version, whoever it belongs to.

Whom Ward **deletes** needs none of this if atoll hears of it. Turn on one way, or both; an event that comes twice is acted on once:

```toml
[ward.events] # Ward publishes to NATS JetStream, and atoll reaches it
enabled = true
nats = { url = "nats://nats.example.com:4222", creds_file = "/etc/atoll/nats.creds" }

[ward.webhook] # or a webhook subscription of Ward's to http://atoll…:9149/hooks/ward, for user.deleted and machine.deleted
secrets = ["whsec_…"] # better in ATOLL_WARD_WEBHOOK_SECRETS
```

The credentials need to create and read the durable consumer `atoll` of the stream `WARD_EVENTS`, on `ward.events.*.*.deleted`. The webhook is on `internal.addr`, which Ward then has to reach, over a private network: `/metrics` is there too. Their sandboxes end with the reason `revoked` within a few seconds, and they get no others. Users deleted while neither was on are not caught up with once NATS no longer has the events: end their leases as above.

### Crashes

atoll can be killed at any time: nothing is created twice and no command is started twice. A command whose start was interrupted is `unknown`, and its caller decides. A creation whose outcome nobody knows keeps its place in the quota until it is found, or until ten minutes after its expiry with three lookups that found nothing. `atoll review` lists what is unresolved.

While atoll is down, nothing ends the sandboxes that expire: they go within half a minute of its return. For manual cleanup, identify the specific container IDs belonging to the affected lease and verify the labels and backend first. Both local providers use the `isle-owner=atoll` label. Native containers additionally have `io.luminyra.atoll.provider=docker-native`. If Docker lost its containers for good, release the leases with `atoll resolve-absent`.
