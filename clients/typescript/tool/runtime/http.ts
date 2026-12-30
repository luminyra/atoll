// Shared by every Luminyra client and written by tool/generate.mjs. Do not edit here.
export interface HttpOptions {
  baseUrl: string
  /** Supply the current user's short-lived access token. Never use a service key. */
  accessToken?: string | (() => string | Promise<string>)
  fetch?: typeof fetch
  /** Limit for one request in milliseconds, 30 seconds by default. Zero disables it. Long polls add their wait. */
  timeoutMs?: number
}

// Catch common credential mix-ups before the browser can send them.
// Only the server can verify the signature and identity of a user token.
export function userToken(token: string | undefined): string | undefined {
  if (token && (typeof token !== 'string' || /\s|^(?:(?:[a-z0-9][a-z0-9-]*_)?(?:sk|rk|mk|mo|enroll)_|-----BEGIN)/i.test(token))) {
    throw new TypeError('Expected a user access token')
  }
  return token
}

interface Options {
  signal?: AbortSignal
  auth?: 'public' | 'user' | 'optional'
  wardApp?: string
  idempotencyKey?: string
  ifNoneMatch?: string
  headers?: Record<string, string>
  /** Query parameters beside a body. */
  query?: Record<string, string>
  /** How long the server may hold the request, on top of the limit. */
  waitMs?: number
  /** A file, whose size decides how long it takes. It has no limit but the caller's signal. */
  transfer?: boolean
}

export class HttpError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
    readonly details?: unknown,
    readonly retryAfter?: string | null,
  ) {
    super(message)
    this.name = 'HttpError'
  }
}

export function segment(value: string): string {
  if (typeof value !== 'string' || !value || value === '.' || value === '..') {
    throw new TypeError('Expected a nonempty path segment')
  }
  return encodeURIComponent(value)
}

function serviceUrl(base: string): URL {
  const url = new URL(base, globalThis.location?.href)
  const local = ['localhost', '127.0.0.1', '[::1]'].includes(url.hostname)
  if (url.username || url.password || url.hash ||
      !(url.protocol === 'https:' ||
        (local && url.protocol === 'http:'))) {
    throw new TypeError('Invalid service URL. Use a secure endpoint without credentials or fragment')
  }
  return url
}

function failure(response: Response, body: unknown): HttpError {
  const problem = (body && typeof body === 'object' ? body : {}) as Record<string, unknown>
  const info = Array.isArray(problem.details) && problem.details.find(d => typeof d?.reason === 'string')
  const code = info?.reason || problem.code
  const message = problem.detail ?? problem.message ?? problem.error
  return new HttpError(response.status,
    typeof code === 'string' ? code : 'HTTP_' + response.status,
    typeof message === 'string' ? message : response.statusText,
    body, response.headers.get('Retry-After'))
}

export class Http {
  readonly #base: URL
  readonly #options: HttpOptions
  readonly #refused: readonly string[]
  readonly #timeout: number

  /** Refused fields are for backends only. The types omit them, but JavaScript callers may still pass them. */
  constructor(options: HttpOptions, refused: readonly string[] = []) {
    this.#base = serviceUrl(options.baseUrl)
    this.#options = options
    this.#refused = refused
    this.#timeout = options.timeoutMs ?? 30_000
    if (!Number.isInteger(this.#timeout) || this.#timeout < 0) throw new RangeError('Invalid request timeout')
  }

  endpoint(path: string): URL {
    if (!path.startsWith('/') || /[?#\\]/.test(path)) throw new TypeError('Invalid endpoint')
    const url = new URL(this.#base)
    url.pathname = url.pathname.replace(/\/+$/, '') + path
    return url
  }

  async #send<T>(method: string, path: string, input: object, options: Options, read: (response: Response) => Promise<T>): Promise<T> {
    for (const key of this.#refused) {
      if (key in input) throw new TypeError('Server-only field: ' + key)
    }
    const url = this.endpoint(path)
    for (const [key, value] of Object.entries(options.query ?? {})) url.searchParams.set(key, value)
    const headers = new Headers(options.headers)
    if (!headers.has('Accept')) headers.set('Accept', 'application/json')
    const { auth = 'user', wardApp, signal } = options
    if (auth !== 'public') {
      const source = this.#options.accessToken
      const token = userToken(typeof source === 'function' ? await source() : source)
      if (token) headers.set('Authorization', 'Bearer ' + token)
      else if (auth === 'user') throw new HttpError(401, 'UNAUTHENTICATED', 'User token required')
    }
    if (wardApp !== undefined) {
      if (!wardApp.trim()) throw new TypeError('Ward app ID required')
      headers.set('X-Ward-App', wardApp)
    }
    if (options.idempotencyKey) headers.set('Idempotency-Key', options.idempotencyKey)
    if (options.ifNoneMatch) headers.set('If-None-Match', options.ifNoneMatch)

    let body: BodyInit | undefined
    if (method === 'GET' || method === 'DELETE') {
      for (const [key, value] of Object.entries(input)) {
        if (value == null) continue
        url.searchParams.delete(key)
        for (const item of Array.isArray(value) ? value : [value]) {
          if (typeof item === 'object') throw new TypeError('Expected scalar query parameter ' + key)
          url.searchParams.append(key, String(item))
        }
      }
    } else if (input instanceof Uint8Array) {
      if (!headers.has('Content-Type')) headers.set('Content-Type', 'application/octet-stream')
      body = new Uint8Array(input)
    } else {
      headers.set('Content-Type', 'application/json')
      body = JSON.stringify(input)
    }

    // Abort for the caller's signal or the limit, whichever comes first, while the body is read too.
    signal?.throwIfAborted()
    const controller = new AbortController()
    const stop = () => controller.abort(signal!.reason)
    signal?.addEventListener('abort', stop, { once: true })
    const limit = !options.transfer && this.#timeout && Math.min(2147483647, this.#timeout + (options.waitMs ?? 0))
    const timer = limit ? setTimeout(() => controller.abort(new DOMException('Request timed out', 'TimeoutError')), limit) : undefined
    try {
      const send = this.#options.fetch ?? globalThis.fetch
      const response = await send(url.href, {
        method, headers, body, signal: controller.signal, redirect: 'error',
        credentials: wardApp && auth === 'public' ? 'include' : 'omit',
      })
      if (response.ok || (response.status === 304 && options.ifNoneMatch)) return await read(response)
      let problem: unknown
      try {
        problem = await response.json()
      } catch {
        // An upstream proxy may have answered in plain text.
        controller.signal.throwIfAborted()
      }
      throw failure(response, problem)
    } finally {
      clearTimeout(timer)
      signal?.removeEventListener('abort', stop)
    }
  }

  bytes(method: string, path: string, input: object = {}, options: Options = {}): Promise<Uint8Array<ArrayBuffer>> {
    return this.#send(method, path, input, options, async response => new Uint8Array(await response.arrayBuffer()))
  }

  request<T>(method: string, path: string, input: object = {}, options: Options = {}): Promise<T> {
    return this.#send(method, path, input, options, async response => {
      const raw = await response.text()
      if (!raw) return undefined as T
      try {
        return JSON.parse(raw) as T
      } catch {
        throw new HttpError(response.status, 'INVALID_JSON', 'Invalid JSON response')
      }
    })
  }
}
