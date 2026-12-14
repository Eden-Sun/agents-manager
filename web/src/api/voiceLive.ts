import { MOCK_MODE, session } from './index'
import type { VoiceTranscript } from './voice'

export interface LiveVoiceSession {
  send: (chunk: Blob) => void
  finish: (requestId: string, durationMs?: number, signal?: AbortSignal) => Promise<VoiceTranscript | null>
  cancel: () => void
}

export const LIVE_FINISH_TIMEOUT_MS = 30_000
export const LIVE_TOKEN_TIMEOUT_MS = 5_000
const LIVE_QUEUE_MAX = 512

export function liveVoiceUrl(botId: string, token: string): string {
  const scheme = location.protocol === 'https:' ? 'wss' : 'ws'
  return `${scheme}://${location.host}/api/bots/${encodeURIComponent(botId)}/voice/live?token=${encodeURIComponent(token)}`
}

export function startLiveVoice(botId: string, mime: string, tokenProvider: () => Promise<string> = session): LiveVoiceSession | null {
  if (MOCK_MODE || typeof WebSocket === 'undefined' || typeof location === 'undefined') return null
  const queued: Blob[] = []
  let socket: WebSocket | null = null
  let opened = false
  let dead = false
  let settled = false
  let resolveFinal: ((res: VoiceTranscript | null) => void) | null = null
  let finalPromise: Promise<VoiceTranscript | null> | null = null
  let pendingEnd: string | null = null
  let timer: ReturnType<typeof setTimeout> | null = null

  const settle = (res: VoiceTranscript | null) => {
    if (settled) return
    settled = true
    if (timer) clearTimeout(timer)
    resolveFinal?.(res)
  }
  const closeSocket = () => {
    try {
      socket?.close()
    } catch {
      //
    }
    socket = null
  }

  const tokenWithTimeout = Promise.race([
    tokenProvider(),
    new Promise<string>((_, reject) => setTimeout(() => reject(new Error('voice live token timeout')), LIVE_TOKEN_TIMEOUT_MS)),
  ])
  void tokenWithTimeout
    .then((token) => {
      if (dead) return
      const ws = new WebSocket(liveVoiceUrl(botId, token))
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
          const body = JSON.parse(ev.data) as { text?: unknown; model?: unknown; error?: unknown }
          if (typeof body.text === 'string' && body.text.trim()) {
            const model = typeof body.model === 'string' && body.model.trim() ? body.model.trim() : undefined
            settle(model ? { text: body.text, model } : { text: body.text })
          } else if (body.error !== undefined) settle(null)
        } catch {
          settle(null)
        }
      }
      ws.onerror = () => settle(null)
      ws.onclose = () => settle(null)
    })
    .catch(() => {
      dead = true
      settle(null)
    })

  return {
    send(chunk) {
      if (dead || settled) return
      if (opened && socket?.readyState === WebSocket.OPEN) socket.send(chunk)
      else if (queued.length < LIVE_QUEUE_MAX) queued.push(chunk)
    },
    finish(requestId, durationMs, signal) {
      if (finalPromise) return finalPromise
      finalPromise = new Promise<VoiceTranscript | null>((resolve) => {
        resolveFinal = resolve
        if (signal?.aborted) {
          settle(null)
          closeSocket()
          return
        }
        timer = setTimeout(() => {
          settle(null)
          closeSocket()
        }, LIVE_FINISH_TIMEOUT_MS)
        signal?.addEventListener(
          'abort',
          () => {
            settle(null)
            closeSocket()
          },
          { once: true },
        )
        const end = JSON.stringify({ type: 'end', request_id: requestId, ...(durationMs ? { duration_ms: Math.round(durationMs) } : {}) })
        if (opened && socket?.readyState === WebSocket.OPEN) socket.send(end)
        else if (!dead) pendingEnd = end
        else settle(null)
      })
      return finalPromise
    },
    cancel() {
      dead = true
      settle(null)
      closeSocket()
    },
  }
}
