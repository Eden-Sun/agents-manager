import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { PREVIEW_OFF, previewReasonText, toPreview, type Preview } from '../api/preview'
import type { Bot, Project } from '../api/types'
import { PreviewPanel } from './PreviewPanel'

const project = { id: 'p1', label: 'hub', path: '/Users/m4p/hub', host: 'm4p' } as Project
const bot = { id: 'b1', name: 'hub-ops', project_id: 'p1', kind: 'claude', identity: null, cwd: '/Users/m4p/hub' } as unknown as Bot

const off: Preview = {
  ...PREVIEW_OFF,
  host: 'm4p',
  remote: true,
  spawnSupported: false,
  others: [
    { port: 5173, dir: '/Users/m4p/hub/web', pid: 71, relation: 'same_dir', kind: 'vite', repo: 'hub' },
    { port: 3000, dir: '/Users/m4p/other', pid: 72, relation: 'other', kind: 'next', repo: 'other' },
  ],
}
const running: Preview = { ...off, status: 'running', port: 5173, dir: '/Users/m4p/hub/web', source: 'attached', pid: 71 }

type Req = { method: string; path: string; body: unknown }

function api(route: (r: Req) => { status?: number; body: unknown }): Req[] {
  const reqs: Req[] = []
  globalThis.fetch = (async (input: string, init?: { method?: string; body?: string }) => {
    const r: Req = { method: init?.method ?? 'GET', path: String(input), body: init?.body ? JSON.parse(init.body) : undefined }
    reqs.push(r)
    const out = route(r)
    return new Response(JSON.stringify(out.body ?? {}), { status: out.status ?? 200 })
  }) as unknown as typeof fetch
  return reqs
}

const text = () => document.body.textContent ?? ''
const button = (label: string) => [...document.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent === label) ?? null

before(setupDom)
afterEach(async () => {
  await unmountAll()
  resetStoreForTest()
})
after(teardownDom)

const it = (name: string, fn: () => Promise<void>) => test(name, { timeout: 30_000 }, fn)

it('toPreview 讀出 host／remote／spawn_supported；舊 daemon 沒有這些欄位時當本機', async () => {
  const p = toPreview({ status: 'off', host: 'm4p', remote: true, spawn_supported: false })
  assert.deepEqual([p.host, p.remote, p.spawnSupported], ['m4p', true, false])
  const legacy = toPreview({ status: 'off' })
  assert.deepEqual([legacy.host, legacy.remote, legacy.spawnSupported], [null, false, true])
})

it('三種遠端錯誤都有中文說明', async () => {
  assert.match(previewReasonText('remote_spawn_unsupported', { host: 'm4p' })!, /m4p.*只能「接上」/)
  assert.match(previewReasonText('preview_public_url_required', { proxy_port: 7800 })!, /public_base_url.*7800/)
  assert.match(previewReasonText('remote_host', { host: 'm4p' })!, /代理還沒就緒/)
})

it('遠端 bot 沒在預覽：只列遠端掃到的 dev server 與「接上」，沒有「啟動預覽」', async () => {
  const reqs = api((r) => ({ body: r.method === 'POST' && r.path.endsWith('/preview') ? { ...running, remote: true, host: 'm4p', spawn_supported: false } : { status: 'off', host: 'm4p', remote: true, spawn_supported: false, others: off.others } }))
  useStore.setState({ connected: true, bots: [bot], projects: [project], previews: { b1: off } })
  await mount(<PreviewPanel botId="b1" />)
  await until(() => text().includes('m4p 上已開的 dev server'), '遠端清單')
  assert.ok(!button('啟動預覽'), '遠端不能起新的')
  assert.ok(!text().includes('另起一顆'))
  assert.match(text(), /不會在遠端替你起新的/)
  await click(document.querySelector<HTMLButtonElement>('.preview-row')!)
  await until(() => reqs.some((r) => r.method === 'POST'), '送出接上')
  assert.deepEqual(reqs.find((r) => r.method === 'POST')!.body, { mode: 'attach', port: 5173, pid: 71, dir: '/Users/m4p/hub/web' })
})

