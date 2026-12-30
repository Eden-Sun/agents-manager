import test from 'node:test'
import assert from 'node:assert/strict'
import { connectVoiceCall, fetchVoiceCallHold, hangupVoiceCallById, voiceCallUrl, type VoiceCallEndedMsg, type VoiceCallNoticeMsg, type VoiceCallStateMsg } from './voiceCall'
import { installMockTransport, rawTransport } from './index'
import { ApiError } from './types'
import { FrameChunker, VOICE_CALL_FRAME_BYTES, VOICE_CALL_FRAME_SAMPLES, int16ToS16leBuffer, s16leBufferToFloat32, waitForRunningContext } from '../lib/voiceCallAudio'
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

test('connectVoiceCall：送 start、960B 音訊與背壓丟棄；socket 斷線不重連，交給保留流程', async () => {
  const restoreLoc = patchGlobal('location', { protocol: 'https:', host: 'agm.example' })
  const restoreWS = patchGlobal('WebSocket', FakeSocket)

  const sockets: FakeSocket[] = []
  let ticketSeq = 0
  let now = 1_000
  const states: VoiceCallStateMsg[] = []
  const notices: VoiceCallNoticeMsg[] = []
  const ended: VoiceCallEndedMsg[] = []
  let detached = 0
  const audioIn: ArrayBuffer[] = []

  try {
    const conn = connectVoiceCall(
      'b1',
      {
        onState: (m) => states.push(m),
        onNotice: (m) => notices.push(m),
        onEnded: (m) => ended.push(m),
        onDetached: () => detached++,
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
        foreground: () => true,
        heartbeatMs: 60_000,
      },
    )

    await new Promise((r) => setTimeout(r, 10))
    assert.equal(sockets.length, 1)
    assert.match(sockets[0]!.url, /ticket=tk-1/)
    sockets[0]!.emitOpen()
    assert.equal(sockets[0]!.sent[0], '{"type":"start","heartbeat":true}')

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
    assert.equal(detached, 1)
    await new Promise((r) => setTimeout(r, 40))
    assert.equal(sockets.length, 1, 'no socket is reopened by the transport')
    assert.equal(ended.length, 0, 'a dropped link does not end the call')
    now += 1
  } finally {
    restoreLoc()
    restoreWS()
  }
})

test('掛斷後連線多留一下，只為了收到「Mac 上的 Claude 還在用麥克風」', async () => {
  const restoreLoc = patchGlobal('location', { protocol: 'https:', host: 'agm.example' })
  const restoreWS = patchGlobal('WebSocket', FakeSocket)
  try {
    for (const still of [true, false]) {
      const sockets: FakeSocket[] = []
      const seen: string[] = []
      const conn = connectVoiceCall(
        'b1',
        {
          onState() {},
          onNotice() {},
          onAudio: () => seen.push('audio'),
          onDetached() {},
          onEnded: (m) => seen.push(m.reason),
          onStillRecording: () => seen.push('still'),
        },
        {
          mintTicket: async () => 't',
          now: Date.now,
                    createSocket: (u) => {
            const s = new FakeSocket(u)
            sockets.push(s)
            return s as unknown as WebSocket
          },
        },
      )
      await new Promise((r) => setTimeout(r, 5))
      const ws = sockets[0]!
      ws.readyState = FakeSocket.OPEN
      ws.emitOpen()
      conn.hangup()
      assert.deepEqual(seen, ['hangup'])
      ws.emitMessage(new ArrayBuffer(VOICE_CALL_FRAME_BYTES))
      ws.emitMessage(JSON.stringify({ type: 'ended', reason: 'hangup', ...(still ? { still_recording: true } : {}) }))
      assert.deepEqual(seen, still ? ['hangup', 'still'] : ['hangup'])
      assert.equal(ws.readyState, FakeSocket.CLOSED)
      assert.equal(sockets.length, 1)
    }
  } finally {
    restoreWS()
    restoreLoc()
  }
})

