import assert from 'node:assert/strict'
import test from 'node:test'
import { AtollClient, HttpError } from '@luminyra/atoll'

function fixture(Client, ...responses) {
  const calls = []
  const client = new Client({
    baseUrl: 'https://example.test/gateway/',
    accessToken: async () => 'test-user',
    fetch: async (url, options) => {
      assert.equal(options.headers.get('Authorization'), 'Bearer test-user')
      assert.equal(options.redirect, 'error')
      calls.push({url: new URL(url), ...options})
      const next = responses.shift()
      assert.notEqual(next, undefined)
      return next instanceof Response ? next : Response.json(next)
    },
  })
  return {client, calls}
}

test('Atoll requires stable request keys and explicit active filtering', async () => {
  const {client, calls} = fixture(AtollClient, {leases: []}, {leases: [], active_only: true},
    {id: 'sandbox'}, {id: 'command'}, {cursor: 1, data: 'YQ==', done: true})
  await assert.rejects(client.leases(true), /active-only/)
  assert.deepEqual((await client.leases(true)).leases, [])
  assert.equal(calls[0].url.search, '?active=true')
  assert.throws(() => client.createLease({template: 'node'}, ' '))
  await client.createLease({template: 'node'}, 'lease-key')
  await client.start('sandbox', {command: 'pwd'}, 'run-key')
  assert.equal(calls[2].headers.get('Idempotency-Key'), 'lease-key')
  assert.equal(calls[3].headers.get('Idempotency-Key'), 'run-key')
  assert.equal((await client.output('sandbox', 'command', 0, '2s')).done, true)
  assert.equal(calls[4].url.pathname, '/gateway/v1/leases/sandbox/commands/command/output')
  assert.equal(calls[4].url.search, '?cursor=0&wait=2s')
})

test('Atoll file contents are opaque bytes, the full path is a query value', async () => {
  const bytes = Uint8Array.of(255, 0, 128, 35)
  const path = '/tmp/a + ?#'
  const {client, calls} = fixture(AtollClient, new Response(null, {status: 204}), new Response(bytes))
  await client.upload('a/b', path, bytes)
  assert.equal(calls[0].url.pathname, '/gateway/v1/leases/a%2Fb/files')
  assert.equal(calls[0].url.searchParams.get('path'), path)
  assert.deepEqual(calls[0].body, bytes)
  assert.equal(calls[0].headers.get('Content-Type'), 'application/octet-stream')
  assert.deepEqual(await client.download('a/b', path), bytes)
})

test('rejects service keys and reports HTTP errors', async () => {
  const options = { baseUrl: 'https://gateway.test',
    fetch: async () => Response.json({ code: 'DENIED' }, { status: 403 }) }
  for (const accessToken of ['sk_example', 'ward_sk_example', 'till_sk_example', 'parley_sk_example', 'berth_enroll_example', 'my-app_enroll_example']) {
    await assert.rejects(new AtollClient({ ...options, accessToken }).templates(), TypeError)
  }
  await assert.rejects(new AtollClient({ ...options, accessToken: 'user' }).templates(),
    error => error instanceof HttpError && error.status === 403 && error.code === 'DENIED')
})

test('limits a request, adds the wait of a long poll and lets files take their time', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const stuck = (_, { signal }) => new Promise((_, reject) => signal.addEventListener('abort', () => reject(signal.reason)))
  const client = new AtollClient({ baseUrl: 'https://example.test', accessToken: 'user', fetch: stuck })
  const failed = []
  const start = (name, call) => call.catch(error => failed.push([name, error.name]))
  start('read', client.lease('l'))
  start('poll', client.lease('l', '30s'))
  const stop = new AbortController()
  start('file', client.download('l', '/f', stop.signal))
  const settle = () => new Promise(resolve => setImmediate(resolve))
  await settle()
  t.mock.timers.tick(30_000)
  await settle()
  assert.deepEqual(failed, [['read', 'TimeoutError']])
  t.mock.timers.tick(30_000)
  await settle()
  assert.deepEqual(failed.slice(1), [['poll', 'TimeoutError']])
  t.mock.timers.tick(3_600_000)
  await settle()
  assert.equal(failed.length, 2)
  stop.abort()
  await settle()
  assert.deepEqual(failed.slice(2), [['file', 'AbortError']])
})
