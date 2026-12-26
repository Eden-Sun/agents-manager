import { afterEach, test } from 'node:test'
import assert from 'node:assert/strict'
import { HttpTransport } from './transport'

class FakeWS {
  static OPEN = 1
  static CONNECTING = 0
  static instances: FakeWS[] = []
  readyState = 0
  onopen: (() => void) | null = null
  onmessage: ((ev: { data: string }) => void) | null = null
  onerror: (() => void) | null = null
  onclose: (() => void) | null = null
  closed = false
  url: string
  constructor(url: string) {
    this.url = url
    FakeWS.instances.push(this)
  }
  open() {
    this.readyState = FakeWS.OPEN
    this.onopen?.()
  }
  push(frame: unknown) {
    this.onmessage?.({ data: JSON.stringify(frame) })
  }
  close() {
    this.closed = true
    this.readyState = 3
  }
}

const BROWSER_GLOBALS = ['WebSocket', 'location', 'window', 'document', 'fetch'] as const
const realBrowserG = Object.fromEntries(BROWSER_GLOBALS.map((k) => [k, Object.getOwnPropertyDescriptor(globalThis, k)]))
afterEach(() => {
  for (const k of BROWSER_GLOBALS) {
    const d = realBrowserG[k]
    if (d) Object.defineProperty(globalThis, k, d)
    else delete (globalThis as Record<string, unknown>)[k]
  }
})

async function untilInstances(n: number) {
  for (let i = 0; i < 200 && FakeWS.instances.length < n; i++) await new Promise((r) => setTimeout(r, 2))
}

function rig() {
  FakeWS.instances = []
  const listeners: Record<string, (() => void)[]> = {}
  const g = globalThis as unknown as Record<string, unknown>
  g.WebSocket = FakeWS
  g.location = { protocol: 'http:', host: '127.0.0.1:7788' }
  g.window = {
    addEventListener: (t: string, fn: () => void) => (listeners[t] ??= []).push(fn),
    removeEventListener: () => {},
  }
  g.document = {
    visibilityState: 'visible',
    addEventListener: (t: string, fn: () => void) => (listeners[`doc:${t}`] ??= []).push(fn),
    removeEventListener: () => {},
  }
  const json = { 'content-type': 'application/json' }
  g.fetch = (async (input: string, init?: { headers?: Record<string, string> }) => {
    if (String(input) === '/api/ws-tickets') {
      if (init?.headers?.['X-AM-Token'] !== 'tok') return new Response('{"error":"unauthorized"}', { status: 401, headers: json })
      return new Response(JSON.stringify({ ticket: 't-tok' }), { status: 200, headers: json })
    }
    return new Response(JSON.stringify({ token: 'tok' }), { status: 200, headers: json })
  }) as unknown as typeof fetch
  let clock = 1_000_000
  let tick: (() => void) | null = null
  const statuses: string[] = []
  const frames: string[] = []
  const t = new HttpTransport()
  ;(t as unknown as { token: string }).token = 'tok'
  const stop = t.openSocket(
    { since: () => 0, onStatus: (s) => statuses.push(s), onFrame: (f) => frames.push(f.type) },
    { now: () => clock, every: (fn) => { tick = fn; return () => { tick = null } } },
  )
  return {
    stop,
    statuses,
    frames,
    advance: (ms: number) => { clock += ms },
    watchdog: () => tick?.(),
    resume: () => listeners['focus']?.forEach((fn) => fn()),
    fire: (type: string) => listeners[type]?.forEach((fn) => fn()),
    fireDoc: (type: string) => listeners[`doc:${type}`]?.forEach((fn) => fn()),
    last: () => FakeWS.instances[FakeWS.instances.length - 1],
  }
}

test('心跳 ping 幀算存活證據但不丟給 store；一直有幀就不重連', async () => {
  const r = rig()
  await untilInstances(1)
  r.last().open()
  for (let i = 0; i < 6; i++) {
    r.advance(20_000)
    r.last().push({ type: 'ping' })
    r.watchdog()
  }
  assert.equal(FakeWS.instances.length, 1, '120 秒內每 20 秒一個 ping：連線健康，不能重連')
  assert.deepEqual(r.frames, [], 'ping 不是事件，不進 store 的 handleFrame')
  r.last().push({ type: 'bot_changed', seq: 3 })
  assert.deepEqual(r.frames, ['bot_changed'])
  r.stop()
})

