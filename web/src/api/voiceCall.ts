import { MOCK_MODE, rawTransport } from './index'
import { nextMockCallId, startMockCallTalk } from './mockCallTalk'
import { VOICE_CALL_FRAME_BYTES, VOICE_CALL_MAX_BUFFERED_BYTES } from '../lib/voiceCallAudio'
import { ApiError } from './types'

export type VoiceCallServerState = 'connecting' | 'listening' | 'thinking' | 'speaking' | 'unknown'

export interface VoiceCallStateMsg {
  call_id: string
  state: VoiceCallServerState
  muted: boolean
  attention: boolean
  mutePending?: boolean
  greeting?: 'pending' | 'sent' | 'skipped'
  greeting_ms?: number
}

export interface VoiceCallNoticeMsg {
  code: string
  seconds?: number
}

export interface VoiceCallEndedMsg {
  reason: string
  detail?: string
  stillRecording?: boolean
  input?: 'other' | 'none'
}

export interface VoiceCallSaidMsg {
  call_id: string
  seq: number
  who: 'user' | 'claude'
  text: string
  after: string
  at: string
}

export interface VoiceCallCallbacks {
  onState: (msg: VoiceCallStateMsg) => void
  onNotice: (msg: VoiceCallNoticeMsg) => void
  onSaid?: (msg: VoiceCallSaidMsg) => void
  onEnded: (msg: VoiceCallEndedMsg) => void
  onStillRecording?: () => void
  onDetached: () => void
  onAudio: (frame: ArrayBuffer) => void
}

export interface VoiceCallConnection {
  sendAudio: (frame: ArrayBuffer) => void
  setMuted: (on: boolean) => void
  hangup: () => void
  hold: () => void
  played?: (ms: number) => void
  close: () => void
  isOpen?: () => boolean
}

export interface VoiceCallResume {
  callId: string
  confirm: boolean
  muted: boolean
  unmute?: boolean
}

export interface VoiceCallTransportDeps {
  mintTicket: (botId: string) => Promise<string>
  createSocket: (url: string) => WebSocket
  now: () => number
  foreground?: () => boolean
  heartbeatMs?: number
  heartbeat?: boolean
}

export interface VoiceCallHoldStatus {
  held: boolean
  heldSeconds: number
  remainingSeconds: number
  confirmationRequired: boolean
  muted?: boolean
}

export const VOICE_CALL_TICKET_TIMEOUT_MS = 5_000
export const VOICE_CALL_HEARTBEAT_MS = 5_000
export const VOICE_CALL_HEARTBEAT = true
const HANGUP_LINGER_MS = 15_000
const MAX_FRAMES_PER_SEC = 55

export function voiceCallUrl(botId: string, ticket: string): string {
  const scheme = location.protocol === 'https:' ? 'wss' : 'ws'
  return `${scheme}://${location.host}/api/bots/${encodeURIComponent(botId)}/voice/call?ticket=${encodeURIComponent(ticket)}`
}

export async function mintVoiceCallTicket(botId: string): Promise<string> {
  const body = (await rawTransport.request('POST', '/ws-tickets', { purpose: 'voice_call', bot_id: botId })) as { ticket?: unknown } | null
  if (typeof body?.ticket !== 'string' || !body.ticket) throw new Error('voice call ticket mint failed')
  return body.ticket
}

export async function fetchVoiceCallHold(botId: string, callId: string): Promise<VoiceCallHoldStatus | 'gone'> {
  try {
    const body = (await rawTransport.request('GET', voiceCallPath(botId, callId))) as Record<string, unknown> | null
    const num = (v: unknown) => (typeof v === 'number' && Number.isFinite(v) ? Math.max(0, v) : 0)
    const status: VoiceCallHoldStatus = {
      held: body?.held === true,
      heldSeconds: num(body?.held_seconds),
      remainingSeconds: num(body?.remaining_seconds),
      confirmationRequired: body?.confirmation_required === true,
    }
    if (typeof body?.muted === 'boolean') status.muted = body.muted
    return status
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return 'gone'
    throw e
  }
}

