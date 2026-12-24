import { MOCK_MODE, session } from './index'
import type { VoiceTranscript } from './voice'

export interface LiveFinishResult {
  transcript: VoiceTranscript | null
  fallbackReason?: string
}

export interface LiveVoiceSession {
  send: (chunk: Blob) => void
  finish: (requestId: string, durationMs?: number, signal?: AbortSignal) => Promise<LiveFinishResult>
  cancel: () => void
}

export const LIVE_FINISH_TIMEOUT_MS = 30_000
export const LIVE_TOKEN_TIMEOUT_MS = 5_000
const LIVE_QUEUE_MAX = 512
const LIVE_REASON_MAX = 200

function shortReason(value: unknown, fallback: string): string {
  if (typeof value === 'string' && value.trim()) return value.trim().slice(0, LIVE_REASON_MAX)
  return fallback
}

export function liveVoiceUrl(botId: string, ticket: string): string {
  const scheme = location.protocol === 'https:' ? 'wss' : 'ws'
  return `${scheme}://${location.host}/api/bots/${encodeURIComponent(botId)}/voice/live?ticket=${encodeURIComponent(ticket)}`
}

async function mintVoiceTicket(botId: string, token: string): Promise<string> {
  const res = await fetch('/api/ws-tickets', {
    method: 'POST',
    headers: {
      'Content-Type': 'application/json',
      ...(token ? { 'X-AM-Token': token } : {}),
    },
    body: JSON.stringify({ purpose: 'voice', bot_id: botId }),
  })
  if (!res.ok) throw new Error(`voice ticket mint failed (${res.status})`)
  const body = (await res.json()) as { ticket?: unknown }
  if (typeof body.ticket !== 'string' || !body.ticket) throw new Error('voice ticket mint failed')
  return body.ticket
}

export function startLiveVoice(botId: string, mime: string, tokenProvider: () => Promise<string> = session): LiveVoiceSession | null {
  if (MOCK_MODE || typeof WebSocket === 'undefined' || typeof location === 'undefined') return null
  const queued: Blob[] = []
  let socket: WebSocket | null = null
  let opened = false
  let dead = false
  let settled = false
  let settledResult: LiveFinishResult | null = null
  let resolveFinal: ((res: LiveFinishResult) => void) | null = null
  let finalPromise: Promise<LiveFinishResult> | null = null
  let pendingEnd: string | null = null
  let timer: ReturnType<typeof setTimeout> | null = null

  const settle = (res: LiveFinishResult) => {
    if (settledResult === null) settledResult = res
    if (settled) return
    settled = true
    if (timer) clearTimeout(timer)
    resolveFinal?.(settledResult)
  }
  const settleFailure = (fallbackReason: string) => settle({ transcript: null, fallbackReason: shortReason(fallbackReason, 'ws_error') })
  const closeSocket = () => {
    try {
      socket?.close()
    } catch {
      //
    }
    socket = null
  }

  const ticketWithTimeout = Promise.race([
    tokenProvider().then((token) => mintVoiceTicket(botId, token)),
    new Promise<string>((_, reject) => setTimeout(() => reject(new Error('voice live token timeout')), LIVE_TOKEN_TIMEOUT_MS)),
  ])
  void ticketWithTimeout
    .then((ticket) => {
      if (dead) return
      const ws = new WebSocket(liveVoiceUrl(botId, ticket))
      socket = ws
      ws.onopen = () => {
        opened = true
        ws.send(JSON.stringify({ type: 'start', mime }))
        for (const chunk of queued.splice(0)) ws.send(chunk)
        if (pendingEnd) ws.send(pendingEnd)
      }
      ws.onmessage = (ev) => {
        if (typeof ev.data !== 'string') return
        try {
          const body = JSON.parse(ev.data) as { text?: unknown; model?: unknown; error?: unknown; reason?: unknown; live_error?: unknown }
          if (typeof body.text === 'string' && body.text.trim()) {
            const model = typeof body.model === 'string' && body.model.trim() ? body.model.trim() : undefined
            const fallbackReason = typeof body.live_error === 'string' && body.live_error.trim() ? body.live_error.trim().slice(0, LIVE_REASON_MAX) : undefined
            settle({ transcript: model ? { text: body.text, model, ...(fallbackReason ? { fallbackReason } : {}) } : { text: body.text, ...(fallbackReason ? { fallbackReason } : {}) }, ...(fallbackReason ? { fallbackReason } : {}) })
          } else if (body.error !== undefined) {
            settleFailure(shortReason(body.reason, shortReason(body.error, 'live_failed')))
          }
        } catch {
          settleFailure('ws_error')
        }
      }
      ws.onerror = () => settleFailure('ws_error')
      ws.onclose = () => settleFailure('ws_closed')
    })
    .catch(() => {
      dead = true
      settleFailure('token_error')
    })

  return {
    send(chunk) {
      if (dead || settled) return
      if (opened && socket?.readyState === WebSocket.OPEN) socket.send(chunk)
      else if (queued.length < LIVE_QUEUE_MAX) queued.push(chunk)
    },
    finish(requestId, durationMs, signal) {
      if (finalPromise) return finalPromise
      if (settledResult !== null) {
        finalPromise = Promise.resolve(settledResult)
        return finalPromise
      }
      finalPromise = new Promise<LiveFinishResult>((resolve) => {
        resolveFinal = resolve
        if (signal?.aborted) {
          settleFailure('aborted')
          closeSocket()
          return
        }
        timer = setTimeout(() => {
          settleFailure('timeout')
          closeSocket()
        }, LIVE_FINISH_TIMEOUT_MS)
        signal?.addEventListener(
          'abort',
          () => {
            settleFailure('aborted')
            closeSocket()
          },
          { once: true },
        )
        const end = JSON.stringify({ type: 'end', request_id: requestId, ...(durationMs ? { duration_ms: Math.round(durationMs) } : {}) })
        if (opened && socket?.readyState === WebSocket.OPEN) socket.send(end)
        else if (!dead) pendingEnd = end
        else settleFailure('token_error')
      })
      return finalPromise
    },
    cancel() {
      dead = true
      settleFailure('cancelled')
      closeSocket()
    },
  }
}
