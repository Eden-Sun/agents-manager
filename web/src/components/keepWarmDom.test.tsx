import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import type { FakeRequest } from '../testing/domHarness'
import type { Bot, Project } from '../api/types'
import { act, click, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { advanceMockTime, sharedMock, virtualMockTime } from '../testing/sharedMock'
import { resetStoreForTest, useStore } from '../store/store'
import { ChatPanel } from './ChatPanel'
import { KeepWarmSkipButton } from './KeepWarmSkipButton'
import { UnreadChip } from './UnreadChip'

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
const chip = (id: string) => document.querySelector<HTMLElement>(`.unread-chip[data-bot-id="${id}"]`)

async function running(name: string): Promise<{ id: string; requests: FakeRequest[] }> {
  const requests = mockApi(mock)
  await useStore.getState().refreshState()
  const bot = useStore.getState().bots.find((b) => b.name === name)!
  assert.ok(bot, `mock 要有 ${name}`)
  if (useStore.getState().runs[bot.id]?.state !== 'running') {
    await mock.request('POST', `/bots/${bot.id}/start`)
    await advanceMockTime(3000)
    await until(async () => {
      await useStore.getState().refreshState()
      return useStore.getState().runs[bot.id]?.state === 'running'
    }, `${name} running`)
  }
  requests.length = 0
  return { id: bot.id, requests }
}

const smallContext = (id: string) =>
  act(() =>
    useStore.setState((s) => {
      const run = s.runs[id]!
      return { runs: { ...s.runs, [id]: { ...run, prompt_cache: { ...(run.prompt_cache ?? {}), context_used_tokens: 100_000 } as never, status: null as never } } }
    }),
  )

const skipBodies = (requests: FakeRequest[]) => requests.filter((r) => r.method === 'POST' && r.path.endsWith('/keep-warm/skip')).map((r) => r.body)

test('「不用保溫」：主力 claude 顯示目前狀態、按一下開、再按一下取消', async () => {
  const { id, requests } = await running('am-claude')
  await smallContext(id)
  const realNotify = useStore.getState().notify
  const notices: string[] = []
  useStore.setState({ notify: ((kind: string, ...rest: unknown[]) => (notices.push(kind), (realNotify as (...a: unknown[]) => unknown)(kind, ...rest))) as typeof realNotify })
  await mount(<KeepWarmSkipButton botId={id} />)
  assert.equal(btn()!.textContent, '不用保溫')
  assert.equal(btn()!.getAttribute('aria-pressed'), 'false')

  await click(btn()!)
  await until(() => btn()?.getAttribute('aria-pressed') === 'true', '開著')
  assert.equal(btn()!.textContent, '不保溫中・取消', '文字講出目前狀態，不只靠顏色')
  assert.ok(btn()!.classList.contains('on'))
  assert.deepEqual(skipBodies(requests), [{ skip: true }])
  assert.equal(useStore.getState().runs[id]?.keep_warm_skip, true)

  await click(btn()!)
  await until(() => btn()?.getAttribute('aria-pressed') === 'false', '已取消')
  assert.equal(btn()!.textContent, '不用保溫')
  assert.deepEqual(skipBodies(requests), [{ skip: true }, { skip: false }])
  assert.equal(useStore.getState().runs[id]?.keep_warm_skip, false)
  useStore.setState({ notify: realNotify })
  assert.deepEqual(notices, [], '切換成功不跳 toast')
})

test('「不用保溫」：沒釘成主力就不畫；daemon 對非主力回 400 not_primary', async () => {
  const { id } = await running('am-claude')
  await mock.request('PATCH', `/bots/${id}`, { primary: false })
  await useStore.getState().refreshState()
  await mount(<KeepWarmSkipButton botId={id} />)
  assert.equal(btn(), null, '沒釘成主力就沒有這顆鈕')
  await assert.rejects(mock.request('POST', `/bots/${id}/keep-warm/skip`, { skip: true }), (e: { status?: number; body?: { error?: string } }) => e.status === 400 && e.body?.error === 'not_primary')
  await mock.request('PATCH', `/bots/${id}`, { primary: true })
})

for (const [name, touch] of [['am-claude', false], ['am-claude', true], ['am-codex', false]] as const) {
  test(`保溫按鈕（${name}、touch=${touch}）：跟隨 ♨，停止與取消仍切換 skip`, async () => {
    const { id, requests } = await running(name)
    await smallContext(id)
    await mount(<KeepWarmSkipButton botId={id} touch={touch} />)
    await mount(<UnreadChip />)
    assert.equal(btn()!.textContent, '不用保溫')

    mock.simulateKeepWarmReply(id)
    await act(() => useStore.getState().refreshState())
    assert.ok(chip(id)!.querySelector('.unread-chip-warm'))
    assert.equal(btn()!.textContent, '保溫中・停止保溫')
    assert.match(btn()!.title, /保溫回覆已到、快取仍熱/)
    assert.equal(btn()!.getAttribute('aria-pressed'), 'false', 'aria-pressed 仍代表停用保溫')

    await smallContext(id)
    await click(btn()!)
    await until(() => btn()?.getAttribute('aria-pressed') === 'true', '停止保溫')
    assert.equal(btn()!.textContent, '不保溫中・取消', '停用文案優先於仍在的保溫回覆')
    await click(btn()!)
    await until(() => btn()?.getAttribute('aria-pressed') === 'false', '取消停止')
    assert.equal(btn()!.textContent, '保溫中・停止保溫')
    assert.deepEqual(skipBodies(requests), [{ skip: true }, { skip: false }])

    mock.setCacheAge(id, 65)
    await act(() => useStore.getState().refreshState())
    assert.equal(chip(id)!.querySelector('.unread-chip-warm'), null)
    assert.equal(btn()!.textContent, '不用保溫', '過 TTL 後不再顯示保溫中')

    mock.simulateKeepWarmReply(id)
    await act(() => useStore.getState().refreshState())
    assert.equal(btn()!.textContent, '保溫中・停止保溫')
    await mock.request('POST', `/bots/${id}/prompt`, { text: '新活動', client_request_id: `warm-button-${id}-${touch}` })
    await act(() => useStore.getState().refreshState())
    assert.equal(btn()!.textContent, '不用保溫', '新 prompt 清除 ♨ 時同步回復')
    await advanceMockTime(3000)
    await until(async () => {
      await act(() => useStore.getState().refreshState())
      return useStore.getState().runs[id]?.agent_status === 'idle'
    }, '新活動回合完成，不留給下一個測試')
  })
}

test('保溫按鈕：沒有 run 廣播時也在 TTL 到期後更新', async () => {
  const { id } = await running('am-claude')
  const realNow = Date.now
  const realInterval = window.setInterval
  const original = useStore.getState().runs[id]!
  const ticks: (() => void)[] = []
  window.setInterval = ((fn: () => void, ms: number) => {
    if (ms === 15_000) ticks.push(fn)
    return realInterval(fn, ms)
  }) as typeof window.setInterval
  try {
    const at = new Date().toISOString()
    await act(() => useStore.setState((s) => ({ runs: { ...s.runs, [id]: { ...original, keep_warm_replied_at: at, cache_kept_warm_at: at } } })))
    await mount(<KeepWarmSkipButton botId={id} />)
    assert.equal(btn()!.textContent, '保溫中・停止保溫')
    assert.ok(ticks.length > 0)
    const later = realNow() + 65 * 60_000
    Date.now = () => later
    await act(() => ticks.forEach((tick) => tick()))
    assert.equal(btn()!.textContent, '不用保溫')
  } finally {
    Date.now = realNow
    window.setInterval = realInterval
    await act(() => useStore.setState((s) => ({ runs: { ...s.runs, [id]: original } })))
  }
})

test('保溫回覆：TTL 內帶 ♨ 提示、過 TTL 消失、送 prompt 立即消失', async () => {
  const { id } = await running('am-claude')
  await act(() => useStore.getState().refreshState())
  await act(() => useStore.setState({ botUnread: {}, selectedBotId: null }))
  await mount(<UnreadChip />)
  assert.ok(chip(id), '主力一定有晶片')
  assert.ok(!chip(id)!.classList.contains('keep-warm-replied'), '一開始沒提示')

  mock.simulateKeepWarmReply(id)
  await act(() => useStore.getState().refreshState())
  await until(() => chip(id)!.classList.contains('keep-warm-replied'), '保溫後 TTL 內晶片標記 keep-warm-replied')
  assert.ok(chip(id)!.querySelector('.unread-chip-warm'), '帶有小 ♨ 記號')
  assert.match(chip(id)!.querySelector('.sr-only')!.textContent ?? '', /保溫回覆已到/)
  assert.equal(chip(id)!.classList.contains('unread'), false, '保溫回覆不亮未讀')
  assert.equal(useStore.getState().botUnread[id] ?? 0, 0)
  assert.ok(![...chip(id)!.classList].some((c) => c === 'unread' || c === 'needs-reply'))

  mock.setCacheAge(id, 65)
  await act(() => useStore.getState().refreshState())
  await until(() => !chip(id)!.classList.contains('keep-warm-replied'), '過 TTL 後提示消失')
  assert.equal(chip(id)!.querySelector('.unread-chip-warm'), null, '過 TTL 後 ♨ 消失')

  mock.simulateKeepWarmReply(id)
  await act(() => useStore.getState().refreshState())
  await until(() => chip(id)!.classList.contains('keep-warm-replied'), '再次保溫後帶有提示')
  assert.ok(chip(id)!.querySelector('.unread-chip-warm'), '再次保溫後有 ♨')

  await mock.request('POST', `/bots/${id}/prompt`, { text: '真的 prompt', client_request_id: `real-${Date.now()}` })
  await act(() => useStore.getState().refreshState())
  await until(() => !chip(id)!.classList.contains('keep-warm-replied'), '送 prompt 後提示立即恢復')
  assert.equal(chip(id)!.querySelector('.unread-chip-warm'), null, '送 prompt 後 ♨ 消失')
})

test('冰凍：按了「不用保溫」的主力晶片畫雪花圖示，取消後消失', async () => {
  const { id } = await running('am-claude')
  await act(() => useStore.getState().refreshState())
  await act(() => useStore.setState({ botUnread: {}, selectedBotId: null }))
  await mount(<UnreadChip />)
  assert.equal(chip(id)!.querySelector('.frozen-badge'), null, '一開始沒有雪花')

  await mock.request('POST', `/bots/${id}/keep-warm/skip`, { skip: true })
  await act(() => useStore.getState().refreshState())
  await until(() => chip(id)!.querySelector('.frozen-badge') !== null, '按了不用保溫就畫雪花')
  assert.ok(chip(id)!.querySelector('.frozen-badge svg'), '用 inline SVG，不用 emoji（#1180）')
  assert.equal(chip(id)!.querySelector('.frozen-badge')!.getAttribute('aria-hidden'), 'true', '文字在 tooltip 與 sr-only')
  assert.match(chip(id)!.title, /不保溫：cache 到期前會自動壓縮（context 夠大時）/)
  assert.match(chip(id)!.querySelector('.sr-only')!.textContent ?? '', /（不保溫）/)
  assert.equal(chip(id)!.querySelector('.unread-chip-warm'), null, '冰凍跟 ♨ 是不同的記號')

  await mock.request('POST', `/bots/${id}/keep-warm/skip`, { skip: false })
  await act(() => useStore.getState().refreshState())
  await until(() => chip(id)!.querySelector('.frozen-badge') === null, '取消後雪花消失')
})

function asPhone(): () => void {
  const original = window.matchMedia
  window.matchMedia = ((q: string) => ({ matches: q.includes('max-width: 640px'), media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
  return () => (window.matchMedia = original)
}

test('手機版：context popup 裡主力也有「不用保溫」', async () => {
  const restore = asPhone()
  try {
    const { id } = await running('am-claude')
    await act(() => useStore.setState({ selectedBotId: id }))
    await mount(<ChatPanel onOpenSidebar={() => {}} />)
    await click(document.querySelector<HTMLButtonElement>('.mobile-git-info')!)
    await until(() => document.querySelector('.mobile-context-panel') !== null, '彈窗開了')
    await until(() => document.querySelector('.mobile-context-panel .keep-warm-skip-btn') !== null, 'popup 裡有不用保溫')
  } finally {
    restore()
  }
})


test('自動保溫次數：非釘選執行中的 claude 顯示「保溫剩 x/y 次」與「不用保溫」；停止後都不畫', async () => {
  const bot = { id: 'kwb', name: 'kw-rounds', project_id: 'kwp', kind: 'claude', role: 'executor', primary: false, managed_by: 'user', runtime_override: { keep_warm_rounds: 3 }, keep_warm_rounds_max: 3, keep_warm_rounds_left: 2 } as unknown as Bot
  const project = { id: 'kwp', label: 'p', path: '/p', host: 'local', mode: 'parent_child', work_mode: false, role_policy: {}, workspace_id: null, github: null, created_at: '' } as unknown as Project
  useStore.setState({ bots: [bot], projects: [project], runs: { kwb: { id: 'r', bot_id: 'kwb', state: 'running', keep_warm_skip: false } as never } } as never)
  await mount(<KeepWarmSkipButton botId="kwb" />)
  assert.equal(document.querySelector('.keep-warm-rounds-left')?.textContent, '保溫剩 2/3 次')
  assert.ok(btn())
  await act(async () => useStore.setState({ runs: { kwb: { id: 'r', bot_id: 'kwb', state: 'stopped', keep_warm_skip: false } as never } } as never))
  await act(async () => {})
  assert.equal(btn(), null)
  assert.equal(document.querySelector('.keep-warm-rounds-left'), null)
})

test('「不用保溫」被 daemon 拒（not_primary）：錯誤說明含一般模式的自動保溫', async () => {
  const { id } = await running('am-claude')
  await mock.request('PATCH', `/bots/${id}`, { primary: false })
  await useStore.getState().refreshState()
  useStore.setState((s) => ({ bots: s.bots.map((b) => (b.id === id ? { ...b, keep_warm_rounds_max: 3, keep_warm_rounds_left: 3 } : b)) }))
  await smallContext(id)
  const realNotify = useStore.getState().notify
  const messages: string[] = []
  useStore.setState({ notify: ((kind: string, ...rest: unknown[]) => (messages.push(String(rest[0])), (realNotify as (...a: unknown[]) => unknown)(kind, ...rest))) as typeof realNotify })
  await mount(<KeepWarmSkipButton botId={id} />)
  await click(btn()!)
  await act(async () => {})
  assert.ok(messages.some((m) => m.includes('一般模式中開了自動保溫')), `實際訊息：${messages.join(' | ')}`)
  await mock.request('PATCH', `/bots/${id}`, { primary: true })
})

test('自動保溫次數：muse-claude 不支援（沒有 cache TTL），設了次數也不畫「不用保溫」，daemon 回 not_primary', async () => {
  const { id } = await running('am-muse-claude')
  await mock.request('PATCH', `/bots/${id}`, { runtime_override: { keep_warm_rounds: 3 } })
  await useStore.getState().refreshState()
  await mount(<KeepWarmSkipButton botId={id} />)
  assert.equal(btn(), null)
  await assert.rejects(mock.request('POST', `/bots/${id}/keep-warm/skip`, { skip: true }), (e: { status?: number; body?: { error?: string } }) => e.status === 400 && e.body?.error === 'not_primary')
  await mock.request('PATCH', `/bots/${id}`, { runtime_override: null })
})
