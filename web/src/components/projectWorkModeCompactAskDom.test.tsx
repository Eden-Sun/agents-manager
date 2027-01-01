import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import type { FakeRequest } from '../testing/domHarness'
import { act, click, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { workModeOffCompactTargets } from '../lib/keepWarmCompactAsk'
import { ProjectWorkModeSwitch } from './ProjectWorkModeSwitch'

afterEach(unmountAll)
before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const recent = () => new Date(Date.now() - 60_000).toISOString()
const bot = (id: string, over: Record<string, unknown> = {}) => ({ id, name: id, project_id: 'p1', kind: 'claude', role: 'advisor', managed_by: 'user', ...over })
const run = (tokens: number | null, over: Record<string, unknown> = {}) => ({
  state: 'running',
  last_api_at: recent(),
  cache_ttl_secs: 3600,
  prompt_cache: { context_used_tokens: tokens, context_size: 1_000_000 },
  ...over,
})
const project = { id: 'p1', mode: 'expert', work_mode: true } as never

function seed(bots: unknown[], runs: Record<string, unknown>) {
  return act(() => useStore.setState({ bots: bots as never, runs: runs as never }))
}

function stubFetch(failIds: string[] = []): FakeRequest[] {
  const requests: FakeRequest[] = []
  globalThis.fetch = (async (input: string, init?: { method?: string; body?: string }) => {
    const path = String(input).replace(/^\/api/, '')
    requests.push({ method: init?.method ?? 'GET', path, body: init?.body ? JSON.parse(init.body) : undefined })
    if (path === '/session') return new Response(JSON.stringify({ token: 't' }), { status: 200 })
    const id = /\/bots\/([^/]+)\/compact$/.exec(path)?.[1]
    if (id && failIds.includes(id)) return new Response(JSON.stringify({ reason: 'busy' }), { status: 409 })
    return new Response('{}', { status: 200 })
  }) as unknown as typeof fetch
  return requests
}

const calls = (requests: FakeRequest[], suffix: string) => requests.filter((r) => r.method === 'POST' && r.path.endsWith(suffix))
const workModeCalls = (requests: FakeRequest[]) => requests.filter((r) => r.method === 'PUT' && r.path.endsWith('/work-mode'))
const dialog = () => document.querySelector<HTMLElement>('.confirm-dialog')
const dlgBtn = (text: string) => [...document.querySelectorAll<HTMLButtonElement>('.confirm-actions .btn')].find((b) => b.textContent === text)!
const toggle = () => document.querySelector<HTMLInputElement>('input[role="switch"]')!

test('predicate: filters advisors, running, warm, >150k, project', () => {
  const now = Date.now()
  const bots = [
    bot('ok'),
    bot('exec', { role: 'executor' }),
    bot('stopped'),
    bot('small'),
    bot('cold'),
    bot('other', { project_id: 'p2' }),
    bot('child', { managed_by: 'child' }),
    bot('agy', { kind: 'agy' }),
  ] as never
  const runs = {
    ok: run(212_000),
    exec: run(212_000),
    stopped: run(212_000, { state: 'stopped' }),
    small: run(150_000),
    cold: run(212_000, { last_api_at: new Date(now - 2 * 3600_000).toISOString() }),
    other: run(212_000),
    child: run(212_000),
    agy: run(212_000),
  } as never
  const out = workModeOffCompactTargets('p1', bots, runs, now)
  assert.deepEqual(out.map((o) => o.botId), ['ok'])
  assert.equal(out[0]!.usedTokens, 212_000)
  assert.equal(out[0]!.belowThreshold, true)
})

test('switch off without qualifying advisors: no dialog, no compact', async () => {
  await seed([bot('a')], { a: run(100_000) })
  const requests = stubFetch()
  await mount(<ProjectWorkModeSwitch project={project} />)
  await click(toggle())
  await until(() => workModeCalls(requests).length === 1, 'work mode off')
  assert.deepEqual(workModeCalls(requests)[0]!.body, { work_mode: false })
  assert.equal(dialog(), null)
  assert.deepEqual(calls(requests, '/compact'), [])
})

test('switch on never asks', async () => {
  await seed([bot('a')], { a: run(212_000) })
  const requests = stubFetch()
  await mount(<ProjectWorkModeSwitch project={{ id: 'p1', mode: 'expert', work_mode: false } as never} />)
  await click(toggle())
  await until(() => workModeCalls(requests).length === 1, 'work mode on')
  assert.deepEqual(workModeCalls(requests)[0]!.body, { work_mode: true })
  assert.equal(dialog(), null)
})

test('switch off with qualifying advisors: saves first, dialog lists them, skip closes', async () => {
  await seed([bot('adv-one'), bot('adv-two', { kind: 'codex' })], { 'adv-one': run(212_000), 'adv-two': run(260_000) })
  const requests = stubFetch()
  await mount(<ProjectWorkModeSwitch project={project} />)
  await click(toggle())
  await until(() => dialog() !== null, 'dialog')
  assert.equal(workModeCalls(requests).length, 1)
  const text = dialog()!.textContent ?? ''
  assert.match(text, /adv-one/)
  assert.match(text, /212k/)
  assert.match(text, /adv-two/)
  assert.match(text, /260k/)
  await click(dlgBtn('略過'))
  await until(() => dialog() === null, 'closed')
  assert.deepEqual(calls(requests, '/compact'), [])
})

test('compact all: one failure does not block the other and is reported', async () => {
  await seed([bot('adv-one'), bot('adv-two')], { 'adv-one': run(212_000), 'adv-two': run(260_000) })
  const requests = stubFetch(['adv-two'])
  const errors: string[] = []
  await act(() => useStore.setState({ notify: ((_k: string, m: string) => void errors.push(m)) as never }))
  await mount(<ProjectWorkModeSwitch project={project} />)
  await click(toggle())
  await until(() => dialog() !== null, 'dialog')
  await click(dlgBtn('全部立即壓縮'))
  await until(() => calls(requests, '/compact').length === 2 && dialog() === null, 'both sent and closed')
  assert.deepEqual(calls(requests, '/compact').map((r) => r.path).sort(), ['/bots/adv-one/compact', '/bots/adv-two/compact'])
  assert.equal(errors.length, 1)
  assert.match(errors[0]!, /adv-two/)
  assert.doesNotMatch(errors[0]!, /adv-one/)
})

test('一般模式專案不顯示工作模式勾選框', async () => {
  await mount(<ProjectWorkModeSwitch project={{ id: 'p1', mode: 'parent_child', work_mode: true } as never} />)
  assert.equal(document.querySelector('input[role="switch"]'), null)
})