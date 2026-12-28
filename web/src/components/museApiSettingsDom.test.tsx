import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mount, settle, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest } from '../store/store'
import { resetMuseApiSettingsForTest } from '../lib/museChip'
import { MuseApiSettings } from './MuseApiSettings'

afterEach(unmountAll)
before(setupDom)
after(async () => {
  resetStoreForTest()
  resetMuseApiSettingsForTest()
  await teardownDom()
})

const submit = (root: Element) => root.querySelector<HTMLFormElement>('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))

const base = { enabled: true, key_file: '~/.config/agents-manager/meta-api-key', key_present: true, key_error: null, auto_stop: true, stop_at: '2026-12-16T07:59:00.000Z', auto_stop_due: false, default_stop_at: '2026-12-16T15:59:00+08:00' }

function stub(state: Record<string, unknown>, puts: unknown[], next?: Record<string, unknown>) {
  globalThis.fetch = (async (input: string, init?: RequestInit) => {
    const path = String(input).replace(/^\/api/, '').split('?')[0]
    if (path === '/session') return new Response(JSON.stringify({ token: 'test-token' }), { status: 200 })
    if (path === '/muse-api/settings' && init?.method === 'PUT') {
      puts.push(JSON.parse(String(init.body)))
      return new Response(JSON.stringify(next ?? state), { status: 200 })
    }
    if (path === '/muse-api/settings') return new Response(JSON.stringify(state), { status: 200 })
    return new Response('{}', { status: 404 })
  }) as unknown as typeof fetch
}

test('顯示自動停止勾選與時間欄，時間以本機時區顯示，尚未到期', async () => {
  stub(base, [])
  const root = await mount(<MuseApiSettings />)
  await settle()
  const sw = root.querySelector<HTMLInputElement>('[data-testid=muse-api-auto-stop]')!
  assert.equal(sw.checked, true)
  const input = root.querySelector<HTMLInputElement>('[data-testid=muse-api-stop-at]')!
  assert.equal(input.value, '2026-12-16T15:59')
  assert.match(root.querySelector('[data-testid=muse-api-zone]')?.textContent ?? '', /Asia\/Taipei/)
  assert.equal(input.disabled, false)
  assert.match(root.querySelector('[data-testid=muse-api-not-due]')?.textContent ?? '', /尚未到期/)
  assert.match(root.querySelector('[data-testid=muse-api-key-status]')?.textContent ?? '', /已設定/)
  assert.equal(root.querySelector('input[type=password]'), null)
})

test('取消勾選存檔只送 auto_stop，時間欄停用', async () => {
  const puts: unknown[] = []
  stub(base, puts, { ...base, auto_stop: false })
  const root = await mount(<MuseApiSettings />)
  await settle()
  await click(root.querySelector('[data-testid=muse-api-auto-stop]')!)
  assert.equal(root.querySelector<HTMLInputElement>('[data-testid=muse-api-stop-at]')!.disabled, true)
  const save = root.querySelector<HTMLButtonElement>('[data-testid=muse-api-save]')!
  assert.equal(save.disabled, false)
  submit(root)
  await until(() => puts.length === 1, 'PUT')
  assert.deepEqual(puts, [{ auto_stop: false }])
})

test('已自動停止時顯示狀態列', async () => {
  stub({ ...base, auto_stop_due: true }, [])
  const root = await mount(<MuseApiSettings />)
  await settle()
  const text = root.querySelector('[data-testid=muse-api-due]')?.textContent ?? ''
  assert.match(text, /已自動停止/)
  assert.doesNotMatch(text, /已到期/)
})

test('重新計數送出 reset_count，並改顯示起算時間', async () => {
  const puts: unknown[] = []
  stub(base, puts, { ...base, count_since: '2026-12-17T01:00:00.000Z' })
  const root = await mount(<MuseApiSettings />)
  await settle()
  assert.match(root.querySelector('[data-testid=muse-api-count-since]')?.textContent ?? '', /尚未重新計數/)
  await click(root.querySelector('[data-testid=muse-api-reset-count]')!)
  await until(() => puts.length === 1, 'reset PUT')
  assert.deepEqual(puts, [{ reset_count: true }])
  await until(() => /起計/.test(root.querySelector('[data-testid=muse-api-count-since]')?.textContent ?? ''), '起計 text')
  assert.match(root.querySelector('[data-testid=muse-api-count-since]')?.textContent ?? '', /從 .+ 起計/)
})

test('勾選隱藏頂部額度列的 Muse API 額度只送 hide_quota_chip', async () => {
  const puts: unknown[] = []
  stub(base, puts, { ...base, hide_quota_chip: true })
  const root = await mount(<MuseApiSettings />)
  await settle()
  const sw = root.querySelector<HTMLInputElement>('[data-testid=muse-api-hide-quota-chip]')!
  assert.equal(sw.checked, false)
  await click(sw)
  assert.equal(sw.checked, true)
  submit(root)
  await until(() => puts.length === 1, 'hide PUT')
  assert.deepEqual(puts, [{ hide_quota_chip: true }])
})
