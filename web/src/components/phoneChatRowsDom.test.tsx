import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { act, click, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { toRun } from '../api/normalize'
import { phoneKbFit } from '../hooks/usePhoneKbFit'
import { ChatPanel } from './ChatPanel'

let realMatchMedia: typeof window.matchMedia
const realFetch = globalThis.fetch

function installMatchMedia(width: number) {
  window.matchMedia = ((query: string) => {
    const maxM = query.match(/max-width:\s*(\d+)px/)
    const minM = query.match(/min-width:\s*(\d+)px/)
    const landscape = query.includes('max-height')
    const matches = (landscape ? width === 844 : true) && (maxM ? width <= Number(maxM[1]) : true) && (minM ? width >= Number(minM[1]) : true)
    return { matches, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent() { return false } } as MediaQueryList
  }) as typeof window.matchMedia
}

before(async () => {
  await setupDom()
  realMatchMedia = window.matchMedia
})
afterEach(async () => {
  await unmountAll()
  localStorage.clear()
  resetStoreForTest()
  window.matchMedia = realMatchMedia
  globalThis.fetch = realFetch
})
after(teardownDom)

const ago = (min: number) => new Date(Date.now() - min * 60_000).toISOString()

function seed({ status = 'working', delivery = 'ok', draft = '' }: { status?: string; delivery?: string; draft?: string } = {}) {
  const bot = (id: string, name: string) => ({ id, name, project_id: 'p1', kind: 'claude', identity: null, model: null, effort: null, args: [], env: {}, autostart: false, phone: null })
  useStore.setState({
    connected: true,
    defaultConnected: true,
    selectedBotId: 'b1',
    bots: [bot('b1', 'lead'), bot('w1', 'neo-1')],
    projects: [{ id: 'p1', path: '/tmp/rows', host: 'local' }],
    runs: { b1: { ...toRun({ id: 'r1', bot_id: 'b1', state: 'running', agent_status: status, pane_id: 'w1:p1' }), send_now_supported: true } },
    turns: { b1: { t1: { id: 't1', run_id: 'r1', status: 'in_flight', delivery, created_at: ago(1) } } },
    drafts: { 'bot:b1': draft },
    messages: { b1: [] },
  } as never)
  const outbox = { dir: '/x', reason: null, ttl_secs: 3600, kept: false, files: [{ name: 'a.txt', size: 1, modified: 9, remaining_secs: 3500 }, { name: 'b.txt', size: 1, modified: 9, remaining_secs: 3500 }] }
  mockApi({
    request: async (method: string, path: string) => {
      if (method === 'GET' && path.startsWith('/relay-requests')) {
        const base = { from_bot_id: 'b1', state: 'pending', title: 'x', created_at: ago(9.5), work_started_at: ago(9.5) }
        return { requests: [{ ...base, id: 'q1', to_bot_id: 'w1', phase: 'running', cluster: null }, { ...base, id: 'q2', to_bot_id: 'w1', phase: 'queued', cluster: 'son' }] }
      }
      return path.endsWith('/outbox') ? outbox : null
    },
  } as never)
}

const row = () => document.querySelector<HTMLElement>('.bot-composer > .phone-dock-row')
const unlock = (root: ParentNode) => [...root.querySelectorAll<HTMLButtonElement>('button')].find((b) => b.textContent === '解除卡對話')

async function open(width: number) {
  installMatchMedia(width)
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await until(() => document.querySelector('.active-workers') !== null && document.querySelector('.phone-outbox') !== null, '使用中與檔案都載入')
}

test('手機直向：使用中、bot 給的檔案、解除卡對話同一列，件數排最前，各開各的清單', async () => {
  seed()
  await open(390)
  const r = row()!
  assert.deepEqual([...r.children].map((c) => c.classList[0]), ['active-workers', 'phone-outbox', 'composer-lock'])
  assert.equal(document.querySelectorAll('.active-workers').length, 1)
  assert.equal(document.querySelectorAll('.phone-outbox').length, 1)
  assert.equal(document.querySelectorAll('.composer-lock').length, 1)
  assert.equal(r.querySelector('.aw-summary-text')?.textContent, '使用中 1 · 排隊 1 · 9 分 · neo-1')
  assert.equal(r.querySelector('.phone-outbox-n')?.textContent, '2')
  assert.equal(r.querySelector('.phone-outbox-title')?.textContent, 'bot 給的檔案（2）', '完整名稱留給讀屏')
  assert.equal(r.querySelector('.composer-lock > span')?.textContent, '執行中 · 送出排隊')
  assert.ok(unlock(r))
  await click(r.querySelector('.aw-summary')!)
  assert.ok(r.querySelector('.aw-list'))
  assert.equal(r.querySelector('.phone-outbox-body'), null)
  await click(r.querySelector('.phone-outbox-bar')!)
  assert.ok(r.querySelector('.phone-outbox-body'))
})

test('手機直向：有草稿時「插隊」類按鈕跟著解除卡對話，不另佔一行', async () => {
  seed({ draft: '補一句' })
  await open(390)
  assert.ok(row()!.querySelectorAll('.composer-lock .mini-btn').length >= 2)
  assert.equal(document.querySelectorAll('.composer-lock').length, 1)
})

test('手機直向等回答：解除卡對話仍在共用列', async () => {
  seed({ status: 'blocked' })
  await open(390)
  assert.ok(unlock(row()!))
})

test('手機直向送達不明：原因文字與按鈕維持自己一行，不藏字', async () => {
  seed({ delivery: 'unknown', status: 'idle' })
  await open(390)
  assert.equal(row()!.querySelector('.composer-lock'), null)
  const lock = document.querySelector('.composer-extras > .composer-lock')
  assert.ok(lock?.querySelector('span')?.textContent)
  assert.ok(unlock(lock!))
})

test('手機橫向不變：沒有共用列，使用中在輸入區外、檔案列與鎖列各自一行', async () => {
  seed()
  await open(844)
  assert.equal(row(), null)
  assert.ok(document.querySelector('.chat > .active-workers'))
  assert.equal(document.querySelector('.aw-summary-text')?.textContent, '使用中 1 · neo-1 · 9 分 · 排隊 1')
  assert.ok(document.querySelector('.composer-extras > .phone-outbox'))
  assert.equal(document.querySelector('.phone-outbox-n'), null)
  assert.ok(unlock(document.querySelector('.composer-extras > .composer-lock:not(.in-row)')!))
})

test('桌面不變：沒有共用列，使用中在輸入區外', async () => {
  seed()
  installMatchMedia(1280)
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await until(() => document.querySelector('.chat > .active-workers') !== null, '使用中載入')
  assert.equal(document.querySelector('.phone-dock-row'), null)
  assert.ok(document.querySelector('.bot-composer > .composer-lock:not(.in-row)'))
})

const notice = (id: string, queue_class: string) => ({ [id]: { id, run_id: 'r1', status: 'queued', awaitsIdle: true, queue_class, queueClass: queue_class, delivery: null, created_at: ago(1) } })
const withNotices = (extra: object) => useStore.setState((s) => ({
  turns: { b1: { ...s.turns.b1, ...extra } },
  messages: { b1: [{ id: 'm9', turn_id: 'n1', role: 'user', content: '完整的通知內容', created_at: ago(1), source: 'web', bot_id: 'b1', conversation_id: 'c', attachments: [] }] },
}) as never)
const bell = () => document.querySelector<HTMLButtonElement>('.queued-bell')

test('排隊中的通知縮成共用列的鈴鐺：點開看全文與說明，再點收起，沒有通知就沒有鈴鐺', async () => {
  seed()
  await open(390)
  assert.equal(bell(), null)
  await act(async () => withNotices(notice('n1', 'daemon')))
  assert.equal(document.querySelector('.composer-queued-notice'), null)
  assert.equal(bell()!.parentElement!.parentElement, row())
  assert.equal(bell()!.textContent, '1')
  assert.equal(bell()!.title, '1 則系統通知在排隊，會在你的訊息之後送')
  assert.equal(bell()!.getAttribute('aria-label'), bell()!.title)
  await click(bell()!)
  const panel = document.getElementById(bell()!.getAttribute('aria-controls')!)!
  assert.match(panel.textContent!, /1 則系統通知在排隊.*完整的通知內容/)
  assert.equal(panel.querySelector('button'), null)
  await act(async () => withNotices(notice('n2', 'relay')))
  assert.equal([...document.querySelectorAll('.queued-bell-panel button')].filter((b) => b.textContent === '撤回').length, 1)
  await click(bell()!)
  assert.equal(document.querySelector('.queued-bell-panel'), null)
  await act(async () => withNotices(Object.assign({}, ...Array.from({ length: 100 }, (_, i) => notice(`x${i}`, 'daemon')))))
  assert.equal(bell()!.textContent, '99+')
})

test('鈴鐺清單：點外面或 Escape 收起，點清單裡面與撤回不收', async () => {
  seed()
  withNotices({ ...notice('n1', 'relay'), ...notice('n2', 'daemon') })
  await open(390)
  const panel = () => document.querySelector<HTMLElement>('.queued-bell-panel')
  const press = (el: Element) => act(async () => { el.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true })) })
  await click(bell()!)
  await press(panel()!.querySelector('.composer-queued-notice-text')!)
  await press(panel()!.querySelector('button')!)
  assert.ok(panel())
  for (const outside of ['.msg-list-wrap', '.composer-box textarea']) {
    await press(document.querySelector(outside)!)
    assert.equal(panel(), null, outside)
    await click(bell()!)
    assert.ok(panel())
  }
  await press(bell()!)
  await click(bell()!)
  assert.equal(panel(), null)
  await click(bell()!)
  await act(async () => { document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true })) })
  assert.equal(panel(), null)
  assert.equal(document.activeElement, bell())
})

