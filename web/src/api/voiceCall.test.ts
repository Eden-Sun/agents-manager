import test from 'node:test'
import assert from 'node:assert/strict'
import { connectVoiceCall, voiceCallUrl, type VoiceCallEndedMsg, type VoiceCallNoticeMsg, type VoiceCallStateMsg } from './voiceCall'
import { FrameChunker, VOICE_CALL_FRAME_BYTES, VOICE_CALL_FRAME_SAMPLES, int16ToS16leBuffer, s16leBufferToFloat32 } from '../lib/voiceCallAudio'
import { acquireMic, releaseMic, resetMicLockForTest, useMicLock } from '../lib/micLock'

class FakeSocket {
  static readonly OPEN = 1
  static readonly CLOSED = 3
  readyState = FakeSocket.OPEN
  binaryType = 'arraybuffer'
  bufferedAmount = 0
  sent: Array<string | ArrayBuffer> = []
  onopen: (() => void) | null = null
  onmessage: ((ev: { data: unknown }) => void) | null = null
  onerror: (() => void) | null = null
  onclose: (() => void) | null = null
  url: string

  constructor(url: string) {
    this.url = url
  }

  send(data: string | ArrayBuffer) {
    this.sent.push(data)
  }

  close() {
    this.readyState = FakeSocket.CLOSED
  }

  emitOpen() {
    this.onopen?.()
  }

  emitMessage(data: unknown) {
    this.onmessage?.({ data })
  }

  emitClose() {
    this.readyState = FakeSocket.CLOSED
    this.onclose?.()
  }
}

function patchGlobal(key: 'location' | 'WebSocket', value: unknown): () => void {
  const prev = Object.getOwnPropertyDescriptor(globalThis, key)
  Object.defineProperty(globalThis, key, { value, writable: true, configurable: true })
  return () => {
    if (prev) Object.defineProperty(globalThis, key, prev)
    else delete (globalThis as Record<string, unknown>)[key]
  }
}

test('voiceCallUrl 只帶 ticket，不帶 token', () => {
  const restore = patchGlobal('location', { protocol: 'https:', host: 'agm.example' })
  try {
    const u = voiceCallUrl('b1', 'tk-123')
    assert.equal(u, 'wss://agm.example/api/bots/b1/voice/call?ticket=tk-123')
    assert.doesNotMatch(u, /token=/)
  } finally {
    restore()
  }
})

test('FrameChunker 與 s16le 轉換每則精準輸出 960 bytes', () => {
  const chunker = new FrameChunker()
  const frames: ArrayBuffer[] = []
  const part1 = new Int16Array(300)
  const part2 = new Int16Array(700)
  part1.fill(1024)
  part2.fill(-1024)
  chunker.push(part1, (f) => frames.push(f))
  assert.equal(frames.length, 0)
  chunker.push(part2, (f) => frames.push(f))
  assert.equal(frames.length, 2)
  assert.equal(frames[0]!.byteLength, VOICE_CALL_FRAME_BYTES)
  assert.equal(frames[1]!.byteLength, VOICE_CALL_FRAME_BYTES)

  const roundtrip = s16leBufferToFloat32(int16ToS16leBuffer(new Int16Array([0, 16384, -16384])))
  assert.equal(roundtrip.length, 3)
  assert.ok(Math.abs(roundtrip[1]! - 0.5) < 0.001)
  assert.ok(Math.abs(roundtrip[2]! + 0.5) < 0.001)
})

