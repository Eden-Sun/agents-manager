import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import type { FakeRequest } from '../testing/domHarness'
import { act, click, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { setLangPref } from '../lib/i18n'
import { ManagerWorkModeSwitch } from './ManagerWorkModeSwitch'

afterEach(unmountAll)
before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const recent = () => new Date(Date.now() - 60_000).toISOString()
const bot = (id: string, over: Record<string, unknown> = {}) => ({ id, name: id, project_id: 'p1', kind: 'claude', role: 'manager', managed_by: 'user', ...over })
const run = (tokens: number | null) => ({
  state: 'running',
  last_api_at: recent(),
  cache_ttl_secs: 3600,
  prompt_cache: { context_used_tokens: tokens, context_size: 1_000_000 },
})
const proj = (over: Record<string, unknown> = {}) => ({ id: 'p1', mode: 'expert', work_mode: false, ...over })

function seed(bots: unknown[], runs: Record<string, unknown>, project: Record<string, unknown>) {
  return act(() =>
    useStore.setState({ bots: bots as never, runs: runs as never, projects: [project] as never }),
  )
}

function stubFetch(): FakeRequest[] {
  const requests: FakeRequest[] = []
  globalThis.fetch = (async (input: string, init?: { method?: string; body?: string }) => {
    const path = String(input).replace(/^\/api/, '')
    requests.push({ method: init?.method ?? 'GET', path, body: init?.body ? JSON.parse(init.body) : undefined })
    if (path === '/session') return new Response(JSON.stringify({ token: 't' }), { status: 200 })
    return new Response('{}', { status: 200 })
  }) as unknown as typeof fetch
  return requests
}

const calls = (requests: FakeRequest[], suffix: string) => requests.filter((r) => r.method === 'POST' && r.path.endsWith(suffix))
const workModeCalls = (requests: FakeRequest[]) => requests.filter((r) => r.method === 'PUT' && r.path.endsWith('/work-mode'))
const dialog = () => document.querySelector<HTMLElement>('.confirm-dialog')
const dlgBtn = (text: string) => [...document.querySelectorAll<HTMLButtonElement>('.confirm-actions .btn')].find((b) => b.textContent === text)!
const toggleBtn = () => document.querySelector<HTMLButtonElement>('[data-k="manager-work-mode"]')!

test('phone variant on manager of expert project shows ON state', async () => {
  await seed([bot('mgr')], {}, proj({ work_mode: true }))
  stubFetch()
  await mount(<ManagerWorkModeSwitch botId="mgr" variant="phone" />)
  const btn = toggleBtn()
  assert.equal(btn.getAttribute('role'), 'switch')
  assert.equal(btn.getAttribute('aria-checked'), 'true')
  assert.equal(btn.querySelector('.mgr-work-mode-state')?.textContent, '開')
  assert.match(document.body.textContent ?? '', /顧問保溫中/)
})

test('desktop variant on manager of expert project shows OFF state', async () => {
  await seed([bot('mgr')], {}, proj({ work_mode: false }))
  stubFetch()
  await mount(<ManagerWorkModeSwitch botId="mgr" variant="desktop" />)
  const btn = toggleBtn()
  assert.equal(btn.getAttribute('aria-checked'), 'false')
  assert.match(btn.textContent ?? '', /工作模式：關閉/)
  assert.match(btn.title, /顧問會持續保溫/)
})

test('hidden on advisor, executor, parent_child project, and undefined work_mode', async () => {
  stubFetch()
  await seed([bot('adv', { role: 'advisor' })], {}, proj({ work_mode: true }))
  await mount(<ManagerWorkModeSwitch botId="adv" variant="phone" />)
  assert.equal(document.querySelector('[data-k="manager-work-mode"]'), null)
  await unmountAll()
  await seed([bot('exe', { role: 'executor' })], {}, proj({ work_mode: true }))
  await mount(<ManagerWorkModeSwitch botId="exe" variant="phone" />)
  assert.equal(document.querySelector('[data-k="manager-work-mode"]'), null)
  await unmountAll()
  await seed([bot('mgr')], {}, proj({ mode: 'parent_child', work_mode: true }))
  await mount(<ManagerWorkModeSwitch botId="mgr" variant="phone" />)
  assert.equal(document.querySelector('[data-k="manager-work-mode"]'), null)
  await unmountAll()
  await seed([bot('mgr')], {}, proj({ work_mode: undefined }))
  await mount(<ManagerWorkModeSwitch botId="mgr" variant="phone" />)
  assert.equal(document.querySelector('[data-k="manager-work-mode"]'), null)
})

test('tap ON puts work_mode true and flips aria-checked after the store updates', async () => {
  await seed([bot('mgr')], {}, proj({ work_mode: false }))
  const requests = stubFetch()
  await mount(<ManagerWorkModeSwitch botId="mgr" variant="phone" />)
  await click(toggleBtn())
  await until(() => workModeCalls(requests).length === 1, 'work mode on')
  assert.deepEqual(workModeCalls(requests)[0]!.body, { work_mode: true })
  assert.equal(workModeCalls(requests)[0]!.path, '/projects/p1/work-mode')
  await act(() => useStore.setState({ projects: [proj({ work_mode: true })] as never }))
  assert.equal(toggleBtn().getAttribute('aria-checked'), 'true')
})

test('tap OFF with warm advisor saves first, asks to compact, skip sends nothing', async () => {
  await seed([bot('mgr'), bot('adv', { role: 'advisor' })], { adv: run(212_000) }, proj({ work_mode: true }))
  const requests = stubFetch()
  await mount(<ManagerWorkModeSwitch botId="mgr" variant="phone" />)
  await click(toggleBtn())
  await until(() => dialog() !== null, 'dialog')
  assert.equal(workModeCalls(requests).length, 1)
  assert.deepEqual(workModeCalls(requests)[0]!.body, { work_mode: false })
  assert.match(dialog()!.textContent ?? '', /要順便壓縮這些顧問嗎？/)
  assert.match(dialog()!.textContent ?? '', /adv/)
  await click(dlgBtn('略過'))
  await until(() => dialog() === null, 'closed')
  assert.deepEqual(calls(requests, '/compact'), [])
})

test('tap OFF confirm compacts the warm advisor', async () => {
  await seed([bot('mgr'), bot('adv', { role: 'advisor' })], { adv: run(212_000) }, proj({ work_mode: true }))
  const requests = stubFetch()
  await mount(<ManagerWorkModeSwitch botId="mgr" variant="desktop" />)
  await click(toggleBtn())
  await until(() => dialog() !== null, 'dialog')
  await click(dlgBtn('全部立即壓縮'))
  await until(() => calls(requests, '/compact').length === 1 && dialog() === null, 'compacted and closed')
  assert.deepEqual(calls(requests, '/compact').map((r) => r.path), ['/bots/adv/compact'])
})

test('tap OFF without qualifying advisor toggles silently', async () => {
  await seed([bot('mgr'), bot('adv', { role: 'advisor' })], { adv: run(100_000) }, proj({ work_mode: true }))
  const requests = stubFetch()
  await mount(<ManagerWorkModeSwitch botId="mgr" variant="phone" />)
  await click(toggleBtn())
  await until(() => workModeCalls(requests).length === 1, 'work mode off')
  assert.deepEqual(workModeCalls(requests)[0]!.body, { work_mode: false })
  assert.equal(dialog(), null)
  assert.deepEqual(calls(requests, '/compact'), [])
})

test('English phone toggle shows Off and On, not Close', async () => {
  setLangPref('en')
  try {
    await seed([bot('mgr')], {}, proj({ work_mode: false }))
    stubFetch()
    await mount(<ManagerWorkModeSwitch botId="mgr" variant="phone" />)
    assert.equal(toggleBtn().querySelector('.mgr-work-mode-state')?.textContent, 'Off')
    await act(() => useStore.setState({ projects: [proj({ work_mode: true })] as never }))
    assert.equal(toggleBtn().querySelector('.mgr-work-mode-state')?.textContent, 'On')
  } finally {
    setLangPref('zh-TW')
  }
})