test('micLock：通話取得麥克風會取消語音輸入，且通話中語音輸入不能搶麥克風', () => {
  resetMicLockForTest()
  let inputReleased = false
  assert.equal(acquireMic('input', () => { inputReleased = true }), true)
  assert.equal(useMicLock.getState().owner, 'input')

  assert.equal(acquireMic('call', () => {}), true)
  assert.equal(inputReleased, true)
  assert.equal(useMicLock.getState().owner, 'call')

  assert.equal(acquireMic('input', () => {}), false)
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

test('resume 接回：先送 resume 再送靜音狀態與心跳，舊的 in-flight state 不得把靜音翻回舊值', async () => {
  const restoreLoc = patchGlobal('location', { protocol: 'https:', host: 'agm.example' })
  const restoreWS = patchGlobal('WebSocket', FakeSocket)
  const sockets: FakeSocket[] = []
  const states: VoiceCallStateMsg[] = []
  let seq = 0
  const deps = {
    mintTicket: async () => `tk-${++seq}`,
    createSocket: (url: string) => {
      const s = new FakeSocket(url)
      sockets.push(s)
      return s as unknown as WebSocket
    },
    now: () => 1_000,
    foreground: () => true,
    heartbeatMs: 60_000,
  }
  const cbs = {
    onState: (m: VoiceCallStateMsg) => states.push(m),
    onNotice: () => {},
    onEnded: () => {},
    onDetached: () => {},
    onAudio: () => {},
  }

  try {
    const conn = connectVoiceCall('b1', cbs, deps, undefined, { callId: 'c1', confirm: false, muted: true })
    await new Promise((r) => setTimeout(r, 10))
    assert.equal(sockets.length, 1)
    sockets[0]!.emitOpen()
    assert.equal(sockets[0]!.sent[0], '{"type":"resume","call_id":"c1","heartbeat":true}')
    assert.equal(sockets[0]!.sent[1], '{"type":"mute","on":true}')
    assert.equal(sockets[0]!.sent[2], '{"type":"heartbeat"}')

    sockets[0]!.emitMessage(JSON.stringify({ type: 'state', call_id: 'c1', state: 'listening', muted: false, attention: false }))
    assert.equal(states[states.length - 1]!.muted, true, 'stale state must not revert muted to false')

    conn.setMuted(false)
    assert.equal(sockets[0]!.sent[3], '{"type":"mute","on":false}')
    sockets[0]!.emitMessage(JSON.stringify({ type: 'state', call_id: 'c1', state: 'listening', muted: true, attention: false }))
    assert.equal(states[states.length - 1]!.muted, false)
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

test('toBotVoiceCall 正規化，bot_status 的 voice_call 會更新 bot', async () => {
  const { toBotVoiceCall, mergeBotPatch } = await import('./normalize')
  assert.equal(toBotVoiceCall(null), null)
  assert.deepEqual(toBotVoiceCall({ ready: false, reason: 'audio_missing', mode: 'on' }), { ready: false, reason: 'audio_missing' })
  assert.deepEqual(toBotVoiceCall({ ready: true, reason: null }), { ready: true, reason: null })
  const patched = mergeBotPatch({ id: 'b1', voiceCall: { ready: true, reason: null } } as never, { voice_call: { ready: false, reason: 'audio_missing' } })
  assert.deepEqual(patched.voiceCall, { ready: false, reason: 'audio_missing' })
  assert.equal(mergeBotPatch({ id: 'b1', voiceCall: { ready: true, reason: null } } as never, { voice_call: null }).voiceCall, null)
})

test('connectVoiceCall：麥克風啟動期間先簽 ticket 開 socket，麥克風就緒才送帶時間的 start；等待中被伺服器關掉會重開，麥克風失敗永不送 start', async () => {
  const restoreLoc = patchGlobal('location', { protocol: 'https:', host: 'agm.example' })
  const restoreWS = patchGlobal('WebSocket', FakeSocket)
  const tick = () => new Promise((r) => setTimeout(r, 0))
  const make = (ready: Promise<number>) => {
    const sockets: FakeSocket[] = []
    const ended: VoiceCallEndedMsg[] = []
    let now = 100
    const conn = connectVoiceCall(
      'b1',
      { onState() {}, onNotice() {}, onEnded: (m) => ended.push(m), onDetached() {}, onAudio() {} },
      {
        mintTicket: async () => {
          now += 30
          return 'tk'
        },
        createSocket: (url) => {
          const s = new FakeSocket(url)
          sockets.push(s)
          return s as unknown as WebSocket
        },
        now: () => now,
              },
      ready,
    )
    return { sockets, ended, conn, advance: (ms: number) => (now += ms) }
  }
  try {
    let micReady!: (ms: number) => void
    const a = make(new Promise<number>((r) => (micReady = r)))
    await tick()
    assert.equal(a.sockets.length, 1)
    a.advance(20)
    a.sockets[0].emitOpen()
    await tick()
    assert.deepEqual(a.sockets[0].sent, [])
    a.sockets[0].emitMessage(JSON.stringify({ type: 'ended', reason: 'bad_message' }))
    a.sockets[0].emitClose()
    await tick()
    assert.deepEqual(a.ended, [])
    assert.equal(a.sockets.length, 1)
    micReady(900)
    await tick()
    assert.equal(a.sockets.length, 2)
    a.sockets[1].emitOpen()
    await tick()
    assert.equal(a.sockets[1].sent.length, 1)
    const start = JSON.parse(a.sockets[1].sent[0] as string)
    assert.equal(start.type, 'start')
    assert.equal(start.mic, 900)
    assert.equal(typeof start.ticket, 'number')
    assert.ok(start.socket >= start.ticket)
    a.conn.close()

    let micFail!: (e: Error) => void
    const failed = new Promise<number>((_, r) => (micFail = r))
    const b = make(failed)
    await tick()
    b.sockets[0].emitOpen()
    micFail(new Error('denied'))
    await tick()
    assert.deepEqual(b.sockets[0].sent, [])
    b.conn.close()
  } finally {
    restoreLoc()
    restoreWS()
  }
})

test('心跳：前景定時送，靜音也照送，背景不送，hold 後停止；第一則一定是 start', async () => {
  const restoreLoc = patchGlobal('location', { protocol: 'https:', host: 'agm.example' })
  const restoreWS = patchGlobal('WebSocket', FakeSocket)
  const sockets: FakeSocket[] = []
  let foreground = true
  let ended = 0
  const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms))
  try {
    const conn = connectVoiceCall(
      'b1',
      { onState() {}, onNotice() {}, onEnded: () => ended++, onDetached() {}, onAudio() {} },
      {
        mintTicket: async () => 'tk',
        createSocket: (url) => {
          const s = new FakeSocket(url)
          sockets.push(s)
          return s as unknown as WebSocket
        },
        now: () => 1_000,
        foreground: () => foreground,
        heartbeatMs: 20,
      },
    )
    await sleep(10)
    sockets[0]!.emitOpen()
    assert.equal(sockets[0]!.sent[0], '{"type":"start","heartbeat":true}')
    conn.setMuted(true)
    const beats = () => sockets[0]!.sent.filter((m) => m === '{"type":"heartbeat"}').length

    await sleep(130)
    assert.ok(beats() >= 4, `muted call keeps sending heartbeats, got ${beats()}`)

    foreground = false
    const hidden = beats()
    await sleep(100)
    assert.equal(beats(), hidden, 'no heartbeat while the page is in the background')

    foreground = true
    await sleep(60)
    assert.ok(beats() > hidden, 'heartbeats resume in the foreground')
    assert.equal(ended, 0)

    conn.hold()
    const held = beats()
    await sleep(80)
    assert.equal(beats(), held, 'heartbeats stop once the call is held')
  } finally {
    restoreLoc()
    restoreWS()
  }
})

test('hold：送 hold、關掉 socket、不送 hangup、不結束通話，之後不再送音訊', async () => {
  const restoreLoc = patchGlobal('location', { protocol: 'https:', host: 'agm.example' })
  const restoreWS = patchGlobal('WebSocket', FakeSocket)
  const sockets: FakeSocket[] = []
  const ended: string[] = []
  let detached = 0
  try {
    const conn = connectVoiceCall(
      'b1',
      { onState() {}, onNotice() {}, onEnded: (m) => ended.push(m.reason), onDetached: () => detached++, onAudio() {} },
      {
        mintTicket: async () => 'tk',
        createSocket: (url) => {
          const s = new FakeSocket(url)
          sockets.push(s)
          return s as unknown as WebSocket
        },
        now: () => 1_000,
        foreground: () => true,
        heartbeatMs: 60_000,
      },
    )
    await new Promise((r) => setTimeout(r, 10))
    sockets[0]!.emitOpen()
    sockets[0]!.emitMessage(JSON.stringify({ type: 'state', call_id: 'c1', state: 'listening', muted: false, attention: false }))
    conn.hold()
    assert.equal(sockets[0]!.sent.at(-1), '{"type":"hold"}')
    assert.equal(sockets[0]!.readyState, FakeSocket.CLOSED)
    assert.ok(!sockets[0]!.sent.includes('{"type":"hangup"}'))
    conn.sendAudio(new ArrayBuffer(VOICE_CALL_FRAME_BYTES))
    assert.equal(sockets[0]!.sent.filter((m) => m instanceof ArrayBuffer).length, 0)
    await new Promise((r) => setTimeout(r, 30))
    assert.deepEqual(ended, [])
    assert.equal(detached, 0)
    assert.equal(sockets.length, 1)
  } finally {
    restoreLoc()
    restoreWS()
  }
})

test('resume 帶 confirm 時送 confirm:true；恢復的 socket 第一則心跳前就送出 resume 與靜音', async () => {
  const restoreLoc = patchGlobal('location', { protocol: 'https:', host: 'agm.example' })
  const restoreWS = patchGlobal('WebSocket', FakeSocket)
  const sockets: FakeSocket[] = []
  try {
    connectVoiceCall(
      'b1',
      { onState() {}, onNotice() {}, onEnded() {}, onDetached() {}, onAudio() {} },
      {
        mintTicket: async () => 'tk',
        createSocket: (url) => {
          const s = new FakeSocket(url)
          sockets.push(s)
          return s as unknown as WebSocket
        },
        now: () => 1_000,
        foreground: () => true,
        heartbeatMs: 60_000,
      },
      undefined,
      { callId: 'c9', confirm: true, muted: false, unmute: true },
    )
    await new Promise((r) => setTimeout(r, 10))
    sockets[0]!.emitOpen()
    assert.deepEqual(sockets[0]!.sent.slice(0, 3), [
      '{"type":"resume","call_id":"c9","confirm":true,"heartbeat":true}',
      '{"type":"mute","on":false}',
      '{"type":"heartbeat"}',
    ])
  } finally {
    restoreLoc()
    restoreWS()
  }
})

test('保留狀態與結束保留中的通話走 call id 路由，404 回 gone', async () => {
  const original = rawTransport
  const calls: Array<{ method: string; path: string }> = []
  let reply: () => unknown = () => ({ call_id: 'c1', bot_id: 'b1', held: true, held_seconds: 90, remaining_seconds: 510, confirmation_required: true })
  installMockTransport({
    mock: true,
    request: async (method: string, path: string) => {
      calls.push({ method, path })
      return reply()
    },
  } as never)
  try {
    const st = await fetchVoiceCallHold('b1', 'c1')
    assert.deepEqual(st, { held: true, heldSeconds: 90, remainingSeconds: 510, confirmationRequired: true })
    assert.deepEqual(calls[0], { method: 'GET', path: '/bots/b1/voice/call/c1' })

    await hangupVoiceCallById('b1', 'c1')
    assert.deepEqual(calls[1], { method: 'POST', path: '/bots/b1/voice/call/c1/hangup' })

    reply = () => {
      throw new ApiError(404, { error: 'call_gone' }, 'call_gone')
    }
    assert.equal(await fetchVoiceCallHold('b1', 'c1'), 'gone')
  } finally {
    installMockTransport(original as never)
  }
})

test('健康的前景通話：每次心跳採樣時都有一則音訊在排隊、之間排空，長時間也不會被斷開', async () => {
  const restoreLoc = patchGlobal('location', { protocol: 'https:', host: 'agm.example' })
  const restoreWS = patchGlobal('WebSocket', FakeSocket)
  const sockets: FakeSocket[] = []
  let clock = 1_000
  let detached = 0
  const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms))
  try {
    connectVoiceCall(
      'b1',
      { onState() {}, onNotice() {}, onEnded() {}, onDetached: () => detached++, onAudio() {} },
      {
        mintTicket: async () => 'tk',
        createSocket: (url) => {
          const s = new FakeSocket(url)
          sockets.push(s)
          return s as unknown as WebSocket
        },
        now: () => clock,
        foreground: () => true,
        heartbeatMs: 20,
      },
    )
    await sleep(10)
    sockets[0]!.emitOpen()
    for (let i = 0; i < 12; i++) {
      clock += 1_000
      sockets[0]!.bufferedAmount = 960
      await sleep(5)
      sockets[0]!.bufferedAmount = 0
      await sleep(25)
    }
    assert.equal(detached, 0)
    assert.equal(sockets[0]!.readyState, FakeSocket.OPEN)
    assert.ok(sockets[0]!.sent.filter((m) => m === '{"type":"heartbeat"}').length >= 10)
  } finally {
    restoreLoc()
    restoreWS()
  }
})

test('heartbeat:true 放進 start 與 resume；關掉時兩者都不帶', async () => {
  const restoreLoc = patchGlobal('location', { protocol: 'https:', host: 'agm.example' })
  const restoreWS = patchGlobal('WebSocket', FakeSocket)
  const sockets: FakeSocket[] = []
  const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms))
  const deps = (heartbeat?: boolean) => ({
    mintTicket: async () => 'tk',
    createSocket: (url: string) => {
      const s = new FakeSocket(url)
      sockets.push(s)
      return s as unknown as WebSocket
    },
    now: () => 1_000,
    foreground: () => true,
    heartbeatMs: 10_000,
    heartbeat,
  })
  const cb = { onState() {}, onNotice() {}, onEnded() {}, onDetached() {}, onAudio() {} }
  try {
    connectVoiceCall('b1', cb, deps())
    await sleep(10)
    sockets[0]!.emitOpen()
    assert.equal(sockets[0]!.sent[0], '{"type":"start","heartbeat":true}')
    connectVoiceCall('b1', cb, deps(), undefined, { callId: 'c9', confirm: true, muted: false })
    await sleep(10)
    sockets[1]!.emitOpen()
    assert.equal(sockets[1]!.sent[0], '{"type":"resume","call_id":"c9","confirm":true,"heartbeat":true}')
    connectVoiceCall('b1', cb, deps(false))
    await sleep(10)
    sockets[2]!.emitOpen()
    assert.equal(sockets[2]!.sent[0], '{"type":"start"}')
  } finally {
    restoreLoc()
    restoreWS()
  }
})

