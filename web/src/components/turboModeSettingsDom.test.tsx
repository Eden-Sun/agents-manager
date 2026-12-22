import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { TurboModeSettings } from './TurboModeSettings'

afterEach(unmountAll)
before(async () => {
  await setupDom()
})
after(async () => {
  await teardownDom()
})

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

async function withDaemon(handle: (method: string, body: unknown) => Response, fn: () => Promise<void>) {
  const originalFetch = globalThis.fetch
  globalThis.fetch = async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input.toString()
    if (url === '/api/session') return json({ token: 'tok-ok' })
    if (url === '/api/settings/turbo') return handle(init?.method ?? 'GET', init?.body ? JSON.parse(init.body as string) : undefined)
    return originalFetch(input, init)
  }
  try {
    await mount(<TurboModeSettings />)
    await settle()
    await fn()
  } finally {
    globalThis.fetch = originalFetch
  }
}

test('TurboModeSettings：開關與略過帳號送 PUT，顯示顆數', async () => {
  let state = { enabled: false, model: 'fable', skip_identities: [] as string[], counts: { switched: 0, waiting: 0, excluded: 0 } }
  const puts: unknown[] = []
  await withDaemon(
    (method, body) => {
      if (method === 'PUT') {
        puts.push(body)
        state = { ...state, ...(body as object), counts: { switched: 3, waiting: 2, excluded: 4 } }
      }
      return json(state)
    },
    async () => {
      const boxes = () => [...document.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')]
      await click(boxes()[0])
      await settle()
      await click(boxes()[1])
      await settle()
      assert.deepEqual(puts, [{ enabled: true }, { skip_identities: ['default'] }])
      assert.match(document.body.textContent ?? '', /已切換 3 顆、等待中 2 顆、不受影響 4 顆/)
    },
  )
})

test('TurboModeSettings：舊 daemon 回 404 就整張不畫', async () => {
  await withDaemon(
    () => json({ error: 'not found' }, 404),
    async () => {
      assert.equal(document.querySelector('.turbo-settings'), null)
    },
  )
})
