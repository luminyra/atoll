export interface HttpOptions {
  baseUrl: string
  /** Supply the current user's short-lived access token. Never use a service key. */
  accessToken?: string | (() => string | Promise<string>)
  fetch?: typeof fetch
}

// Catch common credential mix-ups before the browser can send them.
// Only the server can verify the signature and identity of a user token.
async function userToken(source: HttpOptions['accessToken']): Promise<string | undefined> {
  const token = typeof source === 'function' ? await source() : source
  if (token && (typeof token !== 'string' || /\s|^(?:(?:[a-z][a-z0-9-]*_)?(?:sk|rk|mk|mo|enroll)_|-----BEGIN)/i.test(token))) {
    throw new TypeError('Expected a user access token')
  }
  return token
}

interface Options {
  signal?: AbortSignal
  idempotencyKey?: string
  query?: Record<string, string>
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

  constructor(options: HttpOptions) {
    this.#base = serviceUrl(options.baseUrl)
    this.#options = options
  }

  #endpoint(path: string): URL {
    if (!path.startsWith('/') || /[?#\\]/.test(path)) throw new TypeError('Invalid endpoint')
    const url = new URL(this.#base)
    url.pathname = url.pathname.replace(/\/+$/, '') + path
    return url
  }

  async raw(method: string, path: string, input: object = {}, options: Options = {}): Promise<Response> {
    const url = this.#endpoint(path)
    for (const [key, value] of Object.entries(options.query ?? {})) url.searchParams.set(key, value)
    const headers = new Headers()
    headers.set('Accept', 'application/json')
    const { signal } = options
    const token = await userToken(this.#options.accessToken)
    if (token) headers.set('Authorization', 'Bearer ' + token)
    else throw new HttpError(401, 'UNAUTHENTICATED', 'User token required')
    if (options.idempotencyKey) headers.set('Idempotency-Key', options.idempotencyKey)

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

    const send = this.#options.fetch ?? globalThis.fetch
    const response = await send(url.href, {
      method, headers, body, signal, redirect: 'error', credentials: 'omit',
    })
    if (response.ok) return response
    let problem: unknown
    try {
      problem = await response.json()
    } catch {
      // An upstream proxy may have answered in plain text.
    }
    throw failure(response, problem)
  }

  async request<T>(method: string, path: string, input: object = {}, options: Options = {}): Promise<T> {
    const response = await this.raw(method, path, input, options)
    const raw = await response.text()
    if (!raw) return undefined as T
    try {
      return JSON.parse(raw) as T
    } catch {
      throw new HttpError(response.status, 'INVALID_JSON', 'Invalid JSON response')
    }
  }
}
