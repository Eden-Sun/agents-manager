import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { DangerousRmSettings } from './DangerousRmSettings'

afterEach(unmountAll)
before(setupDom)
after(teardownDom)

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

async function withDaemon(handle: (method: string, body: unknown) => Response, fn: () => Promise<void>) {
  const originalFetch = globalThis.fetch
  globalThis.fetch = async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input.toString()
    if (url === '/api/session') return json({ token: 'tok-ok' })
    if (url === '/api/settings/dangerous-rm') return handle(init?.method ?? 'GET', init?.body ? JSON.parse(init.body as string) : undefined)
    return originalFetch(input, init)
  }
  try {
    await mount(<DangerousRmSettings />)
    await settle()
    await fn()
  } finally {
    globalThis.fetch = originalFetch
  }
}

test('DangerousRmSettings：預設關，勾選送 PUT，寫明哪些不會自動同意', async () => {
  let state = { auto_approve: false }
  const puts: unknown[] = []
  await withDaemon(
    (method, body) => {
      if (method === 'PUT') {
        puts.push(body)
        state = body as typeof state
      }
      return json(state)
    },
    async () => {
      const box = () => document.querySelector<HTMLInputElement>('input[type="checkbox"]')!
      assert.equal(box().checked, false)
      assert.match(document.body.textContent ?? '', /自動同意防誤刪確認框（Dangerous rm）/)
      assert.match(document.body.textContent ?? '', /只同意寫法單純、目標夠深的單一 rm.*\$\{VAR:\?\}.*不是安全邊界/)
      await click(box())
      await settle()
      assert.deepEqual(puts, [{ auto_approve: true }])
      assert.equal(box().checked, true)
    },
  )
})

test('DangerousRmSettings：舊 daemon 回 404 就整張不畫', async () => {
  await withDaemon(
    () => json({ error: 'not_found' }, 404),
    async () => {
      assert.equal(document.querySelector('.turbo-settings'), null)
    },
  )
})