test('isOpen 反映 socket 是否仍可送出；hangupVoiceCallById 404 回 gone，其他錯誤照拋', async () => {
  const restoreLoc = patchGlobal('location', { protocol: 'https:', host: 'agm.example' })
  const restoreWS = patchGlobal('WebSocket', FakeSocket)
  const sockets: FakeSocket[] = []
  try {
    const conn = connectVoiceCall(
      'b1',
      { onState() {}, onNotice() {}, onEnded() {}, onDetached() {}, onAudio() {} },
      {
        mintTicket: async () => 'tk',
        createSocket: (url) => {
          const s = new FakeSocket(url)
          sockets.push(s)
          return s as unknown as WebSocket
        },
        now: () => 1_000,
        foreground: () => true,
        heartbeatMs: 10_000,
      },
    )
    await new Promise((r) => setTimeout(r, 10))
    sockets[0]!.readyState = 0
    assert.equal(conn.isOpen?.(), false)
    sockets[0]!.readyState = FakeSocket.OPEN
    sockets[0]!.emitOpen()
    assert.equal(conn.isOpen?.(), true)
    sockets[0]!.emitClose()
    assert.equal(conn.isOpen?.(), false)
  } finally {
    restoreLoc()
    restoreWS()
  }

  const original = rawTransport
  let reply: () => unknown = () => {
    throw new ApiError(404, { error: 'call_gone' }, 'call_gone')
  }
  installMockTransport({
    mock: true,
    request: async () => reply(),
  } as never)
  try {
    assert.equal(await hangupVoiceCallById('b1', 'c1'), 'gone')
    reply = () => ({})
    assert.equal(await hangupVoiceCallById('b1', 'c1'), 'ok')
    reply = () => {
      throw new ApiError(500, {}, 'boom')
    }
    await assert.rejects(hangupVoiceCallById('b1', 'c1'))
  } finally {
    installMockTransport(original as never)
  }
})

