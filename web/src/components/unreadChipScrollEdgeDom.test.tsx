import test, { after, afterEach, before, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, fakeApi, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { UnreadChip } from './UnreadChip'

afterEach(unmountAll)
before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

function narrowWindow(): () => void {
  const original = window.matchMedia
  window.matchMedia = ((q: string) => ({ matches: q.includes('max-width: 720px'), media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
  return () => (window.matchMedia = original)
}

const project = (id: string) => ({ id, label: `proj-${id}`, path: `/${id}`, host: 'local' })
const bot = (id: string) => ({
  id, name: `bot-${id}`, project_id: 'p1', kind: 'claude', identity: null, model: null, effort: null, args: [], env: {},
  autostart: false, inject_hooks: true, auto_approve: false, managed_by: 'user', parent_bot_id: null, primary: false, primary_position: 0, cwd: null,
})
const run = (botId: string) =>
  ({ id: `run-${botId}`, bot_id: botId, state: 'running', agent_status: 'working', workspace_id: null, pane_id: null, started_at: new Date().toISOString() }) as never

function setBots(ids: string[]) {
  useStore.setState({
    projects: [project('p1')],
    bots: ids.map(bot),
    runs: Object.fromEntries(ids.map((id) => [id, run(id)])),
    hosts: [], botOrder: {}, projectOrder: [], botUnread: {}, hiddenBotIds: [], connected: true, defaultConnected: true, socket: 'open',
    selectedBotId: null, selectedProjectId: null, supervisorProjectId: null, sidePanes: {}, unownedPanes: [],
  } as never)
}

function stubBar(): HTMLElement {
  const bar = document.querySelector<HTMLElement>('.unread-bar')!
  Object.defineProperty(bar, 'scrollWidth', { configurable: true, get: () => bar.querySelectorAll('.unread-chip').length * 100 })
  Object.defineProperty(bar, 'clientWidth', { configurable: true, get: () => 300 })
  return bar
}

beforeEach(() => {
  fakeApi()
})

test('手機單行橫捲：內容從沒溢出變成溢出（晶片增加）時，右邊的 ▸ 要出現，不必等使用者捲動', async () => {
  const restore = narrowWindow()
  try {
    setBots(['b1', 'b2'])
    await mount(<UnreadChip />)
    await settle()
    stubBar()
    await act(async () => {
      document.querySelector<HTMLElement>('.unread-bar')!.dispatchEvent(new Event('scroll'))
    })
    assert.equal(document.querySelector('.unread-bar-arrow.right'), null, '兩顆塞得下，沒有 ▸')

    setBots(['b1', 'b2', 'b3', 'b4', 'b5'])
    await settle()
    assert.ok(document.querySelectorAll('.unread-chip').length >= 5, '五顆都畫出來')
    assert.ok(document.querySelector('.unread-bar-arrow.right'), '五顆（500px）超過 300px，右邊要有 ▸')
  } finally {
    restore()
  }
})

const PHONE_N = 14
const phoneBot = (i: number) => ({
  id: `pb${i}`, name: `pinned-${i}`, project_id: 'p1', kind: 'claude', identity: null, model: null, effort: null, args: [], env: {},
  autostart: false, inject_hooks: true, auto_approve: false, managed_by: 'user', parent_bot_id: null, primary: true, primary_position: i + 1, cwd: null,
})

function seedPhone(selectedBotId: string | null, bots = Array.from({ length: PHONE_N }, (_, i) => phoneBot(i))) {
  useStore.setState({
    projects: [{ id: 'p1', label: 'proj', path: '/p1', host: 'local' }],
    bots,
    runs: {}, botOrder: {}, projectOrder: [], botUnread: {}, hiddenBotIds: [], connected: true, defaultConnected: true, socket: 'open',
    selectedBotId, selectedProjectId: null, supervisorProjectId: null, sidePanes: {}, unownedPanes: [],
  } as never)
}

function phoneMatchMedia(width: number): () => void {
  const original = window.matchMedia
  window.matchMedia = ((query: string) => {
    const maxM = query.match(/max-width:\s*(\d+)px/)
    const minM = query.match(/min-width:\s*(\d+)px/)
    const matches = (maxM ? width <= Number(maxM[1]) : true) && (minM ? width >= Number(minM[1]) : true)
    return { matches, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent() { return false } } as MediaQueryList
  }) as typeof window.matchMedia
  return () => (window.matchMedia = original)
}

function stubPhoneLayout(): () => void {
  const saved = {
    offsetLeft: Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'offsetLeft'),
    offsetWidth: Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'offsetWidth'),
    clientWidth: Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'clientWidth'),
  }
  const indexIn = (el: HTMLElement) => (el.parentElement ? [...el.parentElement.children].indexOf(el) : 0)
  Object.defineProperty(HTMLElement.prototype, 'offsetLeft', { configurable: true, get(this: HTMLElement) { return this.classList.contains('unread-chip') ? indexIn(this) * 100 : 0 } })
  Object.defineProperty(HTMLElement.prototype, 'offsetWidth', { configurable: true, get(this: HTMLElement) { return this.classList.contains('unread-chip') ? 96 : 0 } })
  Object.defineProperty(HTMLElement.prototype, 'clientWidth', { configurable: true, get(this: HTMLElement) { return this.classList.contains('unread-bar') ? 300 : 0 } })
  return () => {
    for (const k of ['offsetLeft', 'offsetWidth', 'clientWidth'] as const) {
      const d = saved[k]
      if (d) Object.defineProperty(HTMLElement.prototype, k, d)
      else delete (HTMLElement.prototype as unknown as Record<string, unknown>)[k]
    }
  }
}

test('手機（≤640px）：主力 bot 全部排成一列橫捲，不畫 grid、不畫 +N 與排數把手，12 顆以上也一樣', async () => {
  const restore = phoneMatchMedia(390)
  try {
    seedPhone(null)
    await mount(<UnreadChip />)
    await settle()
    assert.equal(document.querySelector('.unread-pin-grid'), null, '不再畫 4 欄 grid')
    assert.equal(document.querySelector('.pin-more'), null, '不再有 +N 格')
    assert.equal(document.querySelector('.pin-rows-handle'), null, '不再有排數把手')
    const rows = document.querySelectorAll('.unread-bar-wrap.row')
    assert.equal(rows.length, 1)
    const bar = rows[0].querySelector<HTMLElement>('.unread-bar')!
    assert.equal(bar.getAttribute('aria-label'), '主力 bot')
    assert.equal(bar.querySelectorAll('.unread-chip.pinned').length, PHONE_N, '每顆主力都在同一列裡')
  } finally {
    restore()
  }
})

test('手機：選到的主力 bot 會自動捲進畫面（靠右的那顆也一樣）', async () => {
  const restore = phoneMatchMedia(390)
  const restoreLayout = stubPhoneLayout()
  try {
    seedPhone('pb12')
    await mount(<UnreadChip />)
    await settle()
    const bar = document.querySelector<HTMLElement>('.unread-bar[aria-label="主力 bot"]')!
    assert.equal(bar.scrollLeft, 12 * 100 - (300 - 96) / 2, '選到的那顆捲到中間')
  } finally {
    restoreLayout()
    restore()
  }
})

test('手機：主力列與「在跑或剛完成」列各自一列，前後分開', async () => {
  const restore = phoneMatchMedia(390)
  try {
    seedPhone(null, Array.from({ length: PHONE_N }, (_, i) => (i === 0 ? { ...phoneBot(0), primary: false } : phoneBot(i))))
    useStore.setState({ botUnread: { pb0: 2 } } as never)
    await mount(<UnreadChip />)
    await settle()
    const rows = [...document.querySelectorAll<HTMLElement>('.unread-bar-wrap.row')]
    assert.equal(rows.length, 2)
    assert.equal(rows[0].querySelector('.unread-bar')?.getAttribute('aria-label'), '主力 bot')
    assert.equal(rows[1].querySelector('.unread-bar')?.getAttribute('aria-label'), '在跑或剛完成的 bot')
  } finally {
    restore()
  }
})

test('641–720px：主力區仍是 grid（桌面與平板不變）', async () => {
  const restore = phoneMatchMedia(700)
  try {
    seedPhone(null)
    await mount(<UnreadChip />)
    await settle()
    assert.ok(document.querySelector('.unread-pin-grid'), '仍是 grid')
    assert.ok(document.querySelector('.pin-more'), '超過一排的 +N 仍在')
  } finally {
    restore()
  }
})
