import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { useState } from 'react'
import { act, click, mockApi, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import type { Bot } from '../api/types'
import { ActiveWorkers } from './ActiveWorkers'

before(setupDom)
afterEach(() => {
  localStorage.clear()
  return unmountAll()
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const ago = (min: number) => new Date(Date.now() - min * 60_000).toISOString()
const bot = (id: string, name: string, role: string | null = null) =>
  ({ id, name, project_id: 'p1', kind: 'claude', role, parent_bot_id: null, identity: null, model: null, effort: null, fast: false, needs_restart: false }) as unknown as Bot
const worker = (over: Record<string, unknown>) => ({
  id: 'r0',
  from_bot_id: 'm1',
  to_bot_id: 'w1',
  to_run_id: 'run1',
  to_turn_id: 'turn1',
  state: 'delivered',
  created_at: ago(60),
  work_started_at: ago(60),
  phase: 'running',
  title: '做事',
  cluster: null,
  origin_from_bot_id: null,
  followup: null,
  ...over,
})
const ITEMS = [
  worker({ id: 'r1', to_bot_id: 'w1', phase: 'running', title: '#2309 接著做你回報的兩個缺口', created_at: ago(52), work_started_at: ago(52) }),
  worker({ id: 'r2', to_bot_id: 'w2', phase: 'blocked', title: '確認 Mac 節點連線', created_at: ago(12), work_started_at: ago(12) }),
  worker({ id: 'r3', to_bot_id: 'w3', phase: 'queued', title: '#2308 驗收', cluster: 'haiku', work_started_at: null, created_at: ago(3) }),
]

function setup(options: { role?: string | null; items?: unknown[] | (() => Promise<unknown>); bots?: Bot[] } = {}) {
  const requests: string[] = []
  const bots = options.bots ?? [bot('m1', 'mgr', options.role === undefined ? 'manager' : options.role), bot('w1', 'hai-H-clau-2'), bot('w2', 'son-clau-1'), bot('w3', 'opu-clau-1')]
  useStore.setState({ bots, selectedBotId: 'm1', busy: {} } as never)
  mockApi({
    request: async (method: string, path: string) => {
      if (method === 'GET' && path.startsWith('/relay-requests')) {
        requests.push(path)
        const items = options.items ?? ITEMS
        return { requests: typeof items === 'function' ? await items() : items }
      }
      return null
    },
  } as never)
  return requests
}

const summary = (el: ParentNode) => el.querySelector('.aw-summary')?.textContent?.replace(/\s+/g, ' ').trim()

test('非管理者（專家、執行者）也列自己派出的工作', async () => {
  const requests = setup({ role: 'specialist' })
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  assert.ok(el.querySelector('.active-workers'))
  assert.equal(requests.length, 1)
  assert.equal(requests[0], '/relay-requests?from=m1&active=1')
})

test('非管理者沒有派出的工作時整列不出現', async () => {
  const requests = setup({ role: 'executor', items: [] })
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  assert.equal(el.querySelector('.active-workers'), null)
  assert.equal(requests.length, 1)
})

test('轉達鏈：別人轉派給我們派出的工作標「經 X 轉派」；自己派出、再往上轉的列不標', async () => {
  setup({
    role: 'specialist',
    items: [
      worker({ id: 'h1', from_bot_id: 'w2', origin_from_bot_id: 'm1', to_bot_id: 'w1', phase: 'running', title: '轉給 hai' }),
      worker({ id: 'h2', from_bot_id: 'm1', origin_from_bot_id: 'w2', to_bot_id: 'w3', phase: 'queued', cluster: null, work_started_at: null, title: '自己派的' }),
    ],
  })
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  await click(el.querySelector('.aw-summary')!)
  const rows = [...el.querySelectorAll<HTMLElement>('.aw-row')]
  assert.equal(rows[0].querySelector('.aw-via')?.textContent, '經 son-clau-1 轉派')
  assert.equal(rows[1].querySelector('.aw-via'), null)
})

test('沒有工作時整列不顯示，也不佔位', async () => {
  setup({ items: [] })
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  assert.equal(el.querySelector('.active-workers'), null)
  assert.equal(el.textContent, '')
})

test('收合列：使用中 N · 最久那顆的名字與時間；排隊與等回答數字也在收合列', async () => {
  setup()
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  assert.equal(summary(el), '▸ 使用中 2 · hai-H-clau-2 · 52 分 · 排隊 1 · 等回答 1', '群集排隊列不算使用中的 bot')
  assert.equal(el.querySelector('.aw-summary')?.getAttribute('aria-expanded'), 'false')
  assert.equal(el.querySelector('.aw-list'), null)
})

test('單顆工作：收合列只寫一顆的名字與時間', async () => {
  setup({ items: [worker({ id: 'only', to_bot_id: 'w1', phase: 'running', work_started_at: ago(52) })] })
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  assert.equal(summary(el), '▸ 使用中 1 · hai-H-clau-2 · 52 分')
})

test('展開：等回答 → 執行中（久的在前）→ 排隊中；群集排隊列寫群集名、不可點', async () => {
  setup({
    items: [
      worker({ id: 'a', to_bot_id: 'w1', phase: 'running', created_at: ago(5), work_started_at: ago(5) }),
      worker({ id: 'b', to_bot_id: 'w2', phase: 'running', created_at: ago(40), work_started_at: ago(40) }),
      worker({ id: 'c', to_bot_id: 'w3', phase: 'blocked', created_at: ago(8), work_started_at: ago(8) }),
      worker({ id: 'd', to_bot_id: 'w3', phase: 'queued', cluster: 'haiku', work_started_at: null, created_at: ago(1) }),
    ],
  })
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  await click(el.querySelector('.aw-summary')!)
  const rows = [...el.querySelectorAll<HTMLElement>('.aw-row')]
  assert.deepEqual(rows.map((r) => r.querySelector('.aw-phase')?.textContent), ['等回答', '執行中', '執行中', '排隊中'])
  assert.deepEqual(rows.map((r) => r.querySelector('.aw-name')?.textContent), ['opu-clau-1', 'son-clau-1', 'hai-H-clau-2', 'haiku 群集'])
  assert.equal(rows[3].querySelector('button'), null, '群集排隊列不可點')
  assert.equal(rows[0].querySelector('button')?.getAttribute('aria-label')?.includes('等回答'), true)
  assert.equal(el.querySelector('.aw-summary')?.getAttribute('aria-expanded'), 'true')
  assert.equal(localStorage.getItem('am-active-workers-collapsed'), '0')
})

test('收合列：最久的是群集排隊時，名字與分鐘仍取最老的 bot 區塊', async () => {
  setup({ items: [worker({ id: 'q', to_bot_id: 'w3', phase: 'queued', cluster: 'haiku', work_started_at: null, created_at: ago(90) }), ...ITEMS] })
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  assert.equal(summary(el), '▸ 使用中 2 · hai-H-clau-2 · 52 分 · 排隊 2 · 等回答 1')
  assert.doesNotMatch(summary(el) ?? '', /haiku 群集/)
})

test('長標題：完整句放在 title，列內截斷；超過 30 分時收合列的 title 也說得出來', async () => {
  const long = '#2310 管理者對話的使用中 worker 列，收合展開與排序都要照規格做完，另外還要補上長名稱的截斷檢查'
  setup({ items: [worker({ id: 'old', to_bot_id: 'w1', phase: 'running', title: long, work_started_at: ago(45) })] })
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  assert.match(el.querySelector('.aw-summary')?.getAttribute('title') ?? '', /已超過 30 分鐘/)
  await click(el.querySelector('.aw-summary')!)
  assert.equal(el.querySelector('.aw-title')?.getAttribute('title'), long)
})

test('點列＝跳到那顆 worker 的對話', async () => {
  setup()
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  await click(el.querySelector('.aw-summary')!)
  const jump = [...el.querySelectorAll<HTMLButtonElement>('.aw-jump')].find((b) => b.textContent?.includes('son-clau-1'))!
  await click(jump)
  assert.equal(useStore.getState().selectedBotId, 'w2')
})

test('超過 30 分：收合列與時間用警示色，aria 也說得出來', async () => {
  setup({ items: [worker({ id: 'old', to_bot_id: 'w1', phase: 'running', work_started_at: ago(45) })] })
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  assert.ok(el.querySelector('.aw-summary.aw-old'))
  await click(el.querySelector('.aw-summary')!)
  const row = el.querySelector<HTMLButtonElement>('.aw-jump')!
  assert.match(row.getAttribute('aria-label') ?? '', /已超過 30 分鐘/)
  assert.ok(el.querySelector('.aw-time.aw-old'))
})

test('收合狀態記在 localStorage，重新掛載後照記的顯示', async () => {
  setup()
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  await click(el.querySelector('.aw-summary')!)
  await unmountAll()
  const again = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  assert.equal(again.querySelector('.aw-summary')?.getAttribute('aria-expanded'), 'true')
})

test('載入失敗：保留上一次的資料；從沒成功過就不顯示', async () => {
  let fail = false
  setup({ items: async () => { if (fail) throw new Error('boom'); return ITEMS } })
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  fail = true
  await act(() => useStore.setState({ activeWorkersRev: 1 } as never))
  await settle(5)
  assert.ok(el.querySelector('.aw-summary'), '失敗後仍保留')
  await unmountAll()
  setup({ items: async () => { throw new Error('boom') } })
  const el2 = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  assert.equal(el2.querySelector('.active-workers'), null)
})

test('切換對話：舊的回應晚到也不蓋掉新對話的資料', async () => {
  let release!: (v: unknown) => void
  const slow = new Promise((resolve) => { release = resolve })
  const bots = [bot('m1', 'mgr-a', 'manager'), bot('m2', 'mgr-b', 'manager'), bot('w1', 'hai-H-clau-2'), bot('w2', 'son-clau-1')]
  useStore.setState({ bots, selectedBotId: 'm1', busy: {} } as never)
  mockApi({
    request: async (method: string, path: string) => {
      if (method === 'GET' && path.includes('from=m1')) return { requests: await slow.then(() => [worker({ id: 'old', from_bot_id: 'm1', to_bot_id: 'w1' })]) }
      if (method === 'GET' && path.includes('from=m2')) return { requests: [worker({ id: 'new', from_bot_id: 'm2', to_bot_id: 'w2', phase: 'blocked' })] }
      return null
    },
  } as never)
  function Switch() {
    const [id, setId] = useState('m1')
    return (
      <>
        <button type="button" onClick={() => setId('m2')}>switch</button>
        <ActiveWorkers botId={id} />
      </>
    )
  }
  const el = await mount(<Switch />)
  await settle(5)
  await click(el.querySelector('button')!)
  await settle(5)
  release(null)
  await settle(5)
  assert.match(el.textContent ?? '', /son-clau-1/)
  assert.doesNotMatch(el.textContent ?? '', /hai-H-clau-2/)
})

const bgRun = (over: Record<string, unknown> = {}) =>
  ({ id: 'run-bg', state: 'running', agent_status: 'idle', background_jobs: 1, background_since: ago(24), background_tasks: [{ id: 't1', type: 'shell', description: 'OPU 試算腳本' }], ...over }) as never

test('只有背景沒有 worker：執行者也列「背景」，摘要寫件數與時間', async () => {
  const requests = setup({ role: 'executor', items: [] })
  useStore.setState({ runs: { m1: bgRun() } } as never)
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  assert.match(summary(el) ?? '', /1 件 · 24 分/)
  await click(el.querySelector('.aw-summary')!)
  const row = el.querySelector<HTMLElement>('.aw-row.aw-bg')!
  assert.ok(row, '背景列')
  assert.match(row.textContent ?? '', /背景/)
  assert.match(row.textContent ?? '', /OPU 試算腳本/)
  assert.equal(requests.length, 1, '執行者也查自己派出的工作')
})

test('worker 有背景：列後面加「背景 N」，展開看到每件的 description', async () => {
  setup()
  useStore.setState({
    runs: {
      w1: bgRun({
        background_jobs: 2,
        background_since: ago(10),
        background_tasks: [
          { id: 'a', type: 'shell', description: '跑 A 腳本' },
          { id: 'b', type: 'shell', command: 'npm run watch' },
        ],
      }),
    },
  } as never)
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  assert.match(summary(el) ?? '', /背景 2/)
  await click(el.querySelector('.aw-summary')!)
  const row = [...el.querySelectorAll<HTMLElement>('.aw-row')].find((r) => r.querySelector('.aw-name')?.textContent === 'hai-H-clau-2')!
  assert.equal(row.querySelector('.aw-bgbadge')?.textContent?.replace(/\s+/g, ' ').trim(), '背景 2')
  const tasks = [...row.querySelectorAll('.aw-bg-task')].map((x) => x.textContent ?? '')
  assert.ok(tasks.some((x) => x.includes('跑 A 腳本')))
  assert.ok(tasks.some((x) => x.includes('npm run watch')), '沒有 description 才用 command')
})

test('背景超過 1 小時：標示可能卡住（警示樣式），收合列也用警示色', async () => {
  setup({ items: [] })
  useStore.setState({ runs: { m1: bgRun({ background_since: ago(75), background_stuck: true }) } } as never)
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  assert.ok(el.querySelector('.aw-summary.aw-old'))
  await click(el.querySelector('.aw-summary')!)
  const row = el.querySelector<HTMLElement>('.aw-row.aw-bg')!
  assert.ok(row.classList.contains('aw-stuck'))
  assert.match(row.textContent ?? '', /可能卡住/)
  assert.match(row.textContent ?? '', /1 小時 15 分/)
})

test('同顆 bot 執行中＋排隊中併成一塊：背景只算一次，排隊的列在小字行', async () => {
  setup({
    items: [
      worker({ id: 'r1', to_bot_id: 'w1', phase: 'running', title: '正在處理的第一個請求', created_at: ago(52), work_started_at: ago(52) }),
      worker({ id: 'r2', to_bot_id: 'w1', phase: 'queued', title: '排隊等它的第二個請求', state: 'pending', created_at: ago(3), work_started_at: null }),
    ],
  })
  useStore.setState({ runs: { w1: bgRun() } } as never)
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  assert.match(summary(el) ?? '', /使用中 1 · hai-H-clau-2 · 52 分 · 排隊 1 · 背景 1/, '收合列以 bot 計數，背景只算一份')
  await click(el.querySelector('.aw-summary')!)
  const rows = [...el.querySelectorAll<HTMLElement>('.aw-row')]
  assert.equal(rows.length, 1, '同一顆 bot 只有一列')
  assert.equal(rows[0].querySelectorAll('.aw-bgbadge').length, 1, '背景徽章只出現一次')
  assert.equal(rows[0].querySelectorAll('.aw-bg-task').length, 1, '背景清單只出現一次')
  const sub = rows[0].querySelector('.aw-sub')!
  assert.ok(sub, '排隊的請求是縮排小字行')
  assert.match(sub.textContent ?? '', /排隊/)
  assert.match(sub.textContent ?? '', /排隊等它的第二個請求/)
  assert.match(sub.textContent ?? '', /3 分/)
  const jump = rows[0].querySelector<HTMLButtonElement>('.aw-jump')!
  assert.match(jump.getAttribute('aria-label') ?? '', /排隊等它的第二個請求/, 'aria-label 也讀得到排隊的那筆')
  await click(jump)
  assert.equal(useStore.getState().selectedBotId, 'w1', '點整塊跳到那顆 bot')
})

test('同顆 bot 兩筆排隊：第一行是最久那筆，另一筆在小字行', async () => {
  setup({
    items: [
      worker({ id: 'q1', to_bot_id: 'w1', phase: 'queued', title: '先排的那一筆', state: 'pending', created_at: ago(20), work_started_at: null }),
      worker({ id: 'q2', to_bot_id: 'w1', phase: 'queued', title: '後排的那一筆', state: 'pending', created_at: ago(8), work_started_at: null }),
    ],
  })
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  assert.match(summary(el) ?? '', /使用中 1 · .* · 排隊 2/)
  await click(el.querySelector('.aw-summary')!)
  const rows = [...el.querySelectorAll<HTMLElement>('.aw-row')]
  assert.equal(rows.length, 1)
  assert.equal(rows[0].querySelector('.aw-phase')?.textContent, '排隊中')
  assert.equal(rows[0].querySelector('.aw-title')?.textContent, '先排的那一筆')
  assert.match(rows[0].querySelector('.aw-sub')?.textContent ?? '', /後排的那一筆/)
})

test('同顆 bot 等回答＋排隊：等回答當第一行，排隊的在小字行', async () => {
  setup({
    items: [
      worker({ id: 'b1', to_bot_id: 'w2', phase: 'blocked', title: '等回答的那一棒', created_at: ago(12), work_started_at: ago(12) }),
      worker({ id: 'q1', to_bot_id: 'w2', phase: 'queued', title: '它後面排的那一筆', state: 'pending', created_at: ago(4), work_started_at: null }),
    ],
  })
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  await click(el.querySelector('.aw-summary')!)
  const rows = [...el.querySelectorAll<HTMLElement>('.aw-row')]
  assert.equal(rows.length, 1)
  assert.equal(rows[0].querySelector('.aw-phase')?.textContent, '等回答')
  assert.match(rows[0].querySelector('.aw-sub')?.textContent ?? '', /排隊/)
  assert.match(rows[0].querySelector('.aw-sub')?.textContent ?? '', /它後面排的那一筆/)
})

test('只有群集排隊：收合列直接以「排隊 N」開頭，沒有使用中 0', async () => {
  setup({
    items: [
      worker({ id: 'c1', to_bot_id: 'w2', phase: 'queued', title: '群集的第一棒', state: 'pending', cluster: 'haiku', created_at: ago(9), work_started_at: null }),
      worker({ id: 'c2', to_bot_id: 'w3', phase: 'queued', title: '群集的第二棒', state: 'pending', cluster: 'haiku', created_at: ago(4), work_started_at: null }),
    ],
  })
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  assert.match(summary(el) ?? '', /^▸ 排隊 2 · haiku 群集 · 9 分$/, '只剩群集排隊時直接由排隊數開頭')
})

test('群集排隊列不顯示暫定 bot 的背景徽章與清單', async () => {
  setup({
    items: [
      worker({ id: 'c1', to_bot_id: 'w2', phase: 'queued', title: '群集排隊的那一棒', state: 'pending', cluster: 'haiku', created_at: ago(5), work_started_at: null }),
    ],
  })
  useStore.setState({ runs: { w2: bgRun() } } as never)
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  assert.ok(!summary(el)?.includes('背景'), '收合列背景不含群集暫定 bot')
  await click(el.querySelector('.aw-summary')!)
  const row = el.querySelector('.aw-row')!
  assert.equal(row.querySelector('.aw-bgbadge'), null, '沒有背景徽章')
  assert.equal(row.querySelector('.aw-bg-task'), null, '沒有背景清單')
})

test('轉派標記跟著每一行：排隊小字行也標，aria-label 也讀得到', async () => {
  setup({
    items: [
      worker({ id: 'r1', to_bot_id: 'w1', phase: 'running', title: '自己接的第一棒', created_at: ago(30), work_started_at: ago(30) }),
      worker({ id: 'r2', to_bot_id: 'w1', phase: 'queued', title: '轉手過來的排隊棒', state: 'pending', from_bot_id: 'w2', origin_from_bot_id: 'm1', created_at: ago(45), work_started_at: null }),
    ],
  })
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  await click(el.querySelector('.aw-summary')!)
  const row = el.querySelector<HTMLElement>('.aw-row')!
  const sub = row.querySelector('.aw-sub')!
  assert.match(sub.textContent ?? '', /經 son-clau-1 轉派/, '小字行帶轉派標記')
  const jump = row.querySelector<HTMLButtonElement>('.aw-jump')!
  assert.match(jump.getAttribute('aria-label') ?? '', /經 son-clau-1 轉派/, 'aria-label 含小字行的轉派')
})

test('小字行超過 30 分鐘：時間變警示色，aria-label 也有超過 30 分鐘', async () => {
  setup({
    items: [
      worker({ id: 'r1', to_bot_id: 'w1', phase: 'running', title: '剛起來在跑的', created_at: ago(5), work_started_at: ago(5) }),
      worker({ id: 'r2', to_bot_id: 'w1', phase: 'queued', title: '很久沒輪到的排隊棒', state: 'pending', created_at: ago(45), work_started_at: null }),
    ],
  })
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  await click(el.querySelector('.aw-summary')!)
  const row = el.querySelector<HTMLElement>('.aw-row')!
  const subTime = row.querySelector('.aw-sub .aw-time')!
  assert.ok(subTime.classList.contains('aw-old'), '小字行時間超過 30 分鐘是警示色')
  const jump = row.querySelector<HTMLButtonElement>('.aw-jump')!
  assert.match(jump.getAttribute('aria-label') ?? '', /已超過 30 分鐘/, 'aria-label 有超過 30 分鐘')
  assert.equal(row.querySelector('.aw-main .aw-time')?.classList.contains('aw-old'), false, '第一行還沒超過就不是警示色')
})

test('收合列名字與分鐘取最老的 bot 區塊，不取群集排隊列', async () => {
  setup({
    items: [
      worker({ id: 'r1', to_bot_id: 'w1', phase: 'running', title: '正在跑的那一棒', created_at: ago(10), work_started_at: ago(10) }),
      worker({ id: 'c1', to_bot_id: 'w3', phase: 'queued', title: '群集排隊的那一棒', state: 'pending', cluster: 'haiku', created_at: ago(40), work_started_at: null }),
    ],
  })
  const el = await mount(<ActiveWorkers botId="m1" />)
  await settle(5)
  assert.equal(summary(el), '▸ 使用中 1 · hai-H-clau-2 · 10 分 · 排隊 1', '名字與分鐘是 bot 的，不是最老的群集列')
})