test('connectVoiceCall：送 start、960B 音訊與背壓丟棄、斷線重簽 ticket 送 resume', async () => {
  const restoreLoc = patchGlobal('location', { protocol: 'https:', host: 'agm.example' })
  const restoreWS = patchGlobal('WebSocket', FakeSocket)

  const sockets: FakeSocket[] = []
  let ticketSeq = 0
  let now = 1_000
  const states: VoiceCallStateMsg[] = []
  const notices: VoiceCallNoticeMsg[] = []
  const ended: VoiceCallEndedMsg[] = []
  const reconnecting: number[] = []
  const audioIn: ArrayBuffer[] = []

  try {
    const conn = connectVoiceCall(
      'b1',
      {
        onState: (m) => states.push(m),
        onNotice: (m) => notices.push(m),
        onEnded: (m) => ended.push(m),
        onReconnecting: (u) => reconnecting.push(u),
        onAudio: (f) => audioIn.push(f),
      },
      {
        mintTicket: async () => `tk-${++ticketSeq}`,
        createSocket: (url) => {
          const s = new FakeSocket(url)
          sockets.push(s)
          return s as unknown as WebSocket
        },
        now: () => now,
        reconnectWindowMs: 10_000,
        reconnectDelaysMs: [10],
      },
    )

    await new Promise((r) => setTimeout(r, 10))
    assert.equal(sockets.length, 1)
    assert.match(sockets[0]!.url, /ticket=tk-1/)
    sockets[0]!.emitOpen()
    assert.equal(sockets[0]!.sent[0], '{"type":"start"}')

    sockets[0]!.emitMessage(JSON.stringify({ type: 'state', call_id: 'c1', state: 'listening', muted: false, attention: false }))
    assert.equal(states.length, 1)
    assert.equal(states[0]!.call_id, 'c1')

    const badFrame = new ArrayBuffer(100)
    const okFrame = new ArrayBuffer(VOICE_CALL_FRAME_BYTES)
    conn.sendAudio(badFrame)
    conn.sendAudio(okFrame)
    assert.equal(sockets[0]!.sent.length, 2)
    assert.equal((sockets[0]!.sent[1] as ArrayBuffer).byteLength, VOICE_CALL_FRAME_BYTES)

    sockets[0]!.bufferedAmount = 9601
    conn.sendAudio(okFrame)
    assert.equal(sockets[0]!.sent.length, 2)
    sockets[0]!.bufferedAmount = 0

    conn.setMuted(true)
    assert.equal(sockets[0]!.sent[2], '{"type":"mute","on":true}')
    conn.sendAudio(okFrame)
    assert.equal(sockets[0]!.sent.length, 3)

    sockets[0]!.emitMessage(JSON.stringify({ type: 'notice', code: 'tools_blocked' }))
    assert.equal(notices.length, 1)
    assert.equal(notices[0]!.code, 'tools_blocked')
    assert.equal(notices[0]!.seconds, undefined)

    sockets[0]!.emitMessage(JSON.stringify({ type: 'notice', code: 'ending_soon', seconds: 60 }))
    assert.equal(notices.length, 2)
    assert.equal(notices[1]!.code, 'ending_soon')
    assert.equal(notices[1]!.seconds, 60)

    sockets[0]!.emitMessage(new ArrayBuffer(VOICE_CALL_FRAME_BYTES))
    assert.equal(audioIn.length, 1)

    sockets[0]!.emitClose()
    assert.equal(reconnecting.length, 1)
    assert.equal(reconnecting[0], 11_000)

    await new Promise((r) => setTimeout(r, 40))
    assert.equal(sockets.length, 2)
    assert.match(sockets[1]!.url, /ticket=tk-2/)
    sockets[1]!.emitOpen()
    assert.equal(sockets[1]!.sent[0], '{"type":"resume","call_id":"c1"}')
    assert.equal(sockets[1]!.sent[1], '{"type":"mute","on":true}')

    sockets[1]!.emitMessage(JSON.stringify({ type: 'state', call_id: 'c1', state: 'speaking', muted: true, attention: false }))
    assert.equal(states.length, 2)
    assert.equal(states[1]!.state, 'speaking')
    assert.equal(states[1]!.muted, true)

    sockets[1]!.emitMessage(JSON.stringify({ type: 'ended', reason: 'timeout' }))
    assert.equal(ended.length, 1)
    assert.equal(ended[0]!.reason, 'timeout')
    conn.close()
  } finally {
    restoreLoc()
    restoreWS()
  }
})

test('micLock：通話取得麥克風會取消語音輸入，且通話中語音輸入與語音對話不能搶麥克風', () => {
  resetMicLockForTest()
  let inputReleased = false
  assert.equal(acquireMic('input', () => { inputReleased = true }), true)
  assert.equal(useMicLock.getState().owner, 'input')

  assert.equal(acquireMic('call', () => {}), true)
  assert.equal(inputReleased, true)
  assert.equal(useMicLock.getState().owner, 'call')

  assert.equal(acquireMic('input', () => {}), false)
  assert.equal(acquireMic('conversation', () => {}), false)
  assert.equal(useMicLock.getState().owner, 'call')

  releaseMic('call')
  assert.equal(useMicLock.getState().owner, null)
  assert.equal(VOICE_CALL_FRAME_SAMPLES, 480)
})

