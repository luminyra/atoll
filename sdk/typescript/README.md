# @luminyra/atoll

Sandbox templates, leases, commands, files, metrics and previews.
Browser ES modules with TypeScript declarations and no runtime dependencies.

## Install from source

With Node 22 or later, run `npm ci`, `npm test` and `npm pack` in
`sdk/typescript`. In your application install the resulting archive.

```sh
npm install /path/to/luminyra-atoll-0.1.0.tgz
```

## Usage

```ts
import { AtollClient } from '@luminyra/atoll'

const atoll = new AtollClient({ baseUrl: '/atoll', accessToken })
const templates = await atoll.templates()
const active = await atoll.leases(true)
```

Creating or extending a sandbox requires `sandbox_builder`. Reuse the same
idempotency key for retries of one lease or command creation. Files use
`Uint8Array`. Treat preview URLs as credentials.

Use the service's HTTPS base URL including any gateway prefix. The sample
paths assume a same-origin gateway. HTTP is allowed only on localhost.
Supply the user's short-lived `accessToken` as a string or a callback
returning the latest token, optionally async. Never ship machine credentials.
You can inject `fetch` for testing.

HTTP failures throw `HttpError` with `status`, `code`, `message`, `details`
and `retryAfter`. Pass an optional `AbortSignal` last to cancel a request.
Fetch and abort errors propagate directly. Writes are never retried automatically.
A request takes at most 30 seconds, plus the wait of a long poll. Set `timeoutMs` for
another limit, or 0 for none but your signal. File transfers have no limit.

## Long polling and binary output

```ts
import { waitForLease, waitForCommand, streamOutput } from '@luminyra/atoll'

const ready = await waitForLease(atoll, leaseId, { signal })
if (ready.state !== 'running') throw new Error(ready.state)
for await (const chunk of streamOutput(atoll, leaseId, commandId, { cursor, signal })) {
  await appendBytes(chunk.bytes)
  cursor = chunk.cursor
}
const result = await waitForCommand(atoll, leaseId, commandId, { signal })
```

Persist the byte cursor only after consuming the chunk. Use TextDecoder in
streaming mode for split UTF-8 characters. Each helper defaults to a 15-minute
deadline and 25-second long polls (1–30 seconds). Requires AbortSignal.timeout
and AbortSignal.any. Aborting stops local polling. To stop the actual process
call `await atoll.cancel(leaseId, commandId)` with a fresh signal and inspect
the final command state. Stopping a lease is a separate explicit operation.

## Contract

[sdk/contract/openapi.json](../../sdk/contract/openapi.json) describes the user API, and a Go test compares it
with the handlers. `npm run generate` writes the methods and types and the HTTP code of all three
clients from it. Names that differ between the languages are in [sdk/contract/rpc.json](../../sdk/contract/rpc.json).
The [generator](tool/generate.mjs) is the same in every service. Change it in
[luminyra/.github](https://github.com/luminyra/.github/tree/main/sdk) and run `sync.sh` there.
