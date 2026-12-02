import { attachmentImageUrl } from '../lib/attachmentImages'
import { ApiError } from './types'
import type { ApiErrorBody } from './types'
import { CHECK_MS, CONNECT_TIMEOUT_MS, RESUME_STALE_MS, SILENCE_MS, STABLE_MS, TOKEN_REFRESH_AFTER_FAILS, TOKEN_REFRESH_MIN_GAP_MS, isForeground, realLivenessDeps } from './socketLiveness'
import type { LivenessDeps } from './socketLiveness'
import { t } from '../lib/i18n'

export type HttpMethod = 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE'

export interface SocketHandlers {
  onFrame: (frame: { seq?: number; type: string; data?: unknown }) => void
  onStatus: (status: 'connecting' | 'open' | 'closed') => void
  since: () => number
}

export interface Transport {
  readonly mock: boolean
  session: () => Promise<string>
  request: (method: HttpMethod, path: string, body?: unknown, signal?: AbortSignal) => Promise<unknown>
  upload: (path: string, file: Blob, opts?: UploadOptions) => Promise<unknown>
  blobUrl: (path: string) => Promise<string>
  openSocket: (handlers: SocketHandlers) => () => void
  openStream?: (path: string, handlers: StreamHandlers) => () => void
}

export interface StreamHandlers {
  onMessage: (msg: unknown) => void
  onOpen?: (send: (msg: unknown) => void) => void
  onClose: (opened: boolean) => void
}

export interface UploadOptions {
  signal?: AbortSignal
  onProgress?: (loaded: number, total: number) => void
}

function plainReason(parsed: unknown): string {
  if (typeof parsed !== 'string') return ''
  const t = parsed.trim()
  return t.length <= 200 && !t.includes('<') ? t : ''
}

export function abortError(): DOMException {
  return new DOMException(t('上傳已取消'), 'AbortError')
}

export function isAbortError(e: unknown): boolean {
  return typeof e === 'object' && e !== null && (e as { name?: unknown }).name === 'AbortError'
}

function untilAborted<T>(p: Promise<T>, signal: AbortSignal | undefined): Promise<T> {
  if (!signal) return p
  return new Promise<T>((resolve, reject) => {
    const onAbort = () => reject(signal.reason ?? abortError())
    p.then(resolve, reject).finally(() => signal.removeEventListener('abort', onAbort))
    if (signal.aborted) onAbort()
    else signal.addEventListener('abort', onAbort, { once: true })
  })
}

function parseText(status: number, text: string): unknown {
  if (status === 204 || !text) return null
  try {
    return JSON.parse(text) as unknown
  } catch {
    return text
  }
}

export function xhrUpload(
  url: string,
  file: Blob,
  token: string,
  opts: UploadOptions = {},
  create: () => XMLHttpRequest = () => new XMLHttpRequest(),
): Promise<{ status: number; body: unknown }> {
  const { signal, onProgress } = opts
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(abortError())
      return
    }
    const xhr = create()
    const onAbort = () => xhr.abort()
    const settle = () => signal?.removeEventListener('abort', onAbort)
    xhr.open('POST', url)
    xhr.setRequestHeader('Accept', 'application/json')
    for (const [name, value] of Object.entries(credentialHeaders(token))) xhr.setRequestHeader(name, value)
    xhr.setRequestHeader('Content-Type', file.type || 'application/octet-stream')
    if (onProgress) {
      xhr.upload.onprogress = (e: ProgressEvent) => onProgress(e.loaded, e.lengthComputable ? e.total : file.size)
    }
    xhr.onload = () => {
      settle()
      resolve({ status: xhr.status, body: parseText(xhr.status, xhr.responseText) })
    }
    xhr.onerror = () => {
      settle()
      reject(new Error(t('連線中斷，上傳沒有完成')))
    }
    xhr.onabort = () => {
      settle()
      reject(abortError())
    }
    signal?.addEventListener('abort', onAbort, { once: true })
    xhr.send(file)
  })
}

async function readBody(res: Response): Promise<unknown> {
  return res.status === 204 ? null : parseText(res.status, await res.text())
}

export interface TransportTimers {
  setTimeout: (fn: () => void, ms: number) => unknown
  clearTimeout: (id: unknown) => void
}

