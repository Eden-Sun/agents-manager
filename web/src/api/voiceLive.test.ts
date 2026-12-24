import { afterEach, test } from 'node:test'
import assert from 'node:assert/strict'
import { startLiveVoice, liveVoiceUrl } from './voiceLive'

class FakeWS {
  static OPEN = 1
  static CONNECTING = 0
  static CLOSED = 3
  static instances: FakeWS[] = []
  readyState = 0
  onopen: (() => void) | null = null
  onmessage: ((ev: { data: string }) => void) | null = null
  onerror: (() => void) | null = null
  onclose: (() => void) | null = null
  closed = false
  url: string
  sent: unknown[] = []
  constructor(url: string) {
    this.url = url
    FakeWS.instances.push(this)
  }
  open() {
    this.readyState = FakeWS.OPEN
    this.onopen?.()
  }
  push(frame: unknown) {
    this.onmessage?.({ data: typeof frame === 'string' ? frame : JSON.stringify(frame) })
  }
  send(data: unknown) {
    this.sent.push(data)
  }
  close() {
    this.closed = true
    this.readyState = FakeWS.CLOSED
    this.onclose?.()
  }
}

const BROWSER_GLOBALS = ['WebSocket', 'location', 'fetch'] as const
const realBrowserG = Object.fromEntries(BROWSER_GLOBALS.map((k) => [k, Object.getOwnPropertyDescriptor(globalThis, k)]))
afterEach(() => {
  for (const k of BROWSER_GLOBALS) {
    const d = realBrowserG[k]
    if (d) Object.defineProperty(globalThis, k, d)
    else delete (globalThis as Record<string, unknown>)[k]
  }
})

function rig() {
  FakeWS.instances = []
  Object.defineProperty(globalThis, 'WebSocket', { value: FakeWS, configurable: true })
  Object.defineProperty(globalThis, 'location', { value: { protocol: 'http:', host: 'localhost:7788' }, configurable: true })
  Object.defineProperty(globalThis, 'fetch', {
    value: async (input: string, init?: { headers?: Record<string, string> }) => {
      if (String(input) !== '/api/ws-tickets' || init?.headers?.['X-AM-Token'] !== 'tok') {
        return new Response('{"error":"unauthorized"}', { status: 401, headers: { 'content-type': 'application/json' } })
      }
      return new Response(JSON.stringify({ ticket: 'vtok' }), { status: 200, headers: { 'content-type': 'application/json' } })
    },
    configurable: true,
  })
}

const tick = () => new Promise((resolve) => setTimeout(resolve, 0))

test('liveVoiceUrl targets the voice live endpoint with the ticket', () => {
  rig()
  assert.equal(liveVoiceUrl('bot/1', 't k'), 'ws://localhost:7788/api/bots/bot%2F1/voice/live?ticket=t%20k')
})

test('queues chunks until open, then sends start, chunks and end', async () => {
  rig()
  const live = startLiveVoice('bot1', 'audio/webm;codecs=opus', async () => 'tok')
  assert.ok(live)
  const first = new Blob(['aa'])
  live.send(first)
  const finishing = live.finish('req-1', 1200)
  await tick()
  const ws = FakeWS.instances[0]
  assert.ok(ws)
  assert.match(ws.url, /ticket=vtok$/)
  ws.open()
  assert.equal(ws.sent.length, 3)
  assert.deepEqual(JSON.parse(ws.sent[0] as string), { type: 'start', mime: 'audio/webm;codecs=opus' })
  assert.equal(ws.sent[1], first)
  assert.deepEqual(JSON.parse(ws.sent[2] as string), { type: 'end', request_id: 'req-1', duration_ms: 1200 })
  ws.push({ text: '即時結果', model: 'gemini-4-hydrogen' })
  assert.deepEqual(await finishing, { transcript: { text: '即時結果', model: 'gemini-4-hydrogen' } })
  assert.equal(live.finish('req-1'), finishing)
})

test('server error and socket close resolve a fallback reason for batch fallback', async () => {
  rig()
  const live = startLiveVoice('bot1', 'audio/webm', async () => 'tok')
  assert.ok(live)
  const finishing = live.finish('req-2')
  await tick()
  const ws = FakeWS.instances[0]
  ws.open()
  ws.push({ error: 'live_failed', reason: 'voice live unavailable' })
  assert.deepEqual(await finishing, { transcript: null, fallbackReason: 'voice live unavailable' })

  rig()
  const live2 = startLiveVoice('bot1', 'audio/webm', async () => 'tok')
  assert.ok(live2)
  const finishing2 = live2.finish('req-3')
  await tick()
  FakeWS.instances[0].open()
  FakeWS.instances[0].close()
  assert.deepEqual(await finishing2, { transcript: null, fallbackReason: 'ws_closed' })
})

test('cancel closes the socket and settles with a fallback reason', async () => {
  rig()
  const live = startLiveVoice('bot1', 'audio/webm', async () => 'tok')
  assert.ok(live)
  const finishing = live.finish('req-4')
  await tick()
  const ws = FakeWS.instances[0]
  ws.open()
  live.cancel()
  assert.equal(ws.closed, true)
  assert.deepEqual(await finishing, { transcript: null, fallbackReason: 'cancelled' })
})

test('batch transcript carrying live_error surfaces it as fallbackReason', async () => {
  rig()
  const live = startLiveVoice('bot1', 'audio/pcm;rate=16000', async () => 'tok')
  assert.ok(live)
  const finishing = live.finish('req-5')
  await tick()
  const ws = FakeWS.instances[0]
  ws.open()
  ws.push({ text: '批次結果', model: 'gemini-4-hydrogen', live_error: 'voice live unavailable' })
  assert.deepEqual(await finishing, {
    transcript: { text: '批次結果', model: 'gemini-4-hydrogen', fallbackReason: 'voice live unavailable' },
    fallbackReason: 'voice live unavailable',
  })
})

test('token failure settles with token_error even when finish comes later', async () => {
  rig()
  const live = startLiveVoice('bot1', 'audio/webm', async () => {
    throw new Error('no token')
  })
  assert.ok(live)
  await tick()
  assert.deepEqual(await live.finish('req-6'), { transcript: null, fallbackReason: 'token_error' })
})