export async function hangupVoiceCallById(botId: string, callId: string): Promise<'ok' | 'gone'> {
  try {
    await rawTransport.request('POST', `${voiceCallPath(botId, callId)}/hangup`)
    return 'ok'
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return 'gone'
    throw e
  }
}

function voiceCallPath(botId: string, callId: string): string {
  return `/bots/${encodeURIComponent(botId)}/voice/call/${encodeURIComponent(callId)}`
}

const defaultForeground = () => typeof document === 'undefined' || document.visibilityState !== 'hidden'

const DEFAULT_DEPS: VoiceCallTransportDeps = {
  mintTicket: mintVoiceCallTicket,
  createSocket: (url) => {
    const ws = new WebSocket(url)
    ws.binaryType = 'arraybuffer'
    return ws
  },
  now: () => Date.now(),
  foreground: defaultForeground,
  heartbeatMs: VOICE_CALL_HEARTBEAT_MS,
}

const VALID_STATES = new Set<VoiceCallServerState>(['connecting', 'listening', 'thinking', 'speaking', 'unknown'])

function parseServerMessage(raw: string):
  | { type: 'state'; data: VoiceCallStateMsg }
  | { type: 'notice'; data: VoiceCallNoticeMsg }
  | { type: 'said'; data: VoiceCallSaidMsg }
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
          ...(msg.greeting === 'pending' || msg.greeting === 'sent' || msg.greeting === 'skipped' ? { greeting: msg.greeting } : {}),
          ...(typeof msg.greeting_ms === 'number' && msg.greeting_ms > 0 ? { greeting_ms: msg.greeting_ms } : {}),
        },
      }
    }
    if (msg.type === 'notice' && typeof msg.code === 'string') {
      if (typeof msg.seconds === 'number' && Number.isFinite(msg.seconds)) {
        return { type: 'notice', data: { code: msg.code, seconds: msg.seconds } }
      }
      return { type: 'notice', data: { code: msg.code } }
    }
    if (msg.type === 'said') {
      const { call_id, seq, who, text, after, at } = msg
      if (typeof call_id !== 'string' || !call_id || typeof seq !== 'number' || !Number.isInteger(seq) || seq < 1) return null
      if ((who !== 'user' && who !== 'claude') || typeof text !== 'string' || !text) return null
      if (typeof after !== 'string' || typeof at !== 'string' || !Number.isFinite(Date.parse(after)) || !Number.isFinite(Date.parse(at))) return null
      return { type: 'said', data: { call_id, seq, who, text, after, at } }
    }
    if (msg.type === 'ended') {
      const reason = typeof msg.reason === 'string' && msg.reason.trim() ? msg.reason.trim() : 'call_lost'
      const detail = typeof msg.detail === 'string' && msg.detail.trim() ? msg.detail.trim() : undefined
      const data: VoiceCallEndedMsg = detail ? { reason, detail } : { reason }
      if (msg.still_recording === true) data.stillRecording = true
      if (msg.input === 'other' || msg.input === 'none') data.input = msg.input
      return { type: 'ended', data }
    }
  } catch {
  }
  return null
}

function connectMockVoiceCall(botId: string, cb: VoiceCallCallbacks, resume?: VoiceCallResume): VoiceCallConnection {
  let closed = false
  let muted = resume?.muted ?? false
  let state: VoiceCallServerState = 'connecting'
  const callId = resume?.callId ?? nextMockCallId(botId)
  let stopTalk = () => {}
  const t1 = setTimeout(() => {
    if (closed) return
    state = 'connecting'
    cb.onState({ call_id: callId, state, muted, attention: false })
  }, 220)
  const t2 = setTimeout(() => {
    if (closed) return
    state = 'listening'
    stopTalk = startMockCallTalk(botId, callId, cb.onSaid)
    cb.onState({ call_id: callId, state, muted, attention: false })
    cb.onNotice({ code: 'tools_blocked' })
  }, 450)
  return {
    sendAudio() {},
    isOpen() {
      return !closed
    },
    setMuted(on) {
      if (closed) return
      muted = on
      cb.onState({ call_id: callId, state, muted, attention: false })
    },
    hangup() {
      if (closed) return
      closed = true
      clearTimeout(t1)
      clearTimeout(t2)
      stopTalk()
      cb.onEnded({ reason: 'hangup' })
    },
    hold() {
      if (closed) return
      closed = true
      clearTimeout(t1)
      clearTimeout(t2)
      stopTalk()
    },
    close() {
      if (closed) return
      closed = true
      clearTimeout(t1)
      clearTimeout(t2)
      stopTalk()
    },
  }
}

