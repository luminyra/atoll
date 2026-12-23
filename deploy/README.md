# Deploying atoll

atoll runs sandboxes for **people and agents that you trust**, on **a Linux machine that does nothing else**, with OpenSandbox on Docker.

**Code of external users is not supported.** Containers share the kernel of the machine: whoever finds a hole in it leaves the sandbox and controls the machine, with every other sandbox on it. An agent that you trust may be talked into running something hostile, and this setup is meant to hold that in; it is not meant for people who attack it on purpose. That takes a virtual machine for each sandbox, such as Kata Containers, which atoll does not verify yet. `users = "internal"` in atoll's configuration confirms that you read this. atoll does not start without it, and takes no other value.

## 1. The machine

- Nothing else runs on it: no database, no Ward, no Coffer, no CI. No credentials lie on it but atoll's own. The OpenSandbox server controls Docker, which makes it root.
- It has no way into other machines: no SSH keys, no cloud role. If it is a cloud instance, turn its metadata service off or require tokens with a hop limit of 1.
- **Docker's data has a partition of its own**, such as `/var/lib/docker` on a separate disk. A sandbox that fills the disk then does not take the machine down. It still leaves nothing for the other sandboxes: see [Disk](#disk).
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

Install server 1.3.0 with [opensandbox.toml](opensandbox.toml), for atoll alone: a sandbox of another application, without a network policy, could reach into atoll's. Two settings decide whether sandboxes are contained, and OpenSandbox's defaults are wrong for both:

| Setting | Default | Needed |
|---|---|---|
| `egress.mode` | `dns`: a sandbox reaches any address, and through port 44772, which asks for no password, runs commands as root in the others | `dns+nft` |
| `docker.publish_host` | every address of the machine, so that others reach that port from outside | `127.0.0.1` |

Also set `runtime.execd_image` to `opensandbox/execd:release-1.3.0`. The `v1.1.0` of OpenSandbox's example keeps about 50 KB of the sandbox's memory for every request: watching one command for ten minutes ended a sandbox of 128 MiB. `atoll verify` warns of it, under `limits`.

atoll finds a wrong `egress.mode` by itself. **It cannot see a wrong `publish_host`**: check that from another machine, while a sandbox runs:

```sh
nmap -Pn -p 40000-60000 THE_MACHINE   # must find no open port
```

## 3. Ward

- Set `coffer_origin`, even without a Coffer. Ward does not serve `/v1/authz/` otherwise.
- Turn on the platform identity, and give atoll its own under `[identity]`. Without it, atoll shares Ward's public rate limit of 60 calls a minute.
- Give the role `sandbox_builder` to the users and machines that may have sandboxes: in the app, and in the organization when they act in one.

## 4. atoll

Fill in [atoll.toml](atoll.toml). In `network.hosts` name **every public address of the machine**, IPv4 and IPv6. atoll denies all internal networks by itself, but cannot find these out. Then:

```sh
atoll check -config atoll.toml
atoll -config atoll.toml &         # serves, but hands out no sandboxes yet
atoll verify -config atoll.toml    # up to a minute; needs three small sandboxes
atoll template publish template.toml -config atoll.toml
```

`atoll verify` starts a sandbox of each kind and tries what none may do: reach the machine, the metadata service, the internal networks and each other. It prints each test and stores the result with the time, the operator, the backend and the version of OpenSandbox. **Until `network` and `peers` pass, atoll answers every creation with 503.** The same happens after a change of OpenSandbox's version, `backend_id`, `origin` or `network.hosts`; run it again then, and after every change of the machine's network. A `disk` that is false only warns.

After that atoll asks the backend for the policy of each sandbox, before anyone may use it and every 30 seconds. One whose policy is not in force is deleted, with the reason `network_unenforced`.

Keep the login that runs the operators' commands apart from the one that atoll serves with: its name is what the audit trail shows.

## What to know

### Network

A template opens domains, or the public Internet, or nothing. **It cannot open an internal network**, not even through a name that resolves into one. A service that sandboxes need, such as a package mirror, must have a public address. An open domain is also a way out for data: whoever can push to GitHub from a sandbox can push anything.

### Disk

**One sandbox can fill the disk of all.** OpenSandbox passes `disk_mib` to Docker, and Docker enforces it only on some file systems, such as XFS with `pquota` under overlay2. `atoll verify` writes past a limit and tells which holds for your machine. OpenSandbox has no way to ask what one sandbox uses, so atoll cannot stop the culprit. It reads the free space every `disk.interval` and admits no new sandbox below `disk.min_free_mib`; watch the metric `atoll.disk.free` and stop the culprit by hand.

### Commands

- atoll stores no command, environment, output or file content, only states, exit codes, times and a hash. The environment of a sandbox is stored until the sandbox starts.
- Environment variables, commands and files are **no place for secrets**: everything in the sandbox reads them, and so does whoever runs OpenSandbox.
- Canceling, and the timeout, end a command's process group. A process that leaves it, as `setsid` does, runs on until the sandbox ends.
- The output lies in the sandbox. A command found over `commands.output_mib` is canceled, at most `commands.watch` later; until then it may have written more.

### Access

atoll checks tokens with Ward's public keys and asks Ward itself for creations and extensions only. Whoever loses access keeps the sandboxes they have until their token expires, 15 minutes by default. To end them at once, use `atoll template revoke` on the version, or delete them in OpenSandbox.

### Crashes

atoll can be killed at any time: nothing is created twice and no command is started twice. A command whose start was interrupted is `unknown`, and its caller decides. A creation whose outcome nobody knows keeps its place in the quota until it is found, or until ten minutes after its expiry with three lookups that found nothing. `atoll review` lists what is unresolved.

If OpenSandbox lost its state for good, end what is left with Docker, and release the leases with `atoll resolve-absent`.