test('review #2 & #3：30 幀突發播放不重疊，且 underrun 後起始緩衝為 60-80ms', async () => {
  const { createCallPlayer, VOICE_CALL_START_BUFFER_SECS } = await import('../lib/voiceCallAudio')
  assert.ok(VOICE_CALL_START_BUFFER_SECS >= 0.06 && VOICE_CALL_START_BUFFER_SECS <= 0.08)

  const scheduled: Array<{ start: number; end: number; stopped: boolean }> = []
  const fakeCtx = {
    currentTime: 0,
    createBuffer: (_ch: number, len: number, sr: number) => ({
      duration: len / sr,
      copyToChannel: () => {},
    }),
    createBufferSource: () => {
      const rec = { start: 0, end: 0, stopped: false }
      return {
        buffer: null as { duration: number } | null,
        onended: null as (() => void) | null,
        connect: () => {},
        start(when: number) {
          rec.start = when
          rec.end = when + (this.buffer?.duration ?? 0.02)
          scheduled.push(rec)
        },
        stop() {
          rec.stopped = true
        },
      }
    },
    destination: {},
  }

  const player = createCallPlayer(fakeCtx as unknown as AudioContext)
  const frame = new ArrayBuffer(VOICE_CALL_FRAME_BYTES)
  for (let i = 0; i < 30; i++) player.play(frame)

  const live = scheduled.filter((n) => !n.stopped)
  assert.ok(live.length > 0)
  assert.ok(live[0]!.start >= 0.06 && live[0]!.start <= 0.08, `start buffer ${live[0]!.start}`)
  for (let i = 1; i < live.length; i++) {
    assert.ok(live[i]!.start >= live[i - 1]!.end - 1e-6, `overlap at ${i}: ${live[i]!.start} < ${live[i - 1]!.end}`)
  }
  assert.ok(live[live.length - 1]!.end <= 0.2 + 1e-6, `exceeded 200ms: ${live[live.length - 1]!.end}`)
})

test('review #4：重連期間取消靜音後 resume 必送 mute:false，且舊的 in-flight state 不得把靜音翻回舊值', async () => {
  const restoreLoc = patchGlobal('location', { protocol: 'https:', host: 'agm.example' })
  const restoreWS = patchGlobal('WebSocket', FakeSocket)
  const sockets: FakeSocket[] = []
  const states: VoiceCallStateMsg[] = []
  let seq = 0

  try {
    const conn = connectVoiceCall(
      'b1',
      {
        onState: (m) => states.push(m),
        onNotice: () => {},
        onEnded: () => {},
        onReconnecting: () => {},
        onAudio: () => {},
      },
      {
        mintTicket: async () => `tk-${++seq}`,
        createSocket: (url) => {
          const s = new FakeSocket(url)
          sockets.push(s)
          return s as unknown as WebSocket
        },
        now: () => 1_000,
        reconnectWindowMs: 10_000,
        reconnectDelaysMs: [10],
      },
    )

    await new Promise((r) => setTimeout(r, 10))
    sockets[0]!.emitOpen()
    sockets[0]!.emitMessage(JSON.stringify({ type: 'state', call_id: 'c1', state: 'listening', muted: false, attention: false }))

    conn.setMuted(true)
    sockets[0]!.emitMessage(JSON.stringify({ type: 'state', call_id: 'c1', state: 'speaking', muted: false, attention: false }))
    assert.equal(states[states.length - 1]!.muted, true, 'in-flight state must not revert muted to false')

    sockets[0]!.emitMessage(JSON.stringify({ type: 'state', call_id: 'c1', state: 'speaking', muted: true, attention: false }))
    assert.equal(states[states.length - 1]!.muted, true)

    sockets[0]!.emitClose()
    conn.setMuted(false)
    await new Promise((r) => setTimeout(r, 35))
    assert.equal(sockets.length, 2)
    sockets[1]!.emitOpen()
    assert.equal(sockets[1]!.sent[0], '{"type":"resume","call_id":"c1"}')
    assert.equal(sockets[1]!.sent[1], '{"type":"mute","on":false}')

    sockets[1]!.emitMessage(JSON.stringify({ type: 'state', call_id: 'c1', state: 'listening', muted: true, attention: false }))
    assert.equal(states[states.length - 1]!.muted, false, 'stale resume state must not revert unmute')
    conn.close()
  } finally {
    restoreLoc()
    restoreWS()
  }
})