it('遠端預覽在跑：先取票，iframe 開票網址；重新整理會取新的票', async () => {
  let n = 0
  const reqs = api((r) => (r.path.endsWith('/preview/ticket') ? { body: { url: `https://agm.example:9443/__agm_preview/enter?t=tk${++n}`, expires_in: 60, single_preview: true } } : { body: { ...running, status: 'running', remote: true, host: 'm4p', spawn_supported: false, source: 'attached' } }))
  useStore.setState({ connected: true, bots: [bot], projects: [project], previews: { b1: running } })
  await mount(<PreviewPanel botId="b1" />)
  await until(() => document.querySelector('iframe') !== null, 'iframe')
  assert.equal(document.querySelector('iframe')!.getAttribute('src'), 'https://agm.example:9443/__agm_preview/enter?t=tk1')
  assert.match(text(), /同一個瀏覽器同時只能看一個遠端預覽/)
  assert.match(text(), /中斷連接/)
  await click(button('重新整理')!)
  await until(() => document.querySelector('iframe')?.getAttribute('src')?.endsWith('tk2') ?? false, '第二張票')
  assert.equal(reqs.filter((r) => r.path.endsWith('/preview/ticket')).length, 2)
})

it('https 管理頁沒設 public_base_url：不放 iframe，說明要設定什麼', async () => {
  api((r) => (r.path.endsWith('/preview/ticket') ? { status: 409, body: { error: 'conflict', reason: 'preview_public_url_required', proxy_port: 7800 } } : { body: { ...running, status: 'running', remote: true, host: 'm4p', spawn_supported: false, source: 'attached' } }))
  useStore.setState({ connected: true, bots: [bot], projects: [project], previews: { b1: running } })
  await mount(<PreviewPanel botId="b1" />)
  await until(() => text().includes('需要設定預覽的 https 網址'), '設定說明')
  assert.equal(document.querySelector('iframe'), null)
  assert.match(text(), /public_base_url/)
})

it('自動接不到時（remote_spawn_unsupported）照 daemon 說明顯示', async () => {
  api((r) => (r.method === 'POST' ? { status: 409, body: { error: 'conflict', reason: 'remote_spawn_unsupported', host: 'm4p' } } : { body: { status: 'off', host: 'm4p', remote: true, spawn_supported: false, others: [off.others[1]] } }))
  useStore.setState({ connected: true, bots: [bot], projects: [project], previews: { b1: { ...off, others: [off.others[1]] } } })
  await mount(<PreviewPanel botId="b1" />)
  await until(() => document.querySelector('.preview-row') !== null, '清單')
  await click(document.querySelector<HTMLButtonElement>('.preview-row')!)
  await until(() => text().includes('AG Man 不會在遠端替你起新的。請先'), '錯誤說明')
})

it('在新分頁開：先切斷 opener 再導到票網址', async () => {
  api((r) => (r.path.endsWith('/preview/ticket') ? { body: { url: 'https://agm.example:9443/__agm_preview/enter?t=tk', expires_in: 60, single_preview: true } } : { body: { ...running, status: 'running', remote: true, host: 'm4p', spawn_supported: false, source: 'attached' } }))
  useStore.setState({ connected: true, bots: [bot], projects: [project], previews: { b1: running } })
  const fake: { opener: unknown; location: { href: string }; close: () => void } = { opener: window, location: { href: '' }, close: () => {} }
  const realOpen = window.open
  window.open = (() => fake) as unknown as typeof window.open
  try {
    await mount(<PreviewPanel botId="b1" />)
    await until(() => document.querySelector('iframe') !== null, 'iframe')
    await click(button('在新分頁開')!)
    await until(() => fake.location.href !== '', '新分頁導到票網址')
    assert.equal(fake.opener, null)
  } finally {
    window.open = realOpen
  }
})