test('手機橫向鈴鐺在輸入框工具列；桌機維持原本一行', async () => {
  seed()
  withNotices(notice('n1', 'daemon'))
  await open(844)
  assert.ok(bell()!.closest('.composer-box'))
  await unmountAll()
  installMatchMedia(1440)
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await until(() => document.querySelector('.composer-queued-notice') !== null, '桌機那一行')
  assert.equal(bell(), null)
  assert.match(document.querySelector('.composer-queued-notice')!.textContent!, /展開另有 1 則通知排隊，會在你的訊息之後送/)
})

test('鍵盤打開：先保輸入框，再保整列，訊息行最後；都放不下時收起整列，連輸入框都不夠才收分頁列', () => {
  const base = { tabs: 79, tabsHidden: false, others: 0, pad: 12, box: 102, row: 37 }
  assert.deepEqual(phoneKbFit({ ...base, chat: 151 }), { hideTabs: false, showCall: true, showRow: true, showTrack: false })
  assert.equal(phoneKbFit({ ...base, chat: 229 }).showTrack, true)
  assert.equal(phoneKbFit({ ...base, chat: 228 }).showTrack, false)
  assert.deepEqual(phoneKbFit({ ...base, chat: 150 }), { hideTabs: false, showCall: true, showRow: false, showTrack: false })
  assert.deepEqual(phoneKbFit({ ...base, chat: 113 }), { hideTabs: true, showCall: true, showRow: true, showTrack: false })
  assert.deepEqual(phoneKbFit({ ...base, chat: 113 + 79, tabsHidden: true }), { hideTabs: true, showCall: true, showRow: true, showTrack: false }, '收起分頁列後判斷不來回跳')
  assert.deepEqual(phoneKbFit({ ...base, chat: 114 + 79, tabsHidden: true }), { hideTabs: false, showCall: true, showRow: false, showTrack: false })
})