test('開著的 socket 靜默超過 60 秒：判定半開，關掉舊的、走既有重連（since 由 open handler 補洞）', async () => {
  const r = rig()
  await untilInstances(1)
  r.last().open()
  r.last().push({ type: 'ping' })
  const first = r.last()
  r.advance(30_000)
  r.watchdog()
  assert.equal(FakeWS.instances.length, 1, '30 秒還在容許內')
  r.advance(31_000)
  r.watchdog()
  assert.equal(first.closed, true, '舊 socket 要關掉')
  await untilInstances(2)
  assert.equal(FakeWS.instances.length, 2, '馬上開新的')
  assert.equal(r.statuses.at(-1), 'connecting')
  first.onclose?.()
  assert.equal(FakeWS.instances.length, 2)
  r.stop()
})

test('切回前景：readyState 雖是 OPEN，但靜默超過心跳間隔就重連；剛有幀就不動', async () => {
  const r = rig()
  await untilInstances(1)
  r.last().open()
  r.last().push({ type: 'ping' })
  r.advance(10_000)
  r.fireDoc('visibilitychange')
  r.fire('focus')
  r.fire('online')
  assert.equal(FakeWS.instances.length, 1, '10 秒內有活動，不必重連')
  r.advance(30_000)
  r.fireDoc('visibilitychange')
  await untilInstances(2)
  assert.equal(FakeWS.instances.length, 2, '切回前景要重連，不能只看 readyState')
  r.stop()
})

test('分頁在背景時不用開心跳檢查去重連（回前景那一刻才判斷）', async () => {
  const r = rig()
  await untilInstances(1)
  r.last().open()
  r.last().push({ type: 'ping' })
  ;(globalThis as unknown as { document: { visibilityState: string } }).document.visibilityState = 'hidden'
  r.advance(120_000)
  r.watchdog()
  assert.equal(FakeWS.instances.length, 1, '背景分頁的 timer 被節流、frame 也可能被凍住，靜默不代表斷線')
  ;(globalThis as unknown as { document: { visibilityState: string } }).document.visibilityState = 'visible'
  r.fireDoc('visibilitychange')
  await untilInstances(2)
  assert.equal(FakeWS.instances.length, 2)
  r.stop()
})

test('舊 daemon 不送 ping：安靜的前景分頁不能每分鐘重連（每次重連都整份重抓 state／對話）', async () => {
  const r = rig()
  await untilInstances(1)
  r.last().open()
  for (let i = 0; i < 10; i++) {
    r.advance(30_000)
    r.watchdog()
  }
  assert.equal(FakeWS.instances.length, 1, '5 分鐘沒有任何幀：舊 daemon 本來就不送心跳，靜默不是斷線的證據')
  r.advance(60_000)
  r.fireDoc('visibilitychange')
  r.fire('focus')
  assert.equal(FakeWS.instances.length, 1, '切回前景也一樣：沒見過 ping 就不拿靜默當證據')
  r.stop()
})

test('見過 ping 之後才信靜默：重連後的新連線（還沒收到第一個 ping）照樣有死線偵測', async () => {
  const r = rig()
  await untilInstances(1)
  r.last().open()
  r.last().push({ type: 'ping' })
  r.advance(61_000)
  r.watchdog()
  await untilInstances(2)
  assert.equal(FakeWS.instances.length, 2, '見過 ping 的 daemon 靜默 61 秒＝半開')
  r.last().open()
  r.advance(61_000)
  r.watchdog()
  await untilInstances(3)
  assert.equal(FakeWS.instances.length, 3, '這個 daemon 會送 ping（同一個分頁已經見過），新連線也不能靜默 60 秒')
  r.stop()
})

