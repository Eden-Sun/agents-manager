import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import type { FakeRequest } from '../testing/domHarness'
import { act, click, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { BotSettingsPanel } from './BotSettingsPanel'

afterEach(unmountAll)
before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const bot = {
  id: 'b1', name: 'alfa', project_id: 'p1', kind: 'claude', role: null, track: null, managed_by: 'user', share_profile: null,
  model: null, effort: null, fast: false, persona: null, identity: null, args: ['-x'], env: {}, runtime_override: null, needs_restart: false,
}
const toggle = () => document.querySelector<HTMLInputElement>('.bs-chrome input')!
const banner = () => document.querySelector('.bs-banner')?.textContent ?? ''

async function open(status: number, body: unknown, gate?: Promise<void>): Promise<FakeRequest[]> {
  const requests: FakeRequest[] = []
  globalThis.fetch = (async (input: string, init?: { method?: string; body?: string }) => {
    const path = String(input).replace(/^\/api/, '')
    if (path === '/session') return new Response(JSON.stringify({ token: 't' }), { status: 200 })
    if (!path.endsWith('/claude-in-chrome')) return new Response('{}', { status: 200 })
    requests.push({ method: init?.method ?? 'GET', path, body: init?.body ? JSON.parse(init.body) : undefined })
    await gate
    return new Response(JSON.stringify(body), { status })
  }) as unknown as typeof fetch
  await act(() =>
    useStore.setState({
      bots: [bot] as never,
      projects: [{ id: 'p1', mode: 'parent_child', host: 'local', path: '/p', label: 'p' }] as never,
      runs: { b1: { state: 'running', agent_status: 'idle' } } as never,
    }),
  )
  await mount(<BotSettingsPanel botId="b1" />)
  return requests
}

test('turning it on sends one PUT, keeps the other args and offers the restart', async () => {
  const requests = await open(200, { needs_restart: true })
  assert.equal(toggle().checked, false)
  await click(toggle())
  await until(() => toggle().checked, 'switch on')
  assert.deepEqual(requests, [{ method: 'PUT', path: '/bots/b1/claude-in-chrome', body: { enabled: true } }])
  assert.deepEqual(useStore.getState().bots[0].args, ['--chrome', '-x'])
  await until(() => banner().includes('立即重啟'), 'restart banner')
})

test('a refused save leaves the switch off and shows no banner', async () => {
  const requests = await open(409, { error: 'conflict', reason: 'shared_bot', message: 'no' })
  await click(toggle())
  await until(() => requests.length === 1 && !useStore.getState().busy['chrome:b1'], 'refused save settled')
  assert.equal(toggle().checked, false)
  assert.equal(banner(), '')
})

test('the switch stays focusable while saving', async () => {
  let release = () => {}
  const requests = await open(200, { needs_restart: false }, new Promise<void>((r) => { release = r }))
  await click(toggle())
  await until(() => requests.length === 1, 'save sent')
  assert.equal(toggle().disabled, false)
  assert.equal(toggle().getAttribute('aria-disabled'), 'true')
  release()
  await until(() => toggle().checked, 'switch on')
})
