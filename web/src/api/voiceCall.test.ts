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

    sockets[0]!.emitMessage(JSON.stringify({ type: 'notice', code: 'ending_soon', seconds: 60 }))
    assert.equal(notices.length, 1)
    assert.equal(notices[0]!.seconds, 60)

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
