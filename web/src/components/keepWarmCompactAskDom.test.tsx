import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import type { FakeRequest } from '../testing/domHarness'
import { act, click, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { advanceMockTime, sharedMock, virtualMockTime } from '../testing/sharedMock'
import { resetStoreForTest, useStore } from '../store/store'
import { KeepWarmSkipButton } from './KeepWarmSkipButton'
import { keepWarmCompactAskTokens } from '../lib/keepWarmCompactAsk'

virtualMockTime()
afterEach(unmountAll)
before(setupDom)
after(async () => {
  await advanceMockTime(3000)
  resetStoreForTest()
  await teardownDom()
})

const mock = sharedMock
const btn = () => document.querySelector<HTMLButtonElement>('.keep-warm-skip-btn')
const dialog = () => document.querySelector<HTMLElement>('.confirm-dialog')
const dlgBtn = (text: string) => [...document.querySelectorAll<HTMLButtonElement>('.confirm-actions .btn')].find((b) => b.textContent === text)!

async function running(name: string): Promise<{ id: string; requests: FakeRequest[] }> {
  const requests = mockApi(mock)
  await useStore.getState().refreshState()
  const bot = useStore.getState().bots.find((b) => b.name === name)!
  if (useStore.getState().runs[bot.id]?.state !== 'running') {
    await mock.request('POST', `/bots/${bot.id}/start`)
    await advanceMockTime(3000)
    await until(async () => {
      await useStore.getState().refreshState()
      return useStore.getState().runs[bot.id]?.state === 'running'
    }, `${name} running`)
  }
  await mock.request('POST', `/bots/${bot.id}/keep-warm/skip`, { skip: false })
  await useStore.getState().refreshState()
  requests.length = 0
  return { id: bot.id, requests }
}

async function setup(tokens: number | null, ageMinutes: number | null) {
  const ctx = await running('am-claude')
  if (ageMinutes !== null) mock.setCacheAge(ctx.id, ageMinutes)
  await act(() => useStore.getState().refreshState())
  await act(() =>
    useStore.setState((s) => {
      const run = s.runs[ctx.id]!
      const pc = { ...(run.prompt_cache ?? {}), context_used_tokens: tokens, context_size: 1_000_000 } as never
      return { runs: { ...s.runs, [ctx.id]: { ...run, prompt_cache: pc, status: null as never } } }
    }),
  )
  return ctx
}

const calls = (requests: FakeRequest[], suffix: string) => requests.filter((r) => r.method === 'POST' && r.path.endsWith(suffix))

test('predicate: thresholds, cold and unknown', () => {
  const at = new Date(Date.now() - 60_000).toISOString()
  const base = { last_api_at: at, cache_ttl_secs: 3600 }
  const pc = (n: number | null) => ({ context_used_tokens: n }) as never
  assert.equal(keepWarmCompactAskTokens({ ...base, prompt_cache: pc(150_000) }, Date.now()), null)
  assert.equal(keepWarmCompactAskTokens({ ...base, prompt_cache: pc(150_001) }, Date.now()), 150_001)
  assert.equal(keepWarmCompactAskTokens({ ...base, prompt_cache: pc(null) }, Date.now()), null)
  assert.equal(keepWarmCompactAskTokens({ ...base, prompt_cache: pc(200_000) }, Date.now() + 2 * 3600_000), null)
  assert.equal(keepWarmCompactAskTokens({ prompt_cache: pc(200_000) }, Date.now()), null)
})

for (const [label, tokens, age] of [['<=150k', 150_000, 1], ['cold cache', 212_000, 90], ['unreadable context', null, 1]] as const) {
  test(`${label}: toggles silently without a dialog`, async () => {
    const { id, requests } = await setup(tokens, age)
    await mount(<KeepWarmSkipButton botId={id} />)
    await click(btn()!)
    await until(() => btn()?.getAttribute('aria-pressed') === 'true', 'on')
    assert.equal(dialog(), null)
    assert.deepEqual(calls(requests, '/compact'), [])
  })
}

test('>150k warm: dialog shows copy, below-threshold note; cancel changes nothing', async () => {
  const { id, requests } = await setup(212_000, 1)
  await mount(<KeepWarmSkipButton botId={id} />)
  await click(btn()!)
  await until(() => dialog() !== null, 'dialog')
  const text = dialog()!.textContent ?? ''
  assert.match(text, /am-claude/)
  assert.match(text, /212k/)
  assert.match(text, /快取還是熱的/)
  assert.match(text, /低於預先整理門檻/)
  await click(dlgBtn('取消'))
  await until(() => dialog() === null, 'closed')
  assert.deepEqual(requests.filter((r) => r.method !== 'GET'), [])
  assert.equal(btn()!.getAttribute('aria-pressed'), 'false')
})

test('>=332k warm: no below-threshold note', async () => {
  const { id } = await setup(340_000, 1)
  await mount(<KeepWarmSkipButton botId={id} />)
  await click(btn()!)
  await until(() => dialog() !== null, 'dialog')
  assert.doesNotMatch(dialog()!.textContent ?? '', /低於預先整理門檻/)
})

test('不壓縮: skip on only', async () => {
  const { id, requests } = await setup(212_000, 1)
  await mount(<KeepWarmSkipButton botId={id} />)
  await click(btn()!)
  await until(() => dialog() !== null, 'dialog')
  await click(dlgBtn('不壓縮'))
  await until(() => btn()?.getAttribute('aria-pressed') === 'true', 'on')
  assert.deepEqual(calls(requests, '/keep-warm/skip').map((r) => r.body), [{ skip: true }])
  assert.deepEqual(calls(requests, '/compact'), [])
  assert.equal(dialog(), null)
})

test('立即壓縮: skip on then compact; turning off never asks', async () => {
  const { id, requests } = await setup(212_000, 1)
  await mount(<KeepWarmSkipButton botId={id} />)
  await click(btn()!)
  await until(() => dialog() !== null, 'dialog')
  await click(dlgBtn('立即壓縮'))
  await until(() => calls(requests, '/compact').length === 1, 'compact sent')
  await until(() => dialog() === null, 'closed')
  assert.deepEqual(calls(requests, '/keep-warm/skip').map((r) => r.body), [{ skip: true }])
  assert.equal(useStore.getState().runs[id]?.keep_warm_skip, true)
  const order = requests.filter((r) => r.path.endsWith('/keep-warm/skip') || r.path.endsWith('/compact')).map((r) => r.path.split('/').pop())
  assert.deepEqual(order, ['skip', 'compact'])

  await click(btn()!)
  await until(() => btn()?.getAttribute('aria-pressed') === 'false', 'off')
  assert.equal(dialog(), null)
})

test('立即壓縮: compact failure notifies the refusal', async () => {
  const { id } = await setup(212_000, 1)
  const realCompact = mock.request.bind(mock)
  const original = mock.request
  mock.request = (async (method: Parameters<typeof mock.request>[0], path: string, body?: unknown) => {
    if (path.endsWith('/compact')) throw Object.assign(new Error('x'), { status: 409, body: { reason: 'busy' } })
    return realCompact(method, path, body)
  }) as typeof mock.request
  const kinds: string[] = []
  const realNotify = useStore.getState().notify
  useStore.setState({ notify: ((kind: string, ...rest: unknown[]) => (kinds.push(kind), (realNotify as (...a: unknown[]) => unknown)(kind, ...rest))) as typeof realNotify })
  try {
    await mount(<KeepWarmSkipButton botId={id} />)
    await click(btn()!)
    await until(() => dialog() !== null, 'dialog')
    await click(dlgBtn('立即壓縮'))
    await until(() => dialog() === null, 'closed')
    assert.ok(kinds.includes('error'))
  } finally {
    mock.request = original
    useStore.setState({ notify: realNotify })
  }
})

test('advisor in work mode >150k warm: opens dialog and skips + compacts', async () => {
  const requests = mockApi(mock)
  await useStore.getState().refreshState()
  const adv = useStore.getState().bots.find((b) => b.name === 'expert-adv')!
  await mock.request('PUT', `/projects/${adv.project_id}/work-mode`, { work_mode: true })
  try {
    if (useStore.getState().runs[adv.id]?.state !== 'running') {
      await mock.request('POST', `/bots/${adv.id}/start`)
      await advanceMockTime(3000)
      await until(async () => {
        await useStore.getState().refreshState()
        return useStore.getState().runs[adv.id]?.state === 'running'
      }, 'expert-adv running')
    }
    await mock.request('POST', `/bots/${adv.id}/keep-warm/skip`, { skip: false })
    mock.setCacheAge(adv.id, 1)
    await act(() => useStore.getState().refreshState())
    await act(() =>
      useStore.setState((s) => {
        const run = s.runs[adv.id]!
        const pc = { ...(run.prompt_cache ?? {}), context_used_tokens: 220_000, context_size: 400_000 } as never
        return { runs: { ...s.runs, [adv.id]: { ...run, prompt_cache: pc, status: null as never } } }
      }),
    )
    requests.length = 0
    await mount(<KeepWarmSkipButton botId={adv.id} />)
    await click(btn()!)
    await until(() => dialog() !== null, 'advisor dialog')
    const text = dialog()!.textContent ?? ''
    assert.match(text, /expert-adv/)
    assert.match(text, /220k/)
    await click(dlgBtn('立即壓縮'))
    await until(() => calls(requests, '/compact').length === 1, 'advisor compact sent')
    await until(() => dialog() === null, 'advisor dialog closed')
    assert.deepEqual(calls(requests, '/keep-warm/skip').map((r) => r.body), [{ skip: true }])
    assert.equal(useStore.getState().runs[adv.id]?.keep_warm_skip, true)
  } finally {
    await mock.request('POST', `/bots/${adv.id}/keep-warm/skip`, { skip: false }).catch(() => {})
    await mock.request('PUT', `/projects/${adv.project_id}/work-mode`, { work_mode: false })
    await useStore.getState().refreshState()
  }
})