test('握手卡在 CONNECTING 超過逾時：看門狗丟掉重連', async () => {
  const r = rig()
  await untilInstances(1)
  const first = r.last()
  r.advance(5_000)
  r.watchdog()
  assert.equal(FakeWS.instances.length, 1, '未滿 8 秒不重連')
  r.advance(4_000)
  r.watchdog()
  await untilInstances(2)
  assert.equal(FakeWS.instances.length, 2, '超過 8 秒丟掉重連')
  assert.equal(first.closed, true, '舊 socket 關閉')
  assert.notEqual(r.last(), first)
  r.stop()
})

test('握手卡在 CONNECTING 超過逾時：回前景立即丟掉重連', async () => {
  const r = rig()
  await untilInstances(1)
  const first = r.last()
  r.advance(8_100)
  r.resume()
  await untilInstances(2)
  assert.equal(FakeWS.instances.length, 2, '回前景立即重連')
  assert.equal(first.closed, true)
  r.stop()
})

test('剛發起未滿 8 秒的 CONNECTING 不被丟掉', async () => {
  const r = rig()
  await untilInstances(1)
  r.advance(7_900)
  r.watchdog()
  r.resume()
  assert.equal(FakeWS.instances.length, 1, '未滿 8 秒放過')
  r.stop()
})

test('ws ticket 請求逾時時透過 AbortController 中止底層 POST，不殘留懸掛連線', async () => {
  FakeWS.instances = []
  const listeners: Record<string, (() => void)[]> = {}
  const g = globalThis as unknown as Record<string, unknown>
  g.WebSocket = FakeWS
  g.location = { protocol: 'http:', host: '127.0.0.1:7788' }
  g.window = {
    addEventListener: (t: string, fn: () => void) => (listeners[t] ??= []).push(fn),
    removeEventListener: () => {},
  }
  g.document = {
    visibilityState: 'visible',
    addEventListener: (t: string, fn: () => void) => (listeners[`doc:${t}`] ??= []).push(fn),
    removeEventListener: () => {},
  }
  let nextId = 1
  const pendingTimers = new Map<number, { fn: () => void; ms: number }>()
  const timers = {
    setTimeout: (fn: () => void, ms: number) => {
      const id = nextId++
      pendingTimers.set(id, { fn, ms })
      return id
    },
    clearTimeout: (id: unknown) => void pendingTimers.delete(id as number),
  }
  const signals: (AbortSignal | undefined)[] = []
  g.fetch = ((input: string, init?: RequestInit) => {
    if (String(input) === '/api/ws-tickets') {
      signals.push(init?.signal ?? undefined)
      return new Promise<Response>((_resolve, reject) => {
        init?.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
      })
    }
    return Promise.resolve(new Response(JSON.stringify({ token: 'tok' }), { status: 200, headers: { 'content-type': 'application/json' } }))
  }) as unknown as typeof fetch

  const statuses: string[] = []
  const t = new HttpTransport({ timers })
  ;(t as unknown as { token: string }).token = 'tok'
  const stop = t.openSocket(
    { since: () => 0, onStatus: (s) => statuses.push(s), onFrame: () => {} },
    { now: () => 1_000_000, every: () => () => {} },
  )

  assert.equal(signals.length, 1)
  assert.ok(signals[0], 'POST /api/ws-tickets must receive an AbortSignal')
  assert.equal(signals[0].aborted, false)
  assert.equal(pendingTimers.size, 1)

  for (const [id, entry] of [...pendingTimers]) {
    pendingTimers.delete(id)
    entry.fn()
  }
  await new Promise((r) => setTimeout(r, 0))

  assert.equal(signals[0].aborted, true)
  assert.equal(pendingTimers.size, 0)
  assert.equal(FakeWS.instances.length, 0)
  assert.equal(statuses.at(-1), 'closed')
  stop()
})

