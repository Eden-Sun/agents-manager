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

function phoneWindow(): () => void {
  const original = window.matchMedia
  window.matchMedia = ((q: string) => ({ matches: q.includes('max-width: 640px') || q.includes('max-width: 720px'), media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
  return () => (window.matchMedia = original)
}

function setPinned(ids: string[]) {
  useStore.setState({
    projects: [project('p1')],
    bots: ids.map((id, i) => ({ ...bot(id), primary: true, primary_position: i })),
    runs: Object.fromEntries(ids.map((id) => [id, run(id)])),
    hosts: [], botOrder: {}, projectOrder: [], botUnread: {}, hiddenBotIds: [], connected: true, defaultConnected: true, socket: 'open',
    selectedBotId: null, selectedProjectId: null, supervisorProjectId: null, sidePanes: {}, unownedPanes: [],
  } as never)
}

test('手機（≤640px）：主力 bot 排成 4 欄 grid、有排數把手，不畫單行橫捲', async () => {
  const restore = phoneWindow()
  try {
    setPinned(['b1', 'b2', 'b3', 'b4', 'b5'])
    await mount(<UnreadChip />)
    await settle()
    assert.ok(document.querySelector('.unread-pin-grid'), '主力區是 grid')
    assert.equal(document.querySelectorAll('.unread-pin-grid .unread-chip').length, 5, '五顆都在 grid 裡')
    assert.ok(document.querySelector('.pin-rows-handle'), '有排數把手')
  } finally {
    restore()
  }
})

test('手機（≤640px）：主力超過 12 顆時第 12 格是 +N，把手照常在', async () => {
  const restore = phoneWindow()
  try {
    setPinned(Array.from({ length: 13 }, (_, i) => `b${i + 1}`))
    await mount(<UnreadChip />)
    await settle()
    const more = document.querySelector<HTMLElement>('.unread-pin-grid .pin-more')
    assert.ok(more, '超過 12 顆要有 +N')
    assert.equal(more.textContent?.trim(), '+2', '13 顆收合時藏 2 顆')
    assert.ok(document.querySelector('.pin-rows-handle'), '有排數把手')
  } finally {
    restore()
  }
})

test('641–720px：主力區仍是 grid（桌面與平板不變）', async () => {
  const restore = narrowWindow()
  try {
    setPinned(['b1', 'b2', 'b3'])
    await mount(<UnreadChip />)
    await settle()
    assert.ok(document.querySelector('.unread-pin-grid'), '仍是 grid')
  } finally {
    restore()
  }
})
