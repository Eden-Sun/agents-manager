import { MOCK_MODE, rawTransport } from './index'
import { ApiError } from './types'
import { VOICE_CALL_FRAME_BYTES, VOICE_CALL_MAX_BUFFERED_BYTES } from '../lib/voiceCallAudio'

export type VoiceCallServerState = 'switching' | 'connecting' | 'listening' | 'thinking' | 'speaking' | 'unknown'

export interface VoiceCallStateMsg {
  call_id: string
  state: VoiceCallServerState
  muted: boolean
  attention: boolean
  mode?: string
}

export interface VoiceCallNoticeMsg {
  code: string
  seconds?: number
}

export interface VoiceCallEndedMsg {
  reason: string
  detail?: string
}

export interface VoiceCallCallbacks {
  onState: (msg: VoiceCallStateMsg) => void
  onNotice: (msg: VoiceCallNoticeMsg) => void
  onEnded: (msg: VoiceCallEndedMsg) => void
  onReconnecting: (untilMs: number) => void
  onAudio: (frame: ArrayBuffer) => void
}

export interface VoiceCallConnection {
  sendAudio: (frame: ArrayBuffer) => void
  setMuted: (on: boolean) => void
  hangup: () => void
  close: () => void
}

export interface VoiceCallTransportDeps {
  mintTicket: (botId: string) => Promise<string>
  createSocket: (url: string) => WebSocket
  now: () => number
  reconnectWindowMs: number
  reconnectDelaysMs: readonly number[]
}

export const VOICE_CALL_RECONNECT_WINDOW_MS = 10_000
export const VOICE_CALL_TICKET_TIMEOUT_MS = 5_000
const MAX_FRAMES_PER_SEC = 55
const RECONNECT_DELAYS_MS = [400, 1200, 2400, 3000] as const

export function voiceCallUrl(botId: string, ticket: string): string {
  const scheme = location.protocol === 'https:' ? 'wss' : 'ws'
  return `${scheme}://${location.host}/api/bots/${encodeURIComponent(botId)}/voice/call?ticket=${encodeURIComponent(ticket)}`
}

export async function mintVoiceCallTicket(botId: string): Promise<string> {
  const body = (await rawTransport.request('POST', '/ws-tickets', { purpose: 'voice_call', bot_id: botId })) as { ticket?: unknown } | null
  if (typeof body?.ticket !== 'string' || !body.ticket) throw new Error('voice call ticket mint failed')
  return body.ticket
}

const DEFAULT_DEPS: VoiceCallTransportDeps = {
  mintTicket: mintVoiceCallTicket,
  createSocket: (url) => {
    const ws = new WebSocket(url)
    ws.binaryType = 'arraybuffer'
    return ws
  },
  now: () => Date.now(),
  reconnectWindowMs: VOICE_CALL_RECONNECT_WINDOW_MS,
  reconnectDelaysMs: RECONNECT_DELAYS_MS,
}

const VALID_STATES = new Set<VoiceCallServerState>(['switching', 'connecting', 'listening', 'thinking', 'speaking', 'unknown'])

export async function leavePhoneMode(botId: string): Promise<{ mode: string }> {
  try {
    const body = (await rawTransport.request('POST', `/bots/${encodeURIComponent(botId)}/voice/phone/leave`)) as { mode?: unknown } | null
    return { mode: typeof body?.mode === 'string' ? body.mode : 'returning' }
  } catch (e) {
    if (e instanceof ApiError && e.status === 409 && e.body.reason === 'phone_mode_off') {
      return { mode: 'off' }
    }
    throw e
  }
}

function parseServerMessage(raw: string):
  | { type: 'state'; data: VoiceCallStateMsg }
  | { type: 'notice'; data: VoiceCallNoticeMsg }
  | { type: 'ended'; data: VoiceCallEndedMsg }
  | null {
  try {
    const msg = JSON.parse(raw) as Record<string, unknown>
    if (msg.type === 'state') {
      const state = typeof msg.state === 'string' && VALID_STATES.has(msg.state as VoiceCallServerState) ? (msg.state as VoiceCallServerState) : 'unknown'
      const call_id = typeof msg.call_id === 'string' ? msg.call_id : ''
      return {
        type: 'state',
        data: {
          call_id,
          state,
          muted: msg.muted === true,
          attention: msg.attention === true,
          mode: typeof msg.mode === 'string' ? msg.mode : '',
        },
      }
    }
    if (msg.type === 'notice' && typeof msg.code === 'string') {
      if (typeof msg.seconds === 'number' && Number.isFinite(msg.seconds)) {
        return { type: 'notice', data: { code: msg.code, seconds: msg.seconds } }
      }
      return { type: 'notice', data: { code: msg.code } }
    }
    if (msg.type === 'ended') {
      const reason = typeof msg.reason === 'string' && msg.reason.trim() ? msg.reason.trim() : 'call_lost'
      const detail = typeof msg.detail === 'string' && msg.detail.trim() ? msg.detail.trim() : undefined
      return { type: 'ended', data: detail ? { reason, detail } : { reason } }
    }
  } catch {
  }
  return null
}