export function connectVoiceCall(
  botId: string,
  cb: VoiceCallCallbacks,
  deps: VoiceCallTransportDeps = DEFAULT_DEPS,
  ready?: Promise<number>,
  resume?: VoiceCallResume,
): VoiceCallConnection {
  if (MOCK_MODE && deps === DEFAULT_DEPS) return connectMockVoiceCall(botId, cb, resume)

  const pressedAt = deps.now()
  const foreground = deps.foreground ?? defaultForeground
  const heartbeatMs = deps.heartbeatMs ?? VOICE_CALL_HEARTBEAT_MS
  let started = resume !== undefined

  let socket: WebSocket | null = null
  let callId: string | null = resume?.callId ?? null
  let closed = false
  let endedSent = false
  let hangupSent = false
  let playedSent = false
  let heartbeat: ReturnType<typeof setInterval> | null = null
  const capFields = (deps.heartbeat ?? VOICE_CALL_HEARTBEAT) ? { heartbeat: true } : {}
  let muted = resume?.muted ?? false
  let muteSyncPending = false
  let unmute = resume?.unmute === true
  let awaitingState = resume !== undefined
  let adoptDaemonMute = false
  let followDaemonMute = false
  const sentTimestamps: number[] = []

  const stopHeartbeat = () => {
    if (heartbeat) clearInterval(heartbeat)
    heartbeat = null
  }

  const startHeartbeat = (ws: WebSocket) => {
    stopHeartbeat()
    heartbeat = setInterval(() => {
      if (socket !== ws || ws.readyState !== WebSocket.OPEN || !foreground()) return
      try {
        ws.send(JSON.stringify({ type: 'heartbeat' }))
      } catch {
      }
    }, heartbeatMs)
  }

  const closeSocket = () => {
    stopHeartbeat()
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

  const lingerForEnd = (ws: WebSocket) => {
    const done = () => {
      clearTimeout(timer)
      ws.onmessage = null
      ws.onclose = null
      try {
        ws.close()
      } catch {
      }
    }
    const timer = setTimeout(done, HANGUP_LINGER_MS)
    ws.onmessage = (ev: MessageEvent) => {
      if (typeof ev.data !== 'string') return
      const parsed = parseServerMessage(ev.data)
      if (parsed?.type !== 'ended') return
      done()
      if (parsed.data.stillRecording) cb.onStillRecording?.()
    }
    ws.onclose = done
  }

  const finish = (msg: VoiceCallEndedMsg) => {
    if (endedSent) return
    endedSent = true
    closed = true
    closeSocket()
    cb.onEnded(msg)
  }

  const detach = () => {
    if (closed || endedSent) return
    closed = true
    closeSocket()
    cb.onDetached()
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
      if (isResume && callId) detach()
      else finish({ reason: 'ticket_failed' })
      return
    }
    if (closed || endedSent) return
    const ticketMs = deps.now() - pressedAt

    let ws: WebSocket
    try {
      ws = deps.createSocket(voiceCallUrl(botId, ticket))
      ws.binaryType = 'arraybuffer'
    } catch {
      if (isResume && callId) detach()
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
        ws.send(JSON.stringify({ type: 'resume', call_id: callId, ...(resume?.confirm ? { confirm: true } : {}), ...capFields }))
        if (muted || unmute) {
          muteSyncPending = true
          ws.send(JSON.stringify({ type: 'mute', on: muted }))
        } else {
          adoptDaemonMute = true
        }
        ws.send(JSON.stringify({ type: 'heartbeat' }))
        startHeartbeat(ws)
      } else {
        const socketMs = deps.now() - pressedAt
        const begin = (mic?: number) => {
          if (closed || socket !== ws || ws.readyState !== WebSocket.OPEN) return
          started = true
          ws.send(JSON.stringify({ type: 'start', ...(mic === undefined ? {} : { mic, ticket: ticketMs, socket: socketMs }), ...capFields }))
          startHeartbeat(ws)
          if (muted) {
            muteSyncPending = true
            ws.send(JSON.stringify({ type: 'mute', on: true }))
          }
        }
        if (ready) void ready.then(begin, () => undefined)
        else begin()
      }
    }

    ws.onmessage = (ev) => {
      if (closed || socket !== ws) return
      if (typeof ev.data === 'string') {
        const parsed = parseServerMessage(ev.data)
        if (!parsed) return
        if (parsed.type === 'state') {
          if (parsed.data.call_id) callId = parsed.data.call_id
          awaitingState = false
          if (adoptDaemonMute) {
            adoptDaemonMute = false
            followDaemonMute = true
          }
          if (followDaemonMute && !muteSyncPending) muted = parsed.data.muted
          if (muteSyncPending) {
            if (parsed.data.muted === muted) {
              muteSyncPending = false
            } else {
              cb.onState({ ...parsed.data, muted, mutePending: true })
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
        if (parsed.type === 'said') {
          cb.onSaid?.(parsed.data)
          return
        }
        if (parsed.type === 'ended') {
          if (ready && !started && !hangupSent) return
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
      stopHeartbeat()
      if (closed || endedSent) return
      if (hangupSent) {
        finish({ reason: 'hangup' })
        return
      }
      if (ready && !started) {
        void ready.then(
          () => {
            if (!closed && !endedSent && !socket) void openAttempt(false)
          },
          () => undefined,
        )
        return
      }
      if (!callId) {
        finish({ reason: 'phone_lost' })
        return
      }
      detach()
    }
  }

  void openAttempt(resume !== undefined)

  return {
    sendAudio(frame) {
      if (closed || endedSent || muted || awaitingState) return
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
      unmute = !on
      adoptDaemonMute = false
      followDaemonMute = false
      muteSyncPending = true
      if (closed || endedSent) return
      if (socket && socket.readyState === WebSocket.OPEN) {
        try {
          socket.send(JSON.stringify({ type: 'mute', on }))
        } catch {
        }
      }
    },
    played(ms) {
      if (closed || endedSent || playedSent || resume || !foreground()) return
      if (!Number.isInteger(ms) || ms < 0 || ms > 600_000) return
      if (!socket || socket.readyState !== WebSocket.OPEN) return
      playedSent = true
      try {
        socket.send(JSON.stringify({ type: 'heartbeat', played_ms: ms }))
      } catch {
      }
    },
    isOpen() {
      return !closed && !endedSent && socket !== null && socket.readyState === WebSocket.OPEN
    },
    hangup() {
      if (closed || endedSent) return
      hangupSent = true
      stopHeartbeat()
      if (socket && socket.readyState === WebSocket.OPEN) {
        try {
          socket.send(JSON.stringify({ type: 'hangup' }))
          const ws = socket
          socket = null
          lingerForEnd(ws)
        } catch {
        }
      }
      finish({ reason: 'hangup' })
    },
    hold() {
      if (closed || endedSent) return
      closed = true
      if (socket && socket.readyState === WebSocket.OPEN) {
        try {
          socket.send(JSON.stringify({ type: 'hold' }))
        } catch {
        }
      }
      closeSocket()
    },
    close() {
      closed = true
      endedSent = true
      closeSocket()
    },
  }
}
