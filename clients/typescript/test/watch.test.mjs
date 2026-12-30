import assert from 'node:assert/strict'
import test from 'node:test'
import { waitForLease, waitForCommand, streamOutput } from '@luminyra/atoll'

test('wait through dispatch and running, preserve failure states', async () => {
  const states = ['queued', 'starting', 'failed', 'running', 'cancelled']
  const read = async (...args) => {
    assert.equal(args.at(-2), '25s')
    assert.ok(args.at(-1) instanceof AbortSignal)
    return { state: states.shift() }
  }
  assert.equal((await waitForLease({ lease: read }, 'l')).state, 'failed')
  assert.equal((await waitForCommand({ command: read }, 'l', 'c')).state, 'cancelled')
  await assert.rejects(waitForLease({}, 'l', { waitSeconds: 31 }), RangeError)
})

test('resume output, skip empty long polls, decode binary and drain final page', async () => {
  const calls = []
  const pages = [[3, null, false], [5, 'AP8=', false], [6, 'YQ==', true]]
  const client = { async output(l, id, offset) {
    calls.push(offset)
    const [cursor, data, done] = pages.shift()
    return { cursor, data, done }
  } }
  const chunks = []
  for await (const { bytes, cursor } of streamOutput(client, 'l', 'c', { cursor: 3 })) {
    chunks.push([cursor, ...bytes])
  }
  assert.deepEqual(calls, [3, 3, 5])
  assert.deepEqual(chunks, [[5, 0, 255], [6, 97]])
})

test('reject cursor drift and abort before the next read without cancelling remote work', async () => {
  const bad = { output: () => ({ cursor: 1, data: '', done: true }) }
  await assert.rejects(streamOutput(bad, 'l', 'c').next(), /cursor/)
  const ctrl = new AbortController()
  const client = { output: () => ({ cursor: 1, data: 'YQ==', done: false }) }
  const it = streamOutput(client, 'l', 'c', { signal: ctrl.signal })
  await it.next()
  ctrl.abort()
  await assert.rejects(it.next(), { name: 'AbortError' })
})
