import { afterEach, test } from 'node:test'
import assert from 'node:assert/strict'
import { HttpTransport } from './transport'

class FakeWS {
  sent: string[] = []
  send(data: string) {
    this.sent.push(data)
  }
  static OPEN = 1
  static CONNECTING = 0
  static instances: FakeWS[] = []
  readyState = 0
  onopen: (() => void) | null = null
  onmessage: ((ev: { data: string }) => void) | null = null
  onerror: (() => void) | null = null
  onclose: (() => void) | null = null
  url: string
  constructor(url: string) {
    this.url = url
    FakeWS.instances.push(this)
  }
  get ticket() {
    return new URL(this.url).searchParams.get('ticket')
  }
  open() {
    this.readyState = FakeWS.OPEN
    this.onopen?.()
  }
  reject() {
    this.readyState = 3
    this.onclose?.()
  }
  drop() {
    this.readyState = 3
    this.onclose?.()
  }
  close() {
    this.readyState = 3
  }
}

const realSetTimeoutG = globalThis.setTimeout
const realClearTimeoutG = globalThis.clearTimeout
const realFetchG = globalThis.fetch
const BROWSER_GLOBALS = ['WebSocket', 'location', 'window', 'document'] as const
const realBrowserG = Object.fromEntries(BROWSER_GLOBALS.map((k) => [k, Object.getOwnPropertyDescriptor(globalThis, k)]))
afterEach(() => {
  globalThis.setTimeout = realSetTimeoutG
  globalThis.clearTimeout = realClearTimeoutG
  globalThis.fetch = realFetchG
  for (const k of BROWSER_GLOBALS) {
    const d = realBrowserG[k]
    if (d) Object.defineProperty(globalThis, k, d)
    else delete (globalThis as Record<string, unknown>)[k]
  }
})

function rig(token: string, sessionToken = 'new') {
  FakeWS.instances = []
  const timers: { fn: () => void; ms: number; live: boolean }[] = []
  const realSetTimeout = globalThis.setTimeout
  const realClearTimeout = globalThis.clearTimeout
  const g = globalThis as unknown as Record<string, unknown>
  g.setTimeout = ((fn: () => void, ms: number) => {
    const t = { fn, ms, live: true }
    timers.push(t)
    return t
  }) as unknown as typeof setTimeout
  g.clearTimeout = ((t: { live: boolean }) => {
    if (t) t.live = false
  }) as unknown as typeof clearTimeout
  g.WebSocket = FakeWS
  g.location = { protocol: 'http:', host: '127.0.0.1:7788' }
  g.window = { addEventListener: () => {}, removeEventListener: () => {} }
  g.document = { visibilityState: 'visible', addEventListener: () => {}, removeEventListener: () => {} }
  const fetched: string[] = []
  g.fetch = (async (input: string, init?: { headers?: Record<string, string> }) => {
    fetched.push(String(input))
    if (String(input) === '/api/ws-tickets') {
      const tok = init?.headers?.['X-AM-Token']
      if (tok !== sessionToken) {
        return new Response('{"error":"unauthorized"}', { status: 401, headers: { 'content-type': 'application/json' } })
      }
      return new Response(JSON.stringify({ ticket: `t-${tok}` }), { status: 200, headers: { 'content-type': 'application/json' } })
    }
    return new Response(JSON.stringify({ token: sessionToken }), { status: 200, headers: { 'content-type': 'application/json' } })
  }) as unknown as typeof fetch
  let clock = 1_000_000
  const statuses: string[] = []
  const senders: (((message: unknown) => void) | null)[] = []
  const t = new HttpTransport()
  ;(t as unknown as { token: string }).token = token
  const stop = t.openSocket(
    { since: () => 0, onStatus: (s) => statuses.push(s), onFrame: () => {}, onSender: (s) => senders.push(s) },
    { now: () => clock, every: () => () => {} },
  )
  return {
    ready: async () => {
      for (let i = 0; i < 200 && FakeWS.instances.length === 0; i++) await new Promise((r) => realSetTimeoutG(r, 2))
    },
    stop: () => {
      stop()
      g.setTimeout = realSetTimeout
      g.clearTimeout = realClearTimeout
    },
    statuses,
    senders,
    fetched,
    advance: (ms: number) => { clock += ms },
    last: () => FakeWS.instances[FakeWS.instances.length - 1],
    pendingDelay: () => [...timers].reverse().find((x) => x.live)?.ms ?? null,
    fireTimer: async () => {
      const t = [...timers].reverse().find((x) => x.live)
      if (!t) throw new Error('沒有排著的重連 timer')
      t.live = false
      t.fn()
      await new Promise((r) => realSetTimeout(r, 0))
    },
  }
}

