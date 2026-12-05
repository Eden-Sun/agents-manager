import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mockApi, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { CompactHint } from './CompactHint'

before(setupDom)
afterEach(async () => {
  await unmountAll()
  globalThis.sessionStorage?.clear()
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const bot = (over: Record<string, unknown> = {}) => ({ id: 'bot-1', name: 'main', kind: 'claude', primary: true, project_id: 'p1', ...over })
const run = (over: Record<string, unknown> = {}) => ({
  id: 'run-1',
  state: 'running',
  agent_status: 'idle',
  compacting_since: null,
  status: { context_used_tokens: 310_000, context_limit_tokens: 500_000 },
  ...over,
})
const setBot = (b: Record<string, unknown>, r: Record<string, unknown> | null) =>
  useStore.setState({ bots: [b], runs: { 'bot-1': r } } as never)
const hint = (root: HTMLElement) => root.querySelector('.compact-hint')
const button = (root: HTMLElement, label: string) => [...root.querySelectorAll('button')].find((b) => b.textContent?.trim() === label)

test('a primary claude bot at 300k shows the hint with the used amount and the auto-compact limit', async () => {
  setBot(bot(), run())
  const el = await mount(<CompactHint botId="bot-1" />)
  const text = hint(el)?.textContent ?? ''
  assert.match(text, /31 萬/)
  assert.match(text, /自動壓縮在 50 萬/)
  assert.ok(button(el, '壓縮'))
})

test('the hint is hidden when the bot is not primary, not claude, working, compacting, or under 300k', async () => {
  const cases: [Record<string, unknown>, Record<string, unknown> | null][] = [
    [bot({ primary: false }), run()],
    [bot({ kind: 'codex' }), run()],
    [bot(), run({ agent_status: 'working' })],
    [bot(), run({ compacting_since: '2026-12-05T01:00:00Z' })],
    [bot(), run({ status: { context_used_tokens: 299_000, context_limit_tokens: null } })],
    [bot(), null],
  ]
  for (const [b, r] of cases) {
    setBot(b, r)
    const el = await mount(<CompactHint botId="bot-1" />)
    assert.equal(hint(el), null, JSON.stringify({ b, r }))
    await unmountAll()
  }
})

test('the compact button sends /compact and shows 壓縮中… until it is clicked again or compaction starts', async () => {
  setBot(bot(), run())
  const requests: { method: string; path: string }[] = []
  mockApi({
    request: async (method: string, path: string) => {
      requests.push({ method, path })
      return { command: '/compact', kind: 'claude' }
    },
  } as never)
  const el = await mount(<CompactHint botId="bot-1" />)
  await act(() => click(button(el, '壓縮')!))
  assert.deepEqual(requests, [{ method: 'POST', path: '/bots/bot-1/compact' }])
  const sending = button(el, '壓縮中…')
  assert.ok(sending)
  assert.equal((sending as HTMLButtonElement).disabled, true)
})

test('✕ hides the hint for this bot until usage drops below 300k, then it can show again', async () => {
  setBot(bot(), run())
  const el = await mount(<CompactHint botId="bot-1" />)
  await act(() => click(el.querySelector('.compact-hint-close')!))
  assert.equal(hint(el), null)
  assert.equal(globalThis.sessionStorage?.getItem('am.compactHint.dismissed:bot-1'), '1')
  await act(() => useStore.setState({ runs: { 'bot-1': run({ status: { context_used_tokens: 290_000, context_limit_tokens: null } }) } } as never))
  assert.equal(globalThis.sessionStorage?.getItem('am.compactHint.dismissed:bot-1'), null)
  await act(() => useStore.setState({ runs: { 'bot-1': run() } } as never))
  assert.ok(hint(el))
})
