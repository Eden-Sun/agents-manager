import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mockApi, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import type { Bot, LedgerItem, Message } from '../api/types'
import { TrackingBar } from './TrackingBar'
import { readFileSync } from 'node:fs'

before(setupDom)
afterEach(unmountAll)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const item = (over: Partial<LedgerItem>): LedgerItem => ({
  id: 'li1',
  code: 'L1',
  code_no: 1,
  project_id: 'p1',
  source_message_id: 'msg_1',
  ordinal: 0,
  title: '第一件',
  status: 'untriaged',
  owner_bot_id: 'b1',
  deliverable: '',
  next_step: '',
  wait_for: null,
  due_at: null,
  merged_into_id: null,
  close_reason: null,
  version: 1,
  updated_at: '2026-11-21T00:00:00Z',
  ...over,
})

const OPEN: LedgerItem[] = [
  item({ id: 'li2', code: 'L2', code_no: 2, status: 'following', title: '把檢查腳本改成 60 秒', next_step: '等 CI', updated_at: '2026-11-21T03:00:00Z' }),
  item({ id: 'li1', code: 'L1', code_no: 1, status: 'untriaged', title: '請查 CI 紅的原因' }),
  item({ id: 'li3', code: 'L3', code_no: 3, status: 'clarifying', title: '確認 Mac 節點連線', source_message_id: 'msg_2', version: 2 }),
]

const bot = { id: 'b1', name: 'agy-bot', project_id: 'p1', kind: 'agy', model: null, effort: null, fast: false, identity: null, needs_restart: false } as unknown as Bot
const message = (id: string, content: string): Message =>
  ({ id, bot_id: 'b1', role: 'user', content, conversation_id: 'c', turn_id: null, source: 'web', incomplete: false, group_id: null, attachments: [], created_at: '2026-11-21T02:30:00Z' }) as unknown as Message

function setup(open: LedgerItem[] = OPEN) {
  const requests: { method: string; path: string; body: unknown }[] = []
  useStore.setState({ bots: [bot], busy: {}, messages: { b1: [message('msg_1', '第一則'), message('msg_2', '第二則')] } } as never)
  mockApi({
    request: async (method: string, path: string, body?: unknown) => {
      requests.push({ method, path, body })
      if (method === 'GET' && path.includes('/ledger?status=open')) return { items: open }
      if (method === 'PATCH') return { ...open[0], version: open[0].version + 1, status: 'cancelled' }
      return null
    },
  } as never)
  return requests
}

const btn = (root: ParentNode, text: string) => [...root.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent?.trim() === text)!

test('沒有未結事項：整列不出現', async () => {
  setup([])
  const el = await mount(<TrackingBar botId="b1" onJump={() => true} />)
  assert.equal(el.querySelector('.track-bar'), null)
})

test('摘要：追蹤中 N 項；有待驗收／需要你回覆才加上對應數字', async () => {
  setup()
  const el = await mount(<TrackingBar botId="b1" onJump={() => true} />)
  assert.equal(el.querySelector('.track-summary')?.textContent?.trim(), '📋 追蹤中 3 項・需要你回覆 1')
  setup(OPEN.filter((it) => it.status !== 'clarifying'))
  const el2 = await mount(<TrackingBar botId="b1" onJump={() => true} />)
  assert.equal(el2.querySelector('.track-summary')?.textContent?.trim(), '📋 追蹤中 2 項')
})

test('收合：變成單行的「追蹤中」小鈕；再點展開回來', async () => {
  setup()
  const el = await mount(<TrackingBar botId="b1" onJump={() => true} />)
  await click(el.querySelector('.track-collapse')!)
  assert.ok(el.querySelector('.track-pill'), '收合後只剩 pill')
  assert.equal(el.querySelector('.track-summary'), null)
  await click(el.querySelector('.track-pill')!)
  assert.ok(el.querySelector('.track-summary'), '展開回來')
})

