import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mount, settle, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest } from '../store/store'
import { GeminiApiSettings } from './GeminiApiSettings'

afterEach(unmountAll)
before(setupDom)
after(() => {
  resetStoreForTest()
  teardownDom()
})

const submit = (root: Element) => root.querySelector<HTMLFormElement>('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))

const SENTINEL = '[REDACTED]'
const base = { enabled: false, key_file: '~/.config/agents-manager/gemini-api-key', key_present: false, key_error: 'key file unreadable', spent_month_usd: 0.0042, credit_exhausted: false, credit_exhausted_since: null, models: ['gemini-3.8-flash', 'gemini-4-hydrogen'], efforts: ['low', 'medium', 'high'] }

function stub(state: Record<string, unknown>, puts: unknown[], next?: Record<string, unknown>) {
  globalThis.fetch = (async (input: string, init?: RequestInit) => {
    const path = String(input).replace(/^\/api/, '').split('?')[0]
    if (path === '/session') return new Response(JSON.stringify({ token: 'test-token' }), { status: 200 })
    if (path === '/gemini-api/settings' && init?.method === 'PUT') {
      puts.push(JSON.parse(String(init.body)))
      return new Response(JSON.stringify(next ?? state), { status: 200 })
    }
    if (path === '/gemini-api/settings') return new Response(JSON.stringify(state), { status: 200 })
    return new Response('{}', { status: 404 })
  }) as unknown as typeof fetch
}

test('沒有 key：開關不能開，狀態寫原因；顯示本月花費與 key 路徑，沒有任何 key 內容或密碼欄', async () => {
  stub(base, [])
  const root = await mount(<GeminiApiSettings />)
  await settle()
  const sw = root.querySelector<HTMLInputElement>('[data-testid=gemini-api-enabled]')!
  assert.equal(sw.disabled, true)
  assert.equal(sw.checked, false)
  assert.match(root.querySelector('[data-testid=gemini-api-key-status]')?.textContent ?? '', /未設定（key file unreadable）/)
  assert.equal(root.querySelector<HTMLInputElement>('[data-testid=gemini-api-key-file]')!.value, '~/.config/agents-manager/gemini-api-key')
  assert.match(root.querySelector('[data-testid=gemini-api-spent]')?.textContent ?? '', /Gemini 本月花費 \$0\.004/)
  assert.equal(root.querySelector('input[type=password]'), null, '這一區沒有貼 key 的欄位')
  assert.ok(!(root.textContent ?? '').includes(SENTINEL))
  assert.equal(root.querySelector('[data-testid=gemini-api-exhausted]'), null)
})

test('有 key：打開開關存檔，PUT 只送改過的欄位；額度用完時顯示警告', async () => {
  const puts: unknown[] = []
  const saved = { ...base, enabled: true, key_present: true, key_error: null, credit_exhausted: true, credit_exhausted_since: '2026-12-13T02:00:00.000Z' }
  stub({ ...base, key_present: true, key_error: null }, puts, saved)
  const root = await mount(<GeminiApiSettings />)
  await settle()
  assert.match(root.querySelector('[data-testid=gemini-api-key-status]')?.textContent ?? '', /已設定/)
  const save = root.querySelector<HTMLButtonElement>('[data-testid=gemini-api-save]')!
  assert.equal(save.disabled, true, '沒改東西不能存')
  await click(root.querySelector('[data-testid=gemini-api-enabled]')!)
  assert.equal(save.disabled, false)
  submit(root)
  await until(() => puts.length === 1, 'PUT')
  assert.deepEqual(puts, [{ enabled: true }])
  await settle()
  assert.match(root.textContent ?? '', /已儲存/)
  const warn = root.querySelector('[data-testid=gemini-api-exhausted]')
  assert.ok(warn, '額度用完要顯示警告')
  assert.match(warn?.textContent ?? '', /Gemini 額度用完/)
  assert.equal(warn?.querySelector('a')?.getAttribute('href'), 'https://ai.studio/projects')
})