export interface TransportOptions {
  getTimeoutMs?: number
  timers?: TransportTimers
}

export const DEVICE_STORAGE = 'agm:external-device'
export const DEVICE_AUTH_CHANGED = 'agm:external-auth-changed'
const BEARER_PREFIX = 'Bearer '

function credentialHeaders(token: string): Record<string, string> {
  if (token.startsWith(BEARER_PREFIX)) return { Authorization: token }
  return token ? { 'X-AM-Token': token } : {}
}

function storedDevice(): string {
  try {
    const raw = localStorage.getItem(DEVICE_STORAGE)
    return raw && /^[A-Za-z0-9_-]{43}$/.test(raw) ? BEARER_PREFIX + raw : ''
  } catch {
    return ''
  }
}

const TOKEN_TEXT = /^[^\s<>]{1,256}$/

const GET_TIMEOUT_MS = 30_000
const realTimers: TransportTimers = {
  setTimeout: (fn, ms) => setTimeout(fn, ms),
  clearTimeout: (id) => clearTimeout(id as ReturnType<typeof setTimeout>),
}

export class HttpTransport implements Transport {
  readonly mock = false
  private token = storedDevice()
  private readonly opts: TransportOptions
  constructor(opts: TransportOptions = {}) {
    this.opts = opts
    if (typeof window !== 'undefined') window.addEventListener('storage', (event) => {
      if (event.key !== DEVICE_STORAGE && event.key !== null) return
      const token = storedDevice()
      if (token === this.token || (!token && !this.token.startsWith(BEARER_PREFIX))) return
      this.token = token
      window.dispatchEvent(new Event(DEVICE_AUTH_CHANGED))
    })
  }
  private refreshing: Promise<string> | null = null

  private async refreshToken(signal?: AbortSignal): Promise<string> {
    if (!this.refreshing) {
      this.refreshing = this.session().finally(() => {
        this.refreshing = null
      })
    }
    return untilAborted(this.refreshing, signal)
  }

  private async withFreshToken<T>(
    send: (tok: string) => Promise<Response>,
    run: (res: Response) => Promise<T>,
    signal?: AbortSignal,
  ): Promise<T> {
    let res = await send(this.token)
    if (res.status === 401) {
      const before = this.token
      let tok = ''
      try {
        tok = await this.refreshToken(signal)
      } catch {
        return run(res)
      }
      if (tok && tok !== before) res = await send(tok)
    }
    return run(res)
  }

  async session(): Promise<string> {
    const timers = this.opts.timers ?? realTimers
    const ctl = new AbortController()
    const timeoutId = timers.setTimeout(() => ctl.abort(), GET_TIMEOUT_MS)
    try {
      return await untilAborted(this.fetchSession(ctl.signal), ctl.signal)
    } finally {
      timers.clearTimeout(timeoutId)
    }
  }

  isDevice(): boolean {
    return this.token.startsWith(BEARER_PREFIX)
  }

  private forgetDevice(token: string) {
    if (!token.startsWith(BEARER_PREFIX) || token !== this.token) return
    this.token = ''
    try {
      if (storedDevice() === token) localStorage.removeItem(DEVICE_STORAGE)
    } catch {}
    if (typeof window !== 'undefined') window.dispatchEvent(new Event(DEVICE_AUTH_CHANGED))
  }