test('狀態路由回報 muted 時帶上；沒有 muted 欄位時不猜', async () => {
  const original = rawTransport
  let reply: unknown = { held: true, held_seconds: 1, remaining_seconds: 599, confirmation_required: false, muted: true }
  installMockTransport({ mock: true, request: async () => reply } as never)
  try {
    assert.equal((await fetchVoiceCallHold('b1', 'c1') as { muted?: boolean }).muted, true)
    reply = { held: true, held_seconds: 1, remaining_seconds: 599, confirmation_required: false, muted: false }
    assert.equal((await fetchVoiceCallHold('b1', 'c1') as { muted?: boolean }).muted, false)
    reply = { held: true, held_seconds: 1, remaining_seconds: 599, confirmation_required: false }
    assert.equal('muted' in ((await fetchVoiceCallHold('b1', 'c1')) as object), false)
  } finally {
    installMockTransport(original as never)
  }
})

test('音訊上下文恢復有時限：一直卡住的 resume 不會讓「點一下恢復通話」出不來', async () => {
  const stuck = { state: 'suspended', resume: () => new Promise<void>(() => {}) }
  const started = Date.now()
  assert.equal(await waitForRunningContext(stuck, 20), false)
  assert.ok(Date.now() - started < 1_000)

  const ok = { state: 'suspended', resume: async () => {
    ok.state = 'running'
  } }
  assert.equal(await waitForRunningContext(ok, 1_000), true)

  const rejected = { state: 'suspended', resume: async () => Promise.reject(new Error('gesture')) }
  assert.equal(await waitForRunningContext(rejected, 1_000), false)
})