test('ws ticket 請求進行中觸發 focus 或 online 時不重發第二個 ticket 請求', async () => {
  FakeWS.instances = []
  const listeners: Record<string, (() => void)[]> = {}
  const g = globalThis as unknown as Record<string, unknown>
  g.WebSocket = FakeWS
  g.location = { protocol: 'http:', host: '127.0.0.1:7788' }
  g.window = {
    addEventListener: (t: string, fn: () => void) => (listeners[t] ??= []).push(fn),
    removeEventListener: () => {},
  }
  g.document = {
    visibilityState: 'visible',
    addEventListener: (t: string, fn: () => void) => (listeners[`doc:${t}`] ??= []).push(fn),
    removeEventListener: () => {},
  }
  let ticketCalls = 0
  let resolveTicket!: (res: Response) => void
  g.fetch = ((input: string) => {
    if (String(input) === '/api/ws-tickets') {
      ticketCalls += 1
      return new Promise<Response>((resolve) => {
        resolveTicket = resolve
      })
    }
    return Promise.resolve(new Response(JSON.stringify({ token: 'tok' }), { status: 200, headers: { 'content-type': 'application/json' } }))
  }) as unknown as typeof fetch

  const t = new HttpTransport()
  ;(t as unknown as { token: string }).token = 'tok'
  const stop = t.openSocket(
    { since: () => 0, onStatus: () => {}, onFrame: () => {} },
    { now: () => 1_000_000, every: () => () => {} },
  )

  assert.equal(ticketCalls, 1)
  listeners['focus']?.forEach((fn) => fn())
  listeners['online']?.forEach((fn) => fn())
  listeners['doc:visibilitychange']?.forEach((fn) => fn())
  assert.equal(ticketCalls, 1)
  assert.equal(FakeWS.instances.length, 0)

  resolveTicket(new Response(JSON.stringify({ ticket: 't-once' }), { status: 200, headers: { 'content-type': 'application/json' } }))
  await untilInstances(1)
  assert.equal(ticketCalls, 1)
  assert.equal(FakeWS.instances.length, 1)
  assert.ok(FakeWS.instances[0].url.includes('ticket=t-once'))
  stop()
})

test('ws ticket 請求掛住且休眠超過逾時（timer 未觸發）：focus 立即中止舊請求並改發新請求，遲到的舊回應不開 socket', async () => {
  FakeWS.instances = []
  const listeners: Record<string, (() => void)[]> = {}
  const g = globalThis as unknown as Record<string, unknown>
  g.WebSocket = FakeWS
  g.location = { protocol: 'http:', host: '127.0.0.1:7788' }
  g.window = {
    addEventListener: (t: string, fn: () => void) => (listeners[t] ??= []).push(fn),
    removeEventListener: () => {},
  }
  g.document = {
    visibilityState: 'visible',
    addEventListener: (t: string, fn: () => void) => (listeners[`doc:${t}`] ??= []).push(fn),
    removeEventListener: () => {},
  }
  const signals: (AbortSignal | undefined)[] = []
  const resolvers: ((res: Response) => void)[] = []
  g.fetch = ((input: string, init?: RequestInit) => {
    if (String(input) === '/api/ws-tickets') {
      signals.push(init?.signal ?? undefined)
      return new Promise<Response>((resolve) => {
        resolvers.push(resolve)
      })
    }
    return Promise.resolve(new Response(JSON.stringify({ token: 'tok' }), { status: 200, headers: { 'content-type': 'application/json' } }))
  }) as unknown as typeof fetch

  let clock = 1_000_000
  const timers = {
    setTimeout: () => 1,
    clearTimeout: () => {},
  }
  const t = new HttpTransport({ timers })
  ;(t as unknown as { token: string }).token = 'tok'
  const stop = t.openSocket(
    { since: () => 0, onStatus: () => {}, onFrame: () => {} },
    { now: () => clock, every: () => () => {} },
  )

  assert.equal(signals.length, 1)
  assert.equal(signals[0]?.aborted, false)

  clock += 60_000
  listeners['focus']?.forEach((fn) => fn())

  assert.equal(signals[0]?.aborted, true)
  assert.equal(signals.length, 2)
  assert.equal(signals[1]?.aborted, false)

  resolvers[0](new Response(JSON.stringify({ ticket: 't-stale' }), { status: 200, headers: { 'content-type': 'application/json' } }))
  await new Promise((r) => setTimeout(r, 10))
  assert.equal(FakeWS.instances.length, 0)

  resolvers[1](new Response(JSON.stringify({ ticket: 't-fresh' }), { status: 200, headers: { 'content-type': 'application/json' } }))
  await untilInstances(1)
  assert.equal(FakeWS.instances.length, 1)
  assert.ok(FakeWS.instances[0].url.includes('ticket=t-fresh'))
  stop()
})
