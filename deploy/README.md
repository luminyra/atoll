# Deploying atoll

atoll runs sandboxes for **people and agents that you trust**, on **a Linux machine that does nothing else**, with OpenSandbox on Docker.

**Code of external users is not supported.** Containers share the kernel of the machine: whoever finds a hole in it leaves the sandbox and controls the machine, with every other sandbox on it. An agent that you trust may be talked into running something hostile, and this setup is meant to hold that in; it is not meant for people who attack it on purpose. That takes a virtual machine for each sandbox, such as Kata Containers, which atoll does not verify yet. `users = "internal"` in atoll's configuration confirms that you read this. atoll does not start without it, and takes no other value.

**This setup is not ready for production until you have checked it on your machine.** It was developed and tested on a Mac with Docker in a virtual machine. The whole of it has never run on Linux. Go through [Before going live](#5-before-going-live) on the target machine first.

## 1. The machine

- Nothing else runs on it: no database, no Ward, no Coffer, no CI. No credentials lie on it but atoll's own. The OpenSandbox server controls Docker, which makes it root.
- **Nobody logs in but its operators.** Every local user and process is as good as root in every sandbox: neither OpenSandbox's proxy into the sandboxes nor the ports that Docker publishes on loopback ask for a password.
- It uses cgroup v2, as current distributions do. `atoll verify` reads the limits there.
- It has no way into other machines: no SSH keys, no cloud role. If it is a cloud instance, turn its metadata service off or require tokens with a hop limit of 1.
- **Docker's data has a partition of its own**, such as `/var/lib/docker` on a separate disk, and `disk.separate_partition = true` tells atoll so. Do not go live without it. A sandbox that fills the disk then does not take the machine down. It still leaves nothing for the other sandboxes: see [Disk](#disk).
- Docker limits its logs, which it does not by default. In `/etc/docker/daemon.json`:

  ```json
  { "log-driver": "json-file", "log-opts": { "max-size": "10m", "max-file": "3" } }
  ```

  It holds for containers created after Docker was restarted.
- The firewall lets in what your operators need and atoll's TLS port, and nothing else. Mind that Docker opens the ports it publishes past `ufw`; `publish_host` below keeps them on loopback.

As a second line behind the sandboxes' own policy, forbid Docker's network the machine and the internal networks. These rules are an example that has not been tested; the policy that atoll verifies does not depend on them:

```sh
iptables -I INPUT -i docker0 -m conntrack --ctstate NEW -j DROP
for net in 10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 169.254.0.0/16 100.64.0.0/10; do
  iptables -I DOCKER-USER -i docker0 -d "$net" -m conntrack --ctstate NEW -j DROP
done
```

If the machine's name server is in one of these networks, allow port 53 to it first.

## 2. OpenSandbox

Install server 1.3.0 from [opensandbox-requirements.txt](opensandbox-requirements.txt), which fixes it and all it needs by hash:

```sh
uv venv /opt/opensandbox-server
uv pip install --python /opt/opensandbox-server --require-hashes -r opensandbox-requirements.txt
OPENSANDBOX_SERVER_API_KEY=... /opt/opensandbox-server/bin/opensandbox-server --config opensandbox.toml
```

[opensandbox.toml](opensandbox.toml) is for atoll alone: a sandbox of another application, without a network policy, could reach into atoll's. Two settings decide whether sandboxes are contained, and OpenSandbox's defaults are wrong for both:

| Setting | Default | Needed |
|---|---|---|
| `egress.mode` | `dns`: a sandbox reaches any address, and through port 44772, which asks for no password, runs commands as root in the others | `dns+nft` |
| `docker.publish_host` | every address of the machine, so that others reach that port from outside | `127.0.0.1` |

`docker.pids_limit` must be set too, or one sandbox can use up the processes of the machine; atoll admits none without.

The images of the agent, `runtime.execd_image`, and of the sidecar that enforces the network policy, `egress.image`, are named by their digests, as is atoll's `probe_image`. Keep it that way: the sidecar has more rights than a sandbox. **Run `atoll verify` again after changing any of the three**: atoll sees a new version of the server, but not a new image. The agent is release-1.3.0; the `v1.1.0` of OpenSandbox's example keeps about 50 KB of the sandbox's memory for every request: watching one command for ten minutes ended a sandbox of 128 MiB. `atoll verify` warns of it, under `limits`.

atoll finds a wrong `egress.mode` by itself. **It cannot see a `publish_host` that is wrong**: check that from another machine, while a sandbox runs:

```sh
nmap -Pn -p 40000-60000 THE_MACHINE   # must find no open port
```

### On another machine

atoll and OpenSandbox belong on one machine, and `origin` on loopback: atoll refuses any other. **The API key does not protect the sandboxes.** OpenSandbox checks it when sandboxes are listed, created and deleted, but not on `/v1/sandboxes/{id}/proxy/`, where whoever knows an ID runs commands as root and reads files. If they must be apart, let the server listen on loopback all the same and either

- lead a tunnel, such as WireGuard or SSH, from a loopback port of atoll's machine to it, or
- put a reverse proxy with TLS in front that refuses every request without the right `OPEN-SANDBOX-API-KEY` header, which atoll sends with each, or without a client certificate; then set `allow_remote_origin = true`. The origin must then be `https`: over `http`, the API key, every command and every file would cross the network in the clear, and atoll refuses it.

`atoll verify` compares `network.hosts` with the addresses of the machine it runs on if `origin` is on loopback. With a tunnel or a proxy it does not know the right ones: compare them yourself.

## 3. Ward

- Set `enabled = true` under `[authz]` in its configuration. Ward looks nobody up for atoll otherwise: whoever wants a sandbox gets a 503, and atoll's log names the setting.
- Turn on the platform identity, and give atoll its own under `[identity]`. Without it, atoll shares Ward's public rate limit of 60 calls a minute.
- Give the role `sandbox_builder` to the users and machines that may have sandboxes: in the app, and in the organization when they act in one.

## 4. atoll

Fill in [atoll.toml](atoll.toml). In `network.hosts` name **every public address of the machine**, IPv4 and IPv6, and any that a router or the cloud translates to it. atoll denies all internal networks by itself, but cannot find these out. It refuses addresses of examples, and private ones alone unless `network.no_public_address = true` confirms that nothing on the Internet leads to the machine.

If the machine's name servers are public, such as 8.8.8.8, name them there too. OpenSandbox lets every sandbox connect to its name servers, on every port, even one that shall reach nothing: a name server that also answers on port 443 is a way out for data. Names still resolve when the address is denied. `atoll verify` fails until it is.

atoll's own `addr` is on loopback. Requests carry access tokens, so atoll refuses an address that others reach, unless `[identity]` serves TLS on it or `behind_tls_proxy = true` confirms that only a TLS proxy gets there. Then:

```sh
atoll check -config atoll.toml
atoll -config atoll.toml &         # serves, but hands out no sandboxes yet
atoll verify -config atoll.toml    # up to a minute; needs three small sandboxes
atoll template publish template.toml -config atoll.toml
```

`atoll verify` starts a sandbox of each kind and tries what none may do: reach the machine, the metadata service, the internal networks and each other. It prints each test and stores the result with the time, the operator, the backend and the version of OpenSandbox. **Until `network`, `peers` and `resources`, the limits on processes and memory, pass, atoll answers every creation with 503.** So it does while `disk` is false and `disk.separate_partition` is not set. The command then ends with an error. The same happens after a change of OpenSandbox's version, `backend_id`, `origin` or `network.hosts`; run it again then, and after every change of the machine's network or of an image. A failure under `limits` only warns.

**Compare `tried` in its output with the machine's addresses.** A connection to an address that nobody has times out, just like one that the policy stops: a wrong address in `network.hosts` looks fine.

After that atoll asks the backend for the policy of each sandbox, before anyone may use it and every 30 seconds. One whose policy is not in force is deleted, with the reason `network_unenforced`.

Keep the login that runs the operators' commands apart from the one that atoll serves with: its name is what the audit trail shows.

### Previews

A preview is a link to a port of a sandbox, such as a development server's. They are off until you set `preview.url`, and a template must say `previews = true`. They need:

- **A domain with nothing else on it**, such as `*.preview.example.net`: a DNS record for all names beneath it that leads to the proxy, and a certificate for them. The pages are the sandboxes'. On a domain of your other sites they could set cookies for those.
- **A proxy that serves TLS** and passes requests for these names on to `preview.addr`, 127.0.0.1:9150, with the `Host` header as it came, WebSockets, and no cache. It must not log the query of `/.atoll/open`, which holds the secret of a link.
- **OpenSandbox on the same machine.** atoll reaches the ports where Docker publishes them on loopback.

Each preview has a name of its own. The link sets a cookie for that name only, and the sandbox does not see it. Try it on your own machine with `url = "http://*.localhost:9150"`.

**Whoever has a link gets in**, without signing in to Ward, until it expires, a day at most, is closed, or the sandbox ends. It also stays open when its maker loses access: end their sandboxes, as [below](#access). **A preview is a way out for data**, whatever the template's network: the page runs in the visitor's browser and can send what the sandbox knows anywhere. Nothing is logged of the visits.

## 5. Before going live

None of this has been done for you: the tests ran on a Mac. Do it on the Linux machine that will serve, with its final configuration.

- [ ] Run `atoll verify`. `network`, `peers` and `resources` must be true, and `limits` without warnings.
- [ ] Run the acceptance tests of this repository there, before the machine serves anybody: `ATOLL_TEST_LONG=10m sh integration/run.sh -timeout 40m -v`. They take a quarter of an hour, start servers of their own, and fail if any other OpenSandbox sandbox is on the machine.
- [ ] Compare `tried` in the output of `atoll verify` with the real addresses of the machine, and with those that a router or the cloud translates to it. A wrong address passes: atoll cannot tell it from one that is blocked.
- [ ] If the machine uses public name servers, put them into `network.hosts` and check that a sandbox still resolves names. This was tested with a simulated name server only.
- [ ] Give Docker's data a partition of its own, then set `disk.separate_partition = true`, and limit the size of Docker's logs. The setting is your word: atoll does not check the partition.
- [ ] Scan the machine from another one while a sandbox runs. No port of a sandbox may answer.
- [ ] Check that OpenSandbox listens on loopback only, and that nobody but operators can log in.
- [ ] Turn on the platform identity between atoll and Ward, and create a sandbox through it. This has not been tested together.
- [ ] If you serve previews: open one through the proxy from another machine, with a page that uses a WebSocket. Check that a second browser without the link gets a 401, and that port 9150 does not answer from outside. The proxy has not been tested.
- [ ] Check the firewall rules above, if you use them. They have not been tested.

Later, after every change of the agent's, the sidecar's or the probe image, run `atoll verify` again by hand. atoll does not notice such a change.

## What to know

### Network

A template opens domains, or the public Internet, or nothing. **It cannot open an internal network**, not even through a name that resolves into one. A service that sandboxes need, such as a package mirror, must have a public address. An open domain is also a way out for data: whoever can push to GitHub from a sandbox can push anything. It opens every port of the addresses that the name resolves to, and with them perhaps other sites of the same CDN.

Each sandbox has a sidecar container that enforces its policy. OpenSandbox gives it no limits, so leave some memory for them in `[capacity]`.

### Disk

**One sandbox can fill the disk of all.** OpenSandbox passes `disk_mib` to Docker, and Docker enforces it only on some file systems, such as XFS with `pquota` under overlay2, and there only for the container's own files. It does not hold for the volume that OpenSandbox mounts at `/opt/opensandbox`, for files that Docker mounts, such as `/etc/hostname`, or for logs. `atoll verify` writes past the limit in all of these but the logs. Expect `"disk": false`, with every file system: that is why atoll wants the partition confirmed. OpenSandbox has no way to ask what one sandbox uses, so atoll cannot stop the culprit. It reads the free space every `disk.interval` and admits no new sandbox below `disk.min_free_mib`. That is no protection: a sandbox can write 10 GiB between two readings. Watch the metric `atoll.disk.free`, find the culprit with `docker ps --size` and `docker system df -v`, and stop it with `atoll lease stop`.

### Commands

- **A command that starts as many processes as `docker.pids_limit` allows can lose its own sandbox.** OpenSandbox's agent runs inside, under the same limit, and dies when it cannot start a thread. The sandbox then ends as `failed`, with its files. Other sandboxes are not affected, and OpenSandbox has no setting that keeps room for the agent.
- atoll stores no command, environment, output or file content, only states, exit codes, times and a hash. The environment of a sandbox is stored until the sandbox starts.
- **The rest of the system keeps some of it.** atoll turns off the log of OpenSandbox's agent, which would put every command line into Docker's log of the sandbox. OpenSandbox's own access log still has the path of every file that is read or written. If the machine collects logs, leave out that log and the containers `sandbox-*`.
- Environment variables, commands and files are **no place for secrets**: everything in the sandbox reads them, and so does whoever runs OpenSandbox.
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

If OpenSandbox lost its state for good, end what is left with Docker, and release the leases with `atoll resolve-absent`.