test('面板排序：需要你回覆 → 已加入追蹤 → 進行中；每項有短碼、標題、白話狀態、下一步與訊息時間', async () => {
  setup()
  const el = await mount(<TrackingBar botId="b1" onJump={() => true} />)
  await click(el.querySelector('.track-summary')!)
  const rows = [...el.querySelectorAll<HTMLElement>('.ledger-row')]
  assert.deepEqual(rows.map((r) => r.querySelector('.ledger-code')?.textContent), ['L3', 'L1', 'L2'])
  assert.match(rows[0].querySelector('.ledger-chip')?.textContent ?? '', /需要你回覆/)
  assert.match(rows[1].querySelector('.ledger-chip')?.textContent ?? '', /已加入追蹤/)
  assert.match(rows[2].textContent ?? '', /下一步：等 CI/)
  assert.match(rows[2].textContent ?? '', /訊息時間：/)
})

test('點項目＝捲到來源訊息（onJump 收到來源訊息 id），成功後面板收起', async () => {
  setup()
  const jumped: string[] = []
  const el = await mount(<TrackingBar botId="b1" onJump={(id) => (jumped.push(id), true)} />)
  await click(el.querySelector('.track-summary')!)
  await click(el.querySelectorAll<HTMLElement>('.ledger-row')[2].querySelector('.track-jump')!)
  assert.deepEqual(jumped, ['msg_1'], 'L2 來自 msg_1')
  assert.equal(el.querySelector('[role="dialog"]'), null)
})

test('來源訊息不在已載入範圍：不收起，顯示提示', async () => {
  setup()
  const el = await mount(<TrackingBar botId="b1" onJump={() => false} />)
  await click(el.querySelector('.track-summary')!)
  await click(el.querySelectorAll<HTMLElement>('.ledger-row')[0].querySelector('.track-jump')!)
  assert.ok(el.querySelector('[role="dialog"]'), '面板還開著')
  assert.match(el.querySelector('.track-hint')?.textContent ?? '', /還沒載入/)
})

test('「⋯」→「不用做了」：PATCH op=cancel 帶 expected_version，然後重抓', async () => {
  const requests = setup()
  const el = await mount(<TrackingBar botId="b1" onJump={() => true} />)
  await click(el.querySelector('.track-summary')!)
  await click(el.querySelectorAll<HTMLElement>('.ledger-row')[0].querySelector('.ledger-more')!)
  const pair = el.querySelectorAll<HTMLElement>('.ledger-row')[0].querySelectorAll('.ledger-awaiting-btns button')
  assert.deepEqual([...pair].map((b) => b.textContent), ['已經好了', '不用做了'], '左 已經好了、右 不用做了，與待驗收的完成／不知道同一組按鈕')
  assert.equal(pair[0].className, 'ledger-awaiting-done')
  assert.equal(pair[1].className, 'ledger-awaiting-notsure')
  assert.equal(el.querySelectorAll('.ledger-row')[0].querySelector('[role="group"]')?.getAttribute('aria-label'), '更多操作')
  assert.equal(el.querySelector('.ledger-menu'), null, '沒有灰色選單框')
  await click(btn(el, '不用做了'))
  const patch = requests.find((r) => r.method === 'PATCH')!
  assert.match(patch.path, /\/ledger\/li3$/)
  assert.deepEqual(patch.body, { op: 'cancel', expected_version: 2, close_reason: 'cancelled by user' })
  assert.ok(requests.filter((r) => r.method === 'GET').length >= 2, '操作後重抓列表')
})

test('操作成功但之後重抓列表失敗：不報「帳本操作失敗」', async () => {
  useStore.setState({ bots: [bot], busy: {}, notices: [], messages: { b1: [message('msg_1', '第一則'), message('msg_2', '第二則')] } } as never)
  let patched = false
  mockApi({
    request: async (method: string, path: string) => {
      if (method === 'PATCH') {
        patched = true
        return { ...OPEN[0], version: 3, status: 'cancelled' }
      }
      if (method === 'GET' && path.includes('/ledger?status=open')) {
        if (patched) throw new Error('timeout')
        return { items: OPEN }
      }
      return null
    },
  } as never)
  const el = await mount(<TrackingBar botId="b1" onJump={() => true} />)
  await click(el.querySelector('.track-summary')!)
  await click(el.querySelectorAll<HTMLElement>('.ledger-row')[0].querySelector('.ledger-more')!)
  await click(btn(el, '不用做了'))
  assert.equal(patched, true)
  assert.deepEqual(useStore.getState().notices.filter((n) => n.kind === 'error'), [])
})