test('token 換了：mint 票時拿舊 token 被拒要自己重拿，哪一條連線都不該帶舊票重試到天荒地老', async () => {
  const r = rig('old')
  await r.ready()
  assert.equal(r.last().ticket, 't-new', `預存的舊 token 在 mint 時就該被換掉（拿過：${r.fetched.join(',')}）`)
  assert.ok(r.fetched.includes('/api/session'))
  r.last().open()
  r.stop()
})

test('連上才給送訊息的函式，斷線收回，舊的不會送到新連線', async () => {
  const r = rig('tok', 'tok')
  await r.ready()
  assert.equal(r.senders.length, 0)
  const first = r.last()
  first.open()
  r.senders[0]!({ a: 1 })
  assert.deepEqual(first.sent, ['{"a":1}'])
  first.drop()
  assert.equal(r.senders.at(-1), null)
  r.senders[0]!({ a: 2 })
  assert.equal(first.sent.length, 1)
  r.stop()
})

test('第一次握手失敗就去打 /api/session 太急（daemon 只是還沒起來）：兩次以上才重拿，而且 single-flight', async () => {
  const r = rig('tok', 'tok')
  await r.ready()
  const sessions = () => r.fetched.filter((u) => u === '/api/session').length
  r.last().reject()
  await r.fireTimer()
  assert.equal(sessions(), 0, '才失敗一次，不重拿')
  r.last().reject()
  await r.fireTimer()
  r.last().reject()
  await r.fireTimer()
  assert.ok(sessions() >= 1)
  assert.ok(sessions() <= 2, `重拿不能每次重連都打一輪：${sessions()}`)
  r.stop()
})

test('開成功又馬上被關（不到穩定時間）：退避繼續往上，不能每次歸零', async () => {
  const r = rig('tok', 'tok')
  await r.ready()
  const delays: number[] = []
  for (let i = 0; i < 5; i++) {
    r.last().open()
    r.advance(1_000)
    r.last().drop()
    delays.push(r.pendingDelay() ?? -1)
    await r.fireTimer()
  }
  assert.ok(delays[4] >= delays[0] * 4, `退避要長大：${delays.join(',')}`)
  r.stop()
})

test('開著夠久（穩定）才歸零：長時間連線後的下一次斷線從頭退避', async () => {
  const r = rig('tok', 'tok')
  await r.ready()
  for (let i = 0; i < 4; i++) {
    r.last().reject()
    await r.fireTimer()
  }
  r.last().open()
  r.advance(60_000)
  r.last().drop()
  assert.ok((r.pendingDelay() ?? 9999) <= 400, `穩定連線後斷線，第一次重連該很快：${r.pendingDelay()}`)
  r.stop()
})

test('一群分頁同時重連：同一輪退避的延遲要攤得夠開（不是全部落在同一個 150ms 內）', async () => {
  const realRandom = Math.random
  try {
    const at = async (rand: number) => {
      Math.random = () => rand
      const r = rig('tok', 'tok')
      await r.ready()
      for (let i = 0; i < 6; i++) {
        r.last().reject()
        if (i < 5) await r.fireTimer()
      }
      const d = r.pendingDelay() ?? 0
      r.stop()
      return d
    }
    const lo = await at(0)
    const hi = await at(0.999)
    assert.ok(hi - lo >= 1000, `封頂那一輪的延遲範圍只有 ${lo}–${hi}`)
    assert.ok(hi <= 3_200, `封頂 3 秒左右（${hi}）：daemon 回來得快，畫面不能卡太久`)
  } finally {
    Math.random = realRandom
  }
})