test('鍵盤打開又在通話：輸入框 → 通話列 → 共用列 → 兩行訊息', () => {
  const base = { tabs: 79, tabsHidden: false, others: 0, pad: 12, box: 102, row: 37, call: 52 }
  assert.deepEqual(phoneKbFit({ ...base, chat: 203 }), { hideTabs: false, showCall: true, showRow: true, showTrack: false })
  assert.deepEqual(phoneKbFit({ ...base, chat: 202 }), { hideTabs: false, showCall: true, showRow: false, showTrack: false })
  assert.deepEqual(phoneKbFit({ ...base, chat: 165 }), { hideTabs: false, showCall: false, showRow: false, showTrack: false })
})

test('鍵盤打開時點檔案列：先收鍵盤再展開清單', async () => {
  seed()
  await open(390)
  const input = document.querySelector<HTMLTextAreaElement>('.bot-composer textarea')!
  input.focus()
  document.documentElement.dataset.kbOpen = '1'
  try {
    await click(row()!.querySelector('.phone-outbox-bar')!)
    assert.notEqual(document.activeElement, input)
    assert.ok(row()!.querySelector('.phone-outbox-body'))
  } finally {
    delete document.documentElement.dataset.kbOpen
  }
})

test('樣式只在手機直向生效；暫存區一列、× 觸控區不縮、鍵盤打開留兩行訊息', () => {
  const css = readFileSync(new URL('./phoneChatRows.css', import.meta.url), 'utf8')
  assert.equal(css.match(/@media/g)?.length, 1)
  assert.ok(css.startsWith('@media (width <= 640px) and (not ((height <= 500px) and (width >= 500px) and (pointer: coarse))) {'))
  const rule = (sel: string) => {
    const i = css.indexOf(`  ${sel} {`)
    assert.ok(i >= 0, sel)
    return css.slice(i, css.indexOf('}', i))
  }
  assert.match(rule('.app > .shelf.open.has-items > .shelf-body'), /grid-template:\s*34px 22px/)
  assert.doesNotMatch(rule('.app > .shelf.open.has-items .shelf-card-x'), /width|height/)
  assert.match(rule(":root[data-kb-open='1'] .chat:not(:has(> .blocked)) > .msg-list-wrap"), /flex:\s*1 1 78px/)
  assert.match(rule(":root[data-kb-open='1'] .bot-composer[data-kb-row='off'] > .phone-dock-row"), /margin-inline:\s*0/)
  assert.match(rule(":root[data-kb-open='1'] .chat > .chat-dock"), /flex-shrink:\s*1000/)
  assert.match(rule('.bot-composer .phone-dock-row > .composer-lock.in-row'), /flex:\s*0 0 auto/)
})