  async login(password: string): Promise<boolean> {
    const res = await fetch('/api/auth/login', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ password }),
      redirect: 'error',
    })
    const body = await readBody(res) as ApiErrorBody & { access_token?: string }
    if (!res.ok || !body?.access_token || !/^[A-Za-z0-9_-]{43}$/.test(body.access_token)) throw new ApiError(res.status, body ?? {}, 'Login failed')
    this.token = BEARER_PREFIX + body.access_token
    try {
      localStorage.setItem(DEVICE_STORAGE, body.access_token)
      return storedDevice() === this.token
    } catch {
      return false
    }
  }

  private async fetchSession(signal: AbortSignal): Promise<string> {
    const credential = this.token
    const headers = { Accept: 'application/json', ...(this.isDevice() ? credentialHeaders(credential) : {}) }
    let res = await fetch('/api/session', { method: 'POST', headers, signal, redirect: 'error' })
    if (res.status === 405 && !this.isDevice()) res = await fetch('/api/session', { headers, signal, redirect: 'error' })
    const body = await readBody(res)
    if (!res.ok) {
      if (res.status === 401 && credential) {
        if (credential.startsWith(BEARER_PREFIX)) this.forgetDevice(credential)
        else if ((body as ApiErrorBody)?.error === 'login_required' && credential === this.token) {
          this.token = ''
          if (typeof window !== 'undefined') window.dispatchEvent(new Event(DEVICE_AUTH_CHANGED))
        }
      }
      throw new ApiError(res.status, (body ?? {}) as ApiErrorBody, `POST /api/session failed (${res.status})`)
    }
    if ((res.headers?.get?.('content-type') ?? '').includes('text/html')) {
      throw new Error(t('GET /api/session 回的是網頁，不是 token（代理或前端服務擋住了 /api）'))
    }
    if (body && typeof body === 'object' && 'mode' in body && body.mode === 'device' && this.isDevice()) return this.token
    const token =
      typeof body === 'string'
        ? TOKEN_TEXT.test(body)
          ? body
          : ''
        : body && typeof body === 'object' && typeof (body as { token?: unknown }).token === 'string'
          ? (body as { token: string }).token
          : ''
    if (!token) throw new Error('POST /api/session returned no token')
    if (this.isDevice()) this.forgetDevice(credential)
    this.token = token
    return token
  }

  private wsTicket(path: string): Promise<string[]> {
    return this.request('POST', '/auth/ws-ticket', { path }, AbortSignal.timeout(10_000)).then((body) => {
      const { ticket } = body as { ticket: string }
      return ['agm.v1', `agm.ticket.${ticket}`]
    })
  }

  async request(method: HttpMethod, path: string, body?: unknown, signal?: AbortSignal): Promise<unknown> {
    const timers = this.opts.timers ?? realTimers
    let timedOut = false
    let timeoutId: unknown = null
    let effective = signal
    if (!signal && method === 'GET') {
      const ctl = new AbortController()
      timeoutId = timers.setTimeout(() => {
        timedOut = true
        ctl.abort()
      }, this.opts.getTimeoutMs ?? GET_TIMEOUT_MS)
      effective = ctl.signal
    }
    try {
      const send = (tok: string) => {
        const headers: Record<string, string> = { Accept: 'application/json', ...credentialHeaders(tok) }
        const form = typeof FormData !== 'undefined' && body instanceof FormData
        if (body !== undefined && !form) headers['Content-Type'] = 'application/json'
        return fetch(`/api${path}`, {
          method,
          headers,
          body: body === undefined ? undefined : form ? body : JSON.stringify(body),
          signal: effective,
          redirect: 'error',
        })
      }
      const sent = this.token
      const exchange = async () => {
        const res = method === 'GET' ? await this.withFreshToken(send, async (r) => r, effective) : await send(this.token)
        return { res, parsed: await readBody(res) }
      }
      const { res, parsed } = await untilAborted(exchange(), effective)
      if (!res.ok) {
        const errBody: ApiErrorBody =
          parsed && typeof parsed === 'object' ? (parsed as ApiErrorBody) : { reason: plainReason(parsed) }
        if (res.status === 401 && (errBody.error === 'login_required' || errBody.reason === 'login_required')) this.forgetDevice(sent)
        throw new ApiError(res.status, errBody, `${method} ${path} failed (${res.status})`)
      }
      return parsed
    } catch (e) {
      if (timedOut) throw new Error(t('{method} {path} 逾時：{sec} 秒沒有回應', { method, path, sec: (this.opts.getTimeoutMs ?? GET_TIMEOUT_MS) / 1000 }))
      throw e
    } finally {
      if (timeoutId !== null) timers.clearTimeout(timeoutId)
    }
  }

  async upload(path: string, file: Blob, opts?: UploadOptions): Promise<unknown> {
    const sent = this.token
    const { status, body: parsed } = await xhrUpload(`/api${path}`, file, sent, opts)
    if (status === 401) this.forgetDevice(sent)
    if (status < 200 || status >= 300) {
      const errBody: ApiErrorBody =
        parsed && typeof parsed === 'object' ? (parsed as ApiErrorBody) : { reason: plainReason(parsed) }
      throw new ApiError(status, errBody, `POST ${path} failed (${status})`)
    }
    return parsed
  }

  async blobUrl(path: string): Promise<string> {
    const timers = this.opts.timers ?? realTimers
    const limitMs = this.opts.getTimeoutMs ?? GET_TIMEOUT_MS
    const ctl = new AbortController()
    let timedOut = false
    const timeoutId = timers.setTimeout(() => {
      timedOut = true
      ctl.abort()
    }, limitMs)
    try {
      const send = (tok: string) => fetch(`/api${path}`, { headers: credentialHeaders(tok), signal: ctl.signal, redirect: 'error' })
      const res = await untilAborted(this.withFreshToken(send, async (r) => r, ctl.signal), ctl.signal)
      if (!res.ok) {
        const parsed = parseText(res.status, await untilAborted(res.text().catch(() => ''), ctl.signal))
        const body: ApiErrorBody =
          parsed && typeof parsed === 'object'
            ? (parsed as ApiErrorBody)
            : { reason: plainReason(parsed) || res.statusText }
        throw new ApiError(res.status, body, `GET ${path} failed (${res.status})`)
      }
      const blob = await untilAborted(res.blob(), ctl.signal)
      return path.startsWith('/attachments/') && !path.endsWith('?download=1')
        ? attachmentImageUrl(blob)
        : URL.createObjectURL(blob)
    } catch (e) {
      if (timedOut) throw new Error(t('GET {path} 逾時：{sec} 秒沒有回應', { path, sec: limitMs / 1000 }))
      throw e
    } finally {
      timers.clearTimeout(timeoutId)
    }
  }

  openStream(path: string, handlers: StreamHandlers): () => void {
    let closed = false
    let opened = false
    let sock: WebSocket | null = null
    const connect = (protocols?: string[]) => {
      if (closed) return
      const scheme = location.protocol === 'https:' ? 'wss' : 'ws'
      const url = new URL(`${scheme}://${location.host}/api${path}`)
      if (!protocols) url.searchParams.set('token', this.token)
      const ws = protocols ? new WebSocket(url.href, protocols) : new WebSocket(url.href)
      sock = ws
      ws.onopen = () => {
        if (sock !== ws) return
        opened = true
        handlers.onOpen?.((msg) => {
          if (sock === ws && ws.readyState === 1) ws.send(JSON.stringify(msg))
        })
      }
      ws.onmessage = (ev: MessageEvent<string>) => {
        if (sock !== ws) return
        let msg: unknown = null
        try {
          msg = JSON.parse(ev.data)
        } catch {
          return
        }
        handlers.onMessage(msg)
      }
      ws.onerror = () => {}
      ws.onclose = () => {
        if (sock !== ws || closed) return
        sock = null
        handlers.onClose(opened)
      }
    }
    const failed = () => { if (!closed) handlers.onClose(false) }
    const begin = () => {
      if (closed) return
      if (this.isDevice()) void this.wsTicket(`/api${path.split('?')[0]}`).then(connect, failed)
      else connect()
    }
    if (this.token) begin()
    else void this.refreshToken().then(begin, failed)
    return () => {
      closed = true
      const old = sock
      sock = null
      if (old) old.close()
    }
  }

  openSocket(handlers: SocketHandlers, liveness: LivenessDeps = realLivenessDeps): () => void {
    let closed = false
    let lastActive = liveness.now()
    let connectingSince = liveness.now()
    let daemonPings = false
    let attempt = 0
    let openedAt: number | null = null
    let failsBeforeOpen = 0
    let lastTokenRefresh = Number.NEGATIVE_INFINITY
    let sock: WebSocket | null = null
    let timer: ReturnType<typeof setTimeout> | null = null
    let connecting = 0

    const start = () => {
      if (closed) return
      const pending = ++connecting
      if (!this.isDevice()) {
        connect()
        return
      }
      handlers.onStatus('connecting')
      void this.wsTicket('/ws').then((protocols) => {
        if (!closed && connecting === pending) connect(protocols)
      }, () => {
        if (closed || connecting !== pending) return
        handlers.onStatus('closed')
        if (timer) clearTimeout(timer)
        timer = setTimeout(() => { timer = null; start() }, 1500)
      })
    }

    const connect = (protocols?: string[]) => {
      if (closed) return
      connectingSince = liveness.now()
      if (sock) {
        const old = sock
        sock = null
        old.onopen = null
        old.onmessage = null
        old.onerror = null
        old.onclose = null
        old.close()
      }
      handlers.onStatus('connecting')
      const scheme = location.protocol === 'https:' ? 'wss' : 'ws'
      if (!this.token) {
        void this.refreshToken().then(retryNow, () => {})
      }
      const qs = new URLSearchParams({ since: String(handlers.since()) })
      if (!protocols) qs.set('token', this.token)
      const url = `${scheme}://${location.host}/ws?${qs.toString()}`
      const ws = protocols ? new WebSocket(url, protocols) : new WebSocket(url)
      sock = ws
      ws.onopen = () => {
        if (sock !== ws) return
        lastActive = liveness.now()
        openedAt = liveness.now()
        failsBeforeOpen = 0
        handlers.onStatus('open')
      }
      ws.onmessage = (ev: MessageEvent<string>) => {
        if (sock !== ws) return
        lastActive = liveness.now()
        let frame: { seq?: number; type: string; data?: unknown } | null = null
        try {
          frame = JSON.parse(ev.data) as { seq?: number; type: string; data?: unknown }
        } catch {
        }
        if (!frame || typeof frame.type !== 'string') return
        if (frame.type === 'ping') {
          daemonPings = true
          return
        }
        try {
          handlers.onFrame(frame)
        } catch (e) {
          console.error(`[ws] handler threw on ${frame.type} frame`, e)
        }
      }
      ws.onerror = () => ws.close()
      ws.onclose = () => {
        if (closed || sock !== ws) return
        handlers.onStatus('closed')
        if (openedAt === null) failsBeforeOpen += 1
        else if (liveness.now() - openedAt >= STABLE_MS) attempt = 0
        openedAt = null
        const base = Math.min(3_000, 250 * 2 ** attempt)
        const delay = base / 2 + Math.random() * (base / 2)
        attempt += 1
        timer = setTimeout(() => {
          timer = null
          if (failsBeforeOpen >= TOKEN_REFRESH_AFTER_FAILS && liveness.now() - lastTokenRefresh >= TOKEN_REFRESH_MIN_GAP_MS) {
            lastTokenRefresh = liveness.now()
            void this.refreshToken().then(
              () => {},
              () => {},
            ).finally(start)
            return
          }
          start()
        }, delay)
      }
    }

    const stuckConnecting = () =>
      sock !== null && sock.readyState === WebSocket.CONNECTING && liveness.now() - connectingSince > CONNECT_TIMEOUT_MS

    const retryNow = () => {
      if (closed) return
      if (sock && (sock.readyState === WebSocket.OPEN || sock.readyState === WebSocket.CONNECTING)) return
      if (timer) {
        clearTimeout(timer)
        timer = null
      }
      attempt = 0
      start()
    }
    const resume = () => {
      if (closed || !isForeground()) return
      if (stuckConnecting()) {
        failsBeforeOpen += 1
        start()
        return
      }
      if (daemonPings && sock && sock.readyState === WebSocket.OPEN && liveness.now() - lastActive > RESUME_STALE_MS) {
        start()
        return
      }
      retryNow()
    }
    const onVisible = () => {
      if (document.visibilityState === 'visible') resume()
    }
    const stopWatchdog = liveness.every(() => {
      if (closed || !isForeground()) return
      if (stuckConnecting()) {
        failsBeforeOpen += 1
        start()
        return
      }
      if (daemonPings && sock && sock.readyState === WebSocket.OPEN && liveness.now() - lastActive > SILENCE_MS) connect()
    }, CHECK_MS)
    window.addEventListener('online', resume)
    window.addEventListener('focus', resume)
    document.addEventListener('visibilitychange', onVisible)

    start()
    return () => {
      closed = true
      stopWatchdog()
      window.removeEventListener('online', resume)
      window.removeEventListener('focus', resume)
      document.removeEventListener('visibilitychange', onVisible)
      if (timer) clearTimeout(timer)
      sock?.close()
    }
  }
}
