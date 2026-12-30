import type { AtollClient } from './atoll.js'

export interface AtollWait {
  signal?: AbortSignal
  /** Total deadline across long polls. Default 15 minutes. */
  timeoutMs?: number
  /** Server long poll, 1 to 30 seconds. */
  waitSeconds?: number
}

function polling({ signal, timeoutMs = 900_000, waitSeconds = 25 }: AtollWait) {
  if (!Number.isSafeInteger(waitSeconds) || waitSeconds < 1 || waitSeconds > 30 ||
      !Number.isSafeInteger(timeoutMs) || timeoutMs < 1 || timeoutMs > 2_147_483_647) {
    throw new RangeError('Invalid polling duration')
  }
  signal?.throwIfAborted()
  const deadline = AbortSignal.timeout(timeoutMs)
  return { signal: signal ? AbortSignal.any([signal, deadline]) : deadline, wait: waitSeconds + 's' }
}

async function until<T extends { state: string }>(options: AtollWait, active: string[],
    read: (wait: string, signal: AbortSignal) => Promise<T>): Promise<T> {
  const { wait, signal } = polling(options)
  for (;;) {
    const item = await read(wait, signal)
    signal.throwIfAborted()
    if (!item?.state) throw new Error('Missing Atoll state')
    if (!active.includes(item.state)) return item
  }
}

/** Returns the actual state, including failed dispatch. Check state before use. */
export function waitForLease(client: AtollClient, lease: string, options: AtollWait = {}) {
  return until(options, ['queued', 'starting'], (wait, signal) => client.lease(lease, wait, signal))
}

export function waitForCommand(client: AtollClient, lease: string, id: string, options: AtollWait = {}) {
  return until(options, ['starting', 'running'], (wait, signal) => client.command(lease, id, wait, signal))
}

/** Cursor is the absolute byte offset after the chunk. No implicit remote cancellation. */
export async function* streamOutput(client: AtollClient, lease: string, id: string,
    options: AtollWait & { cursor?: number } = {}) {
  let cursor = options.cursor ?? 0
  if (!Number.isSafeInteger(cursor) || cursor < 0) throw new RangeError('Invalid output cursor')
  const { wait, signal } = polling(options)
  for (;;) {
    signal.throwIfAborted()
    const page = await client.output(lease, id, cursor, wait, signal)
    signal.throwIfAborted()
    const bytes = Uint8Array.from(atob(page.data ?? ''), c => c.charCodeAt(0))
    if (!Number.isSafeInteger(page.cursor) || page.cursor !== cursor + bytes.length ||
        typeof page.done !== 'boolean') throw new Error('Invalid Atoll output cursor or state')
    cursor = page.cursor
    if (bytes.length) yield { bytes, cursor }
    if (page.done) return
  }
}