test('ledger_updated（任何變動）到達就重抓 status=open', async () => {
  const requests = setup()
  await mount(<TrackingBar botId="b1" onJump={() => true} />)
  const before = requests.filter((r) => r.method === 'GET').length
  await act(() => useStore.setState((s) => ({ ledgerAnyRev: s.ledgerAnyRev + 1 })) as never)
  await new Promise((r) => setTimeout(r, 10))
  assert.equal(requests.filter((r) => r.method === 'GET').length, before + 1)
})

test('待驗收（answered）排最前面，並有完成／不知道按鈕；摘要列出待你驗收數', async () => {
  const requests = setup([...OPEN, item({ id: 'lA', code: 'L9', code_no: 9, status: 'answered', title: '已交件的事', deliverable: '改好了 CI', source_message_id: 'msg_1' })])
  const el = await mount(<TrackingBar botId="b1" onJump={() => true} />)
  assert.equal(el.querySelector('.track-summary')?.textContent?.trim(), '📋 追蹤中 4 項・待你驗收 1・需要你回覆 1')
  await click(el.querySelector('.track-summary')!)
  const rows = [...el.querySelectorAll<HTMLElement>('.ledger-row')]
  assert.equal(rows[0].querySelector('.ledger-code')?.textContent, 'L9')
  assert.match(rows[0].textContent ?? '', /改好了 CI/)
  await click(btn(rows[0], '完成'))
  const patch = requests.find((r) => r.method === 'PATCH')!
  assert.match(patch.path, /\/ledger\/lA$/)
  assert.deepEqual(patch.body, { op: 'update', expected_version: 1, status: 'done' })
})

test('待驗收依部署狀態分兩種標籤：pending 等待部署、live 已部署待驗收', async () => {
  setup([
    item({ id: 'lP', code: 'L8', code_no: 8, status: 'answered', title: '已推未部署', deliverable: 'abc1234', deploy_state: 'pending' }),
    item({ id: 'lL', code: 'L7', code_no: 7, status: 'answered', title: '已部署', deliverable: 'def5678', deploy_state: 'live' }),
  ])
  const el = await mount(<TrackingBar botId="b1" onJump={() => true} />)
  await click(el.querySelector('.track-summary')!)
  const chips = [...el.querySelectorAll<HTMLElement>('.ledger-chip')].map((c) => c.textContent ?? '')
  assert.ok(chips.includes('等待部署'), JSON.stringify(chips))
  assert.ok(chips.includes('已部署待驗收'), JSON.stringify(chips))
})

const trackingBarCss = readFileSync(new URL('./trackingBar.css', import.meta.url), 'utf8')

test('手機（≤640px）追蹤列收成約 25px：行高 22px、摘要列與收合鈕同高，不裁字', () => {
  const m = trackingBarCss.match(/@media \(max-width: 640px\)\s*\{([\s\S]*?)\n\}/)
  assert.ok(m, '要有 ≤640px 的追蹤列區塊')
  assert.match(m[1], /\.track-line\s*\{\s*min-height:\s*22px;\s*\}/)
  assert.match(m[1], /\.track-summary\s*\{\s*padding:\s*1px 10px;\s*\}/)
  assert.match(m[1], /\.track-collapse\s*\{\s*min-height:\s*22px;\s*\}/)
})

test('追蹤列的 ≤600px 內距與新增的 ≤640px 區塊並存，桌機（>640px）不受影響', () => {
  assert.match(trackingBarCss, /@media \(max-width: 600px\)\s*\{\s*\.track-bar\s*\{\s*padding:\s*2px 8px 0;/)
  assert.doesNotMatch(trackingBarCss, /@media \(min-width: 641px\)[^}]*\.track-line/)
})