function connectMockVoiceCall(botId: string, cb: VoiceCallCallbacks): VoiceCallConnection {
  let closed = false
  let muted = false
  let state: VoiceCallServerState = 'switching'
  const callId = `mock-call-${botId}`
  const t0 = setTimeout(() => {
    if (closed) return
    state = 'switching'
    cb.onState({ call_id: callId, state, muted, attention: false })
  }, 30)
  const t1 = setTimeout(() => {
    if (closed) return
    state = 'connecting'
    cb.onState({ call_id: callId, state, muted, attention: false })
  }, 220)
  const t2 = setTimeout(() => {
    if (closed) return
    state = 'listening'
    cb.onState({ call_id: callId, state, muted, attention: false })
    cb.onNotice({ code: 'tools_blocked' })
  }, 450)
  return {
    sendAudio() {},
    setMuted(on) {
      if (closed) return
      muted = on
      cb.onState({ call_id: callId, state, muted, attention: false })
    },
    hangup() {
      if (closed) return
      closed = true
      clearTimeout(t0)
      clearTimeout(t1)
      clearTimeout(t2)
      cb.onEnded({ reason: 'hangup' })
    },
    close() {
      closed = true
      clearTimeout(t0)
      clearTimeout(t1)
      clearTimeout(t2)
    },
  }
}

