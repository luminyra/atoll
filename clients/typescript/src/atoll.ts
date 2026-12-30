import { Http, segment, type HttpOptions } from './http.js'

export interface AtollOffer {
  name: string
  version: number
  cpu: number
  memory_mib: number
  disk_mib?: number
  default_ttl_seconds: number
  max_ttl_seconds: number
  public: boolean
  domains: string[]
  previews: boolean
  credentials: AtollCredential[]
}

export interface AtollCredential {
  name: string
  host: string
  methods: string[]
  paths: string[]
  header: string
  scheme: string
}

export interface AtollLease {
  id: string
  template: string
  version: number
  state: string
  end_reason?: string
  cpu: number
  memory_mib: number
  disk_mib?: number
  created_at: string
  started_at?: string
  ended_at?: string
  expires_at: string
  max_expires_at: string
}

export interface AtollOrder {
  template: string
  ttl_seconds?: number
  env?: Record<string, string>
}

export interface AtollCommand {
  id: string
  state: string
  reason?: string
  exit_code?: number
  timeout_seconds: number
  created_at: string
  started_at?: string
  finished_at?: string
}

export interface AtollRun {
  command: string
  dir?: string
  env?: Record<string, string>
  timeout_seconds?: number
}

export interface AtollOutput {
  data: string | null
  cursor: number
  done: boolean
}

export interface AtollFile {
  path: string
  dir: boolean
  size: number
  modified_at: string
}

export interface AtollStats {
  at: string
  cpu: number | null
  cpuLimit: number
  memory: number
  memoryLimit: number
  pids: number
  readBytes: number
  writeBytes: number
}

export interface AtollPreview {
  id: string
  port: number
  url?: string
  created_at: string
  expires_at: string
}

const leases = '/v1/leases'
const lease = (id: string) => leases + '/' + segment(id)
const command = (id: string, cid: string) => lease(id) + '/commands/' + segment(cid)

/** Tenant API only. Keep the same request key when retrying a lease or command. */
export class AtollClient {
  readonly #http: Http
  constructor(options: HttpOptions) { this.#http = new Http(options) }

  templates(signal?: AbortSignal) {
    return this.#http.request<{templates: AtollOffer[]}>('GET', '/v1/templates', {}, {signal})
  }

  createLease(order: AtollOrder, idempotencyKey: string, signal?: AbortSignal) {
    if (!idempotencyKey?.trim()) throw new TypeError('Lease request key required')
    return this.#http.request<AtollLease>('POST', leases, order, {idempotencyKey, signal})
  }

  async leases(active?: boolean, signal?: AbortSignal) {
    const page = await this.#http.request<{leases: AtollLease[], active_only?: boolean}>(
      'GET', leases, {active}, {signal})
    if (active && page.active_only !== true) throw new Error('Atoll did not confirm active-only filtering')
    return page
  }

  lease(id: string, wait?: string, signal?: AbortSignal) {
    return this.#http.request<AtollLease>('GET', lease(id), {wait}, {signal})
  }

  stats(id: string, signal?: AbortSignal) {
    return this.#http.request<AtollStats>('GET', lease(id) + '/stats', {}, {signal})
  }

  stop(id: string, signal?: AbortSignal) {
    return this.#http.request<void>('DELETE', lease(id), {}, {signal})
  }

  extend(id: string, ttlSeconds: number, signal?: AbortSignal) {
    return this.#http.request<AtollLease>('POST', lease(id) + '/extend', {ttl_seconds: ttlSeconds}, {signal})
  }

  start(id: string, run: AtollRun, idempotencyKey: string, signal?: AbortSignal) {
    if (!idempotencyKey?.trim()) throw new TypeError('Command request key required')
    return this.#http.request<AtollCommand>('POST', lease(id) + '/commands', run, {idempotencyKey, signal})
  }

  commands(id: string, signal?: AbortSignal) {
    return this.#http.request<{commands: AtollCommand[]}>('GET', lease(id) + '/commands', {}, {signal})
  }

  command(id: string, cid: string, wait?: string, signal?: AbortSignal) {
    return this.#http.request<AtollCommand>('GET', command(id, cid), {wait}, {signal})
  }

  /** data is base64. Pass the returned cursor to the next call until done. */
  output(id: string, cid: string, cursor = 0, wait?: string, signal?: AbortSignal) {
    return this.#http.request<AtollOutput>('GET', command(id, cid) + '/output', {cursor, wait}, {signal})
  }

  cancel(id: string, cid: string, signal?: AbortSignal) {
    return this.#http.request<AtollCommand>('POST', command(id, cid) + '/cancel', {}, {signal})
  }

  upload(id: string, path: string, bytes: Uint8Array, signal?: AbortSignal) {
    return this.#http.request<void>('PUT', lease(id) + '/files', bytes, {query: {path}, signal})
  }

  async download(id: string, path: string, signal?: AbortSignal) {
    const res = await this.#http.raw('GET', lease(id) + '/files', {path}, {signal})
    return new Uint8Array(await res.arrayBuffer())
  }

  remove(id: string, path: string, signal?: AbortSignal) {
    return this.#http.request<void>('DELETE', lease(id) + '/files', {path}, {signal})
  }

  files(id: string, dir: string, signal?: AbortSignal) {
    return this.#http.request<{files: AtollFile[]}>('GET', lease(id) + '/files/list', {dir}, {signal})
  }

  realPath(id: string, path: string, signal?: AbortSignal) {
    return this.#http.request<{path: string}>('GET', lease(id) + '/files/real', {path}, {signal})
  }

  /** The returned URL grants access. Do not log or persist it. */
  openPreview(id: string, port: number, ttlSeconds?: number, signal?: AbortSignal) {
    return this.#http.request<AtollPreview & {mode: string, url: string}>(
      'POST', lease(id) + '/previews', {port, ttl_seconds: ttlSeconds}, {signal})
  }

  previews(id: string, signal?: AbortSignal) {
    return this.#http.request<{mode: string, previews: AtollPreview[]}>('GET', lease(id) + '/previews', {}, {signal})
  }

  closePreview(id: string, pid: string, signal?: AbortSignal) {
    return this.#http.request<void>('DELETE', lease(id) + '/previews/' + segment(pid), {}, {signal})
  }
}