test('daemon 的 hold 事件（held:true 含 held_at 與 deadline）不改變頁面狀態', async () => {
  const restoreLoc = patchGlobal('location', { protocol: 'https:', host: 'agm.example' })
  const restoreWS = patchGlobal('WebSocket', FakeSocket)
  const sockets: FakeSocket[] = []
  const seen: string[] = []
  try {
    connectVoiceCall(
      'b1',
      {
        onState: () => seen.push('state'),
        onNotice: () => seen.push('notice'),
        onEnded: () => seen.push('ended'),
        onDetached: () => seen.push('detached'),
        onAudio: () => seen.push('audio'),
      },
      {
        mintTicket: async () => 'tk',
        createSocket: (url) => {
          const s = new FakeSocket(url)
          sockets.push(s)
          return s as unknown as WebSocket
        },
        now: () => 1_000,
        foreground: () => true,
        heartbeatMs: 10_000,
      },
      undefined,
      { callId: 'c1', confirm: false, muted: false },
    )
    await new Promise((r) => setTimeout(r, 10))
    sockets[0]!.emitOpen()
    sockets[0]!.emitMessage(JSON.stringify({ type: 'hold', call_id: 'c1', held: true, held_at: '2026-12-29T10:00:00.000Z', deadline: '2026-12-29T10:10:00.000Z' }))
    sockets[0]!.emitMessage(JSON.stringify({ type: 'hold', call_id: 'c1', held: false }))
    assert.deepEqual(seen, [])
  } finally {
    restoreLoc()
    restoreWS()
  }
})

