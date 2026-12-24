import { afterEach, test } from 'node:test'
import assert from 'node:assert/strict'
import { HttpTransport } from './transport'

class FakeWS {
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
  close() {
    this.readyState = 3
  }
  drop() {
    this.readyState = 3
    this.onclose?.()
  }
}

const GLOBALS = ['WebSocket', 'location', 'fetch'] as const
const saved = Object.fromEntries(GLOBALS.map((k) => [k, Object.getOwnPropertyDescriptor(globalThis, k)]))
afterEach(() => {
  for (const k of GLOBALS) {
    const d = saved[k]
    if (d) Object.defineProperty(globalThis, k, d)
    else delete (globalThis as Record<string, unknown>)[k]
  }
})

function rig(state: { token: string }) {
  FakeWS.instances = []
  const g = globalThis as unknown as Record<string, unknown>
  g.WebSocket = FakeWS
  g.location = { protocol: 'http:', host: '127.0.0.1:7788' }
  const json = { 'content-type': 'application/json' }
  g.fetch = (async (input: string, init?: { headers?: Record<string, string> }) => {
    if (String(input) === '/api/ws-tickets') {
      const tok = init?.headers?.['X-AM-Token']
      if (tok !== state.token) return new Response('{"error":"unauthorized"}', { status: 401, headers: json })
      return new Response(JSON.stringify({ ticket: `ticket-${tok}` }), { status: 200, headers: json })
    }
    if (String(input) !== '/api/session') throw new Error(`unexpected ${String(input)}`)
    if (state.token === 'forbidden') return new Response('{"error":"forbidden"}', { status: 403, headers: json })
    return new Response(JSON.stringify({ token: state.token }), { status: 200, headers: json })
  }) as unknown as typeof fetch
  return new HttpTransport()
}

async function until(cond: () => boolean) {
  for (let i = 0; i < 200 && !cond(); i++) await new Promise((r) => setTimeout(r, 2))
}

const ticketBody = { purpose: 'shell', host: 'h', pane_id: 'p' }

test('reopening a stream after the UI token rotated mints the ticket from the new token', async () => {
  const state = { token: 'old' }
  const t = rig(state)
  const closes: boolean[] = []
  const handlers = { onMessage: () => {}, onClose: (opened: boolean) => closes.push(opened) }
  t.openStream('/hosts/h/shells/p/stream', handlers, ticketBody)
  await until(() => FakeWS.instances.length === 1)
  assert.match(FakeWS.instances[0].url, /ticket=ticket-old/)
  FakeWS.instances[0].onopen?.()
  FakeWS.instances[0].drop()
  assert.deepEqual(closes, [true])
  state.token = 'new'
  t.openStream('/hosts/h/shells/p/stream', handlers, ticketBody)
  await until(() => FakeWS.instances.length === 2)
  assert.match(FakeWS.instances[1].url, /ticket=ticket-new/)
})

test('a stream whose token is refused by the session check opens no socket and is not retried', async () => {
  const state = { token: 'forbidden' }
  const t = rig(state)
  const closes: boolean[] = []
  t.openStream('/hosts/h/shells/p/stream', { onMessage: () => {}, onClose: (opened) => closes.push(opened) }, ticketBody)
  await new Promise((r) => setTimeout(r, 30))
  assert.equal(FakeWS.instances.length, 0)
  assert.deepEqual(closes, [])
})