test('review #6：24kHz AudioContext 無法接 stream 時改用預設取樣率重試，失敗路徑必停 track 並關閉 context', async () => {
  const { createBrowserCallAudio } = await import('../lib/voiceCallAudio')

  let tracksStopped = 0
  const closedCtxs: number[] = []
  const makeStream = () => ({
    getTracks: () => [{ stop: () => { tracksStopped++ } }],
    getAudioTracks: () => [{ addEventListener: () => {} }],
  })

  let createdRates: Array<number | undefined> = []
  class RetryAC {
    sampleRate: number
    destination = {}
    constructor(opts?: { sampleRate?: number }) {
      createdRates.push(opts?.sampleRate)
      this.sampleRate = opts?.sampleRate ?? 48_000
    }
    createMediaStreamSource() {
      if (this.sampleRate === 24_000) throw new Error('sample rate mismatch')
      return { connect: () => {}, disconnect: () => {} }
    }
    createScriptProcessor() {
      return { onaudioprocess: null, connect: () => {}, disconnect: () => {} }
    }
    createGain() {
      return { gain: { value: 0 }, connect: () => {}, disconnect: () => {} }
    }
    resume() {
      return Promise.resolve()
    }
    close() {
      closedCtxs.push(this.sampleRate)
      return Promise.resolve()
    }
  }

  const audio = await createBrowserCallAudio(
    { onFrame: () => {}, onInterrupt: () => {} },
    {
      getUserMedia: async () => makeStream() as unknown as MediaStream,
      AudioContextCtor: RetryAC as unknown as typeof AudioContext,
    },
  )
  assert.deepEqual(createdRates, [24_000, undefined])
  assert.deepEqual(closedCtxs, [24_000])
  assert.equal(tracksStopped, 0)
  audio.stop()
  assert.equal(tracksStopped, 1)

  tracksStopped = 0
  closedCtxs.length = 0
  class FailProcessorAC extends RetryAC {
    createMediaStreamSource() {
      return { connect: () => {}, disconnect: () => {} }
    }
    createScriptProcessor(): never {
      throw new Error('processor failed')
    }
  }
  await assert.rejects(() =>
    createBrowserCallAudio(
      { onFrame: () => {}, onInterrupt: () => {} },
      {
        getUserMedia: async () => makeStream() as unknown as MediaStream,
        AudioContextCtor: FailProcessorAC as unknown as typeof AudioContext,
      },
    ),
  )
  assert.equal(tracksStopped, 1, 'tracks must stop when setup throws')
  assert.equal(closedCtxs.length, 1, 'AudioContext must close when setup throws')
})

