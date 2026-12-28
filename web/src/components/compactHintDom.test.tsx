import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mockApi, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { setLangOverride } from '../lib/i18n'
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
  status: { context_used_tokens: 340_000 },
  prompt_cache: null,
  ...over,
})
const setBot = (b: Record<string, unknown>, r: Record<string, unknown> | null) =>
  useStore.setState({ bots: [b], runs: { 'bot-1': r } } as never)
const hint = (root: HTMLElement) => root.querySelector('.compact-hint')
const text = (root: HTMLElement) => hint(root)?.querySelector('.compact-hint-text')?.textContent ?? ''
const button = (root: HTMLElement, label: string) => [...root.querySelectorAll('button')].find((b) => b.textContent?.trim() === label)

test('a primary claude bot past the 332k threshold shows the hint with the used amount and the 400k auto-compact limit', async () => {
  setBot(bot(), run())
  const el = await mount(<CompactHint botId="bot-1" />)
  assert.match(text(el), /340k/)
  assert.match(text(el), /自動壓縮在 400k/)
  assert.ok(button(el, '壓縮'))
})

test('a claude bot with a statusLine-derived auto-compact point shows that point, not 400k', async () => {
  setBot(bot(), run({ status: { context_used_tokens: 440_000, context_limit_tokens: 512_000 } }))
  const el = await mount(<CompactHint botId="bot-1" />)
  assert.match(text(el), /自動壓縮在 512k/)
  assert.doesNotMatch(text(el), /400k/)
})

test('a primary codex bot shows the hint from its prompt-cache reading with a context limit, not an auto-compact point', async () => {
  setBot(bot({ kind: 'codex' }), run({ status: null, prompt_cache: { context_used_tokens: 350_000, context_size: 1_000_000 } }))
  const el = await mount(<CompactHint botId="bot-1" />)
  assert.match(text(el), /350k/)
  assert.match(text(el), /context 上限 1000k/)
  assert.doesNotMatch(text(el), /自動壓縮/)
  assert.ok(button(el, '壓縮'))
})

test('a primary codex bot with no known window shows the hint without a bracket', async () => {
  setBot(bot({ kind: 'codex' }), run({ status: null, prompt_cache: { context_used_tokens: 320_000, context_size: null } }))
  const el = await mount(<CompactHint botId="bot-1" />)
  assert.equal(text(el), 'context 已 320k，建議壓縮')
})

test('a primary agy bot shows the hint at 300k and offers the compact button', async () => {
  setBot(bot({ kind: 'agy' }), run({ status: { context_used_tokens: 305_000 } }))
  const el = await mount(<CompactHint botId="bot-1" />)
  assert.match(text(el), /自動壓縮在 400k/)
  assert.ok(button(el, '壓縮'))
})

test('English shows the same amounts in K with the context limit wording', async () => {
  setLangOverride('en')
  try {
    setBot(bot({ kind: 'codex' }), run({ status: null, prompt_cache: { context_used_tokens: 350_000, context_size: 1_000_000 } }))
    const el = await mount(<CompactHint botId="bot-1" />)
    assert.equal(text(el), 'Context at 350k (context limit 1000k), consider compacting')
    await unmountAll()
    setBot(bot(), run({ status: { context_used_tokens: 440_000, context_limit_tokens: 512_000 } }))
    const claude = await mount(<CompactHint botId="bot-1" />)
    assert.equal(text(claude), 'Context at 440k (auto-compact at 512k), consider compacting')
  } finally {
    setLangOverride(null)
  }
})

test('an agy bot with no token reading shows no hint at all', async () => {
  setBot(bot({ kind: 'agy' }), run({ status: null, prompt_cache: null }))
  const el = await mount(<CompactHint botId="bot-1" />)
  assert.equal(hint(el), null)
})

test('the hint is hidden when the bot is not primary, unsupported, working, compacting, or under the threshold', async () => {
  const cases: [Record<string, unknown>, Record<string, unknown> | null][] = [
    [bot({ primary: false }), run()],
    [bot({ kind: 'claude-api' }), run()],
    [bot(), run({ agent_status: 'working' })],
    [bot(), run({ compacting_since: '2026-12-05T01:00:00Z' })],
    [bot(), run({ status: { context_used_tokens: 331_000 } })],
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
  setBot(bot({ kind: 'codex' }), run({ status: null, prompt_cache: { context_used_tokens: 310_000, context_size: 1_000_000 } }))
  const requests: { method: string; path: string }[] = []
  mockApi({
    request: async (method: string, path: string) => {
      requests.push({ method, path })
      return { command: '/compact', kind: 'codex' }
    },
  } as never)
  const el = await mount(<CompactHint botId="bot-1" />)
  await act(() => click(button(el, '壓縮')!))
  assert.deepEqual(requests, [{ method: 'POST', path: '/bots/bot-1/compact' }])
  const sending = button(el, '壓縮中…')
  assert.ok(sending)
  assert.equal((sending as HTMLButtonElement).disabled, true)
})

test('✕ hides the hint for this bot until usage drops below the threshold, then it can show again', async () => {
  setBot(bot(), run())
  const el = await mount(<CompactHint botId="bot-1" />)
  await act(() => click(el.querySelector('.compact-hint-close')!))
  assert.equal(hint(el), null)
  assert.equal(globalThis.sessionStorage?.getItem('am.compactHint.dismissed:bot-1'), '1')
  await act(() => useStore.setState({ runs: { 'bot-1': run({ status: { context_used_tokens: 290_000 } }) } } as never))
  assert.equal(globalThis.sessionStorage?.getItem('am.compactHint.dismissed:bot-1'), null)
  await act(() => useStore.setState({ runs: { 'bot-1': run() } } as never))
  assert.ok(hint(el))
})