test('played_ms goes once on a heartbeat of the started call, and never on a resumed one', async () => {
  const restoreLoc = patchGlobal('location', { protocol: 'https:', host: 'agm.example' })
  const restoreWS = patchGlobal('WebSocket', FakeSocket)
  const sockets: FakeSocket[] = []
  let front = true
  const deps = {
    mintTicket: async () => 'tk',
    createSocket: (url: string) => {
      const s = new FakeSocket(url)
      sockets.push(s)
      return s as unknown as WebSocket
    },
    now: () => 1_000,
    foreground: () => front,
    heartbeatMs: 60_000,
  }
  const cbs = { onState: () => {}, onNotice: () => {}, onEnded: () => {}, onDetached: () => {}, onAudio: () => {} }
  const played = (i: number) => sockets[i]!.sent.filter((m) => typeof m === 'string' && m.includes('played_ms'))
  try {
    const conn = connectVoiceCall('b1', cbs, deps)
    await new Promise((r) => setTimeout(r, 10))
    sockets[0]!.emitOpen()
    front = false
    conn.played!(2000)
    front = true
    conn.played!(2.5)
    conn.played!(600_001)
    conn.played!(2100)
    conn.played!(2200)
    assert.deepEqual(played(0), ['{"type":"heartbeat","played_ms":2100}'])
    conn.close()
    const resumed = connectVoiceCall('b1', cbs, deps, undefined, { callId: 'c1', confirm: false, muted: false })
    await new Promise((r) => setTimeout(r, 10))
    sockets[1]!.emitOpen()
    resumed.played!(2100)
    assert.deepEqual(played(1), [])
    resumed.close()
  } finally {
    restoreLoc()
    restoreWS()
  }
})