export function connectVoiceCall(
  botId: string,
  cb: VoiceCallCallbacks,
  deps: VoiceCallTransportDeps = DEFAULT_DEPS,
  stopJobs = 0,
): VoiceCallConnection {
  if (MOCK_MODE && deps === DEFAULT_DEPS) return connectMockVoiceCall(botId, cb)

  let socket: WebSocket | null = null
  let callId: string | null = null
  let closed = false
  let endedSent = false
  let hangupSent = false
  let reconnecting = false
  let reconnectDeadline = 0
  let reconnectAttempt = 0
  let reconnectTimer: ReturnType<typeof setTimeout> | null = null
  let deadlineTimer: ReturnType<typeof setTimeout> | null = null
  let muted = false
  let muteSyncPending = false
  let serverState: VoiceCallServerState | null = null
  const sentTimestamps: number[] = []

  const clearTimers = () => {
    if (reconnectTimer) {
      clearTimeout(reconnectTimer)
      reconnectTimer = null
    }
    if (deadlineTimer) {
      clearTimeout(deadlineTimer)
      deadlineTimer = null
    }
  }

  const closeSocket = () => {
    const ws = socket
    socket = null
    if (!ws) return
    ws.onopen = null
    ws.onmessage = null
    ws.onerror = null
    ws.onclose = null
    try {
      ws.close()
    } catch {
    }
  }

  const finish = (msg: VoiceCallEndedMsg) => {
    if (endedSent) return
    endedSent = true
    closed = true
    reconnecting = false
    clearTimers()
    closeSocket()
    cb.onEnded(msg)
  }

  const scheduleReconnect = () => {
    if (closed || endedSent || hangupSent) return
    if (!callId) {
      finish({ reason: 'phone_lost' })
      return
    }
    const now = deps.now()
    if (!reconnecting) {
      reconnecting = true
      reconnectAttempt = 0
      reconnectDeadline = now + deps.reconnectWindowMs
      cb.onReconnecting(reconnectDeadline)
      deadlineTimer = setTimeout(() => {
        if (!closed && reconnecting) finish({ reason: 'phone_lost' })
      }, deps.reconnectWindowMs)
    }
    const remaining = reconnectDeadline - now
    if (remaining <= 0) {
      finish({ reason: 'phone_lost' })
      return
    }
    const delay = Math.min(
      deps.reconnectDelaysMs[Math.min(reconnectAttempt, deps.reconnectDelaysMs.length - 1)] ?? 1000,
      remaining,
    )
    reconnectAttempt += 1
    reconnectTimer = setTimeout(() => {
      reconnectTimer = null
      if (!closed) void openAttempt(true)
    }, delay)
  }

  const openAttempt = async (isResume: boolean) => {
    if (closed || endedSent) return
    let ticket: string
    try {
      ticket = await Promise.race([
        deps.mintTicket(botId),
        new Promise<string>((_, reject) => setTimeout(() => reject(new Error('ticket_timeout')), VOICE_CALL_TICKET_TIMEOUT_MS)),
      ])
    } catch {
      if (isResume && callId) scheduleReconnect()
      else finish({ reason: 'ticket_failed' })
      return
    }
    if (closed || endedSent) return

    let ws: WebSocket
    try {
      ws = deps.createSocket(voiceCallUrl(botId, ticket))
      ws.binaryType = 'arraybuffer'
    } catch {
      if (isResume && callId) scheduleReconnect()
      else finish({ reason: 'phone_lost' })
      return
    }
    socket = ws

    ws.onopen = () => {
      if (closed || socket !== ws) {
        try {
          ws.close()
        } catch {
        }
        return
      }
      if (isResume && callId) {
        ws.send(JSON.stringify({ type: 'resume', call_id: callId }))
        muteSyncPending = true
        ws.send(JSON.stringify({ type: 'mute', on: muted }))
      } else {
        ws.send(JSON.stringify(stopJobs > 0 ? { type: 'start', stop_background_jobs: stopJobs } : { type: 'start' }))
        if (muted) {
          muteSyncPending = true
          ws.send(JSON.stringify({ type: 'mute', on: true }))
        }
      }
    }

    ws.onmessage = (ev) => {
      if (closed || socket !== ws) return
      if (typeof ev.data === 'string') {
        const parsed = parseServerMessage(ev.data)
        if (!parsed) return
        if (parsed.type === 'state') {
          if (parsed.data.call_id) callId = parsed.data.call_id
          serverState = parsed.data.state
          if (reconnecting) {
            reconnecting = false
            clearTimers()
          }
          if (muteSyncPending) {
            if (parsed.data.muted === muted) {
              muteSyncPending = false
            } else {
              cb.onState({ ...parsed.data, muted })
              return
            }
          }
          cb.onState(parsed.data)
          return
        }
        if (parsed.type === 'notice') {
          cb.onNotice(parsed.data)
          return
        }
        if (parsed.type === 'ended') {
          finish(parsed.data)
        }
        return
      }
      if (ev.data instanceof ArrayBuffer) {
        cb.onAudio(ev.data)
      } else if (typeof Blob !== 'undefined' && ev.data instanceof Blob) {
        void ev.data.arrayBuffer().then((buf) => {
          if (!closed) cb.onAudio(buf)
        })
      }
    }

    ws.onerror = () => {}

    ws.onclose = () => {
      if (socket !== ws) return
      socket = null
      if (closed || endedSent) return
      if (hangupSent) {
        finish({ reason: 'hangup' })
        return
      }
      scheduleReconnect()
    }
  }

  void openAttempt(false)

  return {
    sendAudio(frame) {
      if (closed || endedSent || reconnecting || muted || serverState === 'switching') return
      if (frame.byteLength !== VOICE_CALL_FRAME_BYTES) return
      if (!socket || socket.readyState !== WebSocket.OPEN) return
      if (socket.bufferedAmount > VOICE_CALL_MAX_BUFFERED_BYTES) return
      const now = deps.now()
      while (sentTimestamps.length > 0 && now - sentTimestamps[0] >= 1000) sentTimestamps.shift()
      if (sentTimestamps.length >= MAX_FRAMES_PER_SEC) return
      sentTimestamps.push(now)
      try {
        socket.send(frame)
      } catch {
      }
    },
    setMuted(on) {
      muted = on
      muteSyncPending = true
      if (closed || endedSent || reconnecting) return
      if (socket && socket.readyState === WebSocket.OPEN) {
        try {
          socket.send(JSON.stringify({ type: 'mute', on }))
        } catch {
        }
      }
    },
    hangup() {
      if (closed || endedSent) return
      hangupSent = true
      reconnecting = false
      clearTimers()
      if (socket && socket.readyState === WebSocket.OPEN) {
        try {
          socket.send(JSON.stringify({ type: 'hangup' }))
        } catch {
        }
      }
      finish({ reason: 'hangup' })
    },
    close() {
      closed = true
      endedSent = true
      reconnecting = false
      clearTimers()
      closeSocket()
    },
  }
}