test('switching 狀態下暫停送音訊，但 mute、hangup 與 resume 照常運作', async () => {
  const restoreLoc = patchGlobal('location', { protocol: 'https:', host: 'agm.example' })
  const restoreWS = patchGlobal('WebSocket', FakeSocket)
  const sockets: FakeSocket[] = []
  const states: VoiceCallStateMsg[] = []
  let seq = 0

  try {
    const conn = connectVoiceCall(
      'b1',
      {
        onState: (m) => states.push(m),
        onNotice: () => {},
        onEnded: () => {},
        onReconnecting: () => {},
        onAudio: () => {},
      },
      {
        mintTicket: async () => `tk-${++seq}`,
        createSocket: (url) => {
          const s = new FakeSocket(url)
          sockets.push(s)
          return s as unknown as WebSocket
        },
        now: () => 1_000,
        reconnectWindowMs: 10_000,
        reconnectDelaysMs: [10],
      },
    )

    await new Promise((r) => setTimeout(r, 10))
    sockets[0]!.emitOpen()
    sockets[0]!.emitMessage(JSON.stringify({ type: 'state', call_id: 'c-sw', state: 'switching', muted: false, attention: false }))
    assert.equal(states[0]!.state, 'switching')

    conn.sendAudio(new ArrayBuffer(VOICE_CALL_FRAME_BYTES))
    assert.equal(sockets[0]!.sent.length, 1, 'no audio sent during switching')

    conn.setMuted(true)
    assert.equal(sockets[0]!.sent[1], '{"type":"mute","on":true}')

    sockets[0]!.emitClose()
    await new Promise((r) => setTimeout(r, 35))
    assert.equal(sockets.length, 2)
    sockets[1]!.emitOpen()
    assert.equal(sockets[1]!.sent[0], '{"type":"resume","call_id":"c-sw"}')
    assert.equal(sockets[1]!.sent[1], '{"type":"mute","on":true}')

    conn.setMuted(false)
    sockets[1]!.emitMessage(JSON.stringify({ type: 'state', call_id: 'c-sw', state: 'listening', muted: false, attention: false }))
    conn.sendAudio(new ArrayBuffer(VOICE_CALL_FRAME_BYTES))
    assert.equal(sockets[1]!.sent[sockets[1]!.sent.length - 1] instanceof ArrayBuffer, true)

    conn.hangup()
    assert.equal(sockets[1]!.sent[sockets[1]!.sent.length - 1], '{"type":"hangup"}')
  } finally {
    restoreLoc()
    restoreWS()
  }
})

test('toBotPhone 正規化、bot_status 更新 phone，且 phone.mode 非 off 時 composerState 不鎖送出', async () => {
  const { toBotPhone, mergeBotPatch } = await import('./normalize')
  const { composerState } = await import('../store/selectors')
  const { resetStoreForTest, useStore } = await import('../store/store')

  assert.equal(toBotPhone(null), null)
  assert.deepEqual(toBotPhone({ ready: false, reason: 'login_missing', mode: 'off', waiting: null, detail: null }), {
    ready: false,
    reason: 'login_missing',
    mode: 'off',
    waiting: null,
    detail: null,
  })
  assert.deepEqual(toBotPhone({ ready: true, reason: null, mode: 'on', waiting: 'permission', detail: null }), {
    ready: true,
    reason: null,
    mode: 'on',
    waiting: 'permission',
    detail: null,
  })
  assert.deepEqual(toBotPhone({ ready: true, reason: null, mode: 'on', waiting: 'draft', detail: null }), {
    ready: true,
    reason: null,
    mode: 'on',
    waiting: 'draft',
    detail: null,
  })

  const { ApiError } = await import('./types')
  const { errTextForTest } = await import('../store/store')
  assert.match(errTextForTest(new ApiError(409, { reason: 'phone_mode' }, 'conflict')), /語音模式/)

  resetStoreForTest()
  const baseBot = {
    id: 'b1',
    name: 'am-claude',
    project_id: 'p1',
    kind: 'claude',
    identity: null,
    model: 'opus',
    effort: 'medium',
    fast: false,
    persona: null,
    args: [],
    autostart: false,
    inject_hooks: true,
    auto_approve: false,
    env: {},
    herdr_session: null,
    managed_by: 'user',
    parent_bot_id: null,
    primary: false,
    primary_position: 0,
    needs_restart: false,
    cwd: null,
    share_profile: null,
    share_enabled: false,
    phone: { ready: true, reason: null, mode: 'switching' as const, waiting: null, detail: null },
    created_at: '2026-12-25T00:00:00Z',
  }
  const patched = mergeBotPatch(baseBot as never, {
    phone: { ready: true, reason: null, mode: 'stuck', waiting: null, detail: 'restart exited 1' },
  })
  assert.deepEqual(patched.phone, { ready: true, reason: null, mode: 'stuck', waiting: null, detail: 'restart exited 1' })

  useStore.setState({
    connected: true,
    projects: [{ id: 'p1', label: 'demo', path: '/tmp', host: 'local', created_at: '' }],
    bots: [baseBot],
    runs: {},
  } as never)
  const cs = composerState(useStore.getState(), 'b1')
  assert.equal(cs.disabled, false)
  assert.equal(cs.queued, true)
  resetStoreForTest()
})