test('the player says when a buffer is heard, output delay included, and when it was dropped', async () => {
  const { createCallPlayer, VOICE_CALL_START_BUFFER_SECS } = await import('../lib/voiceCallAudio')
  const fake = (state: string, outputLatency?: number) => createCallPlayer({
    state,
    outputLatency,
    currentTime: 0,
    createBuffer: (_ch: number, len: number, sr: number) => ({ duration: len / sr, copyToChannel: () => {} }),
    createBufferSource: () => ({ connect: () => {}, start: () => {}, stop: () => {} }),
    destination: {},
  } as unknown as AudioContext)
  const frame = new ArrayBuffer(VOICE_CALL_FRAME_BYTES)
  const lead = VOICE_CALL_START_BUFFER_SECS * 1000
  assert.equal(Math.round((fake('running').play(frame) as { inMs: number }).inMs), lead)
  assert.equal(Math.round((fake('running', 0.04).play(frame) as { inMs: number }).inMs), lead + 40)
  assert.equal(fake('suspended').play(frame), undefined)
  const player = fake('running')
  const first = player.play(frame) as { dropped: () => boolean }
  assert.equal(first.dropped(), false)
  for (let i = 0; i < 30; i++) player.play(frame)
  assert.equal(first.dropped(), true)
  const ctx = { state: 'running', currentTime: 0, createBuffer: (_c: number, len: number, sr: number) => ({ duration: len / sr, copyToChannel: () => {} }), createBufferSource: () => ({ connect: () => {}, start: () => {}, stop: () => {} }), destination: {} }
  const scheduled = createCallPlayer(ctx as unknown as AudioContext).play(frame) as { started: () => boolean }
  assert.equal(scheduled.started(), false)
  ctx.currentTime = VOICE_CALL_START_BUFFER_SECS
  assert.equal(scheduled.started(), true)
  ctx.state = 'suspended'
  assert.equal(scheduled.started(), false)
})
