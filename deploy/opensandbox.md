# With an OpenSandbox server

atoll starts sandboxes on Docker by itself, as [README.md](README.md) describes. It can also leave that to an OpenSandbox server, with `provider = "opensandbox"`, `origin` and `provider_key`. That takes one more service, and protects less:

- The agent in a sandbox asks for no password. Every local user of the machine is root in every sandbox, and the server's proxy lets in whoever knows a sandbox's ID.
- The server starts a network sidecar that died again, and it then allows the name servers that the sandbox wrote into `/etc/resolv.conf`.

What follows replaces section 2 of the guide. The rest holds as well.

## The server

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
