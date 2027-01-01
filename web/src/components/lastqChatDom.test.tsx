import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, fakeApi, mount, settle, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { toRun } from '../api/normalize'
import { ChatPanel } from './ChatPanel'

const CONTENT_H = 10000
const VIEW_H = 500
const geo = new WeakMap<Element, number>()
let contentH = CONTENT_H
const maxTop = () => contentH - VIEW_H

let realMatchMedia: typeof window.matchMedia
let realResizeObserver: unknown
const GEOMETRY_KEYS = ['scrollHeight', 'clientHeight', 'scrollTop'] as const
let realGeometry = new Map<string, PropertyDescriptor | undefined>()
const callbacks = new Set<() => void>()

function installMatchMedia(width: number) {
  window.matchMedia = ((query: string) => {
    const maxM = query.match(/max-width:\s*(\d+)px/)
    const minM = query.match(/min-width:\s*(\d+)px/)
    const matches = (maxM ? width <= Number(maxM[1]) : true) && (minM ? width >= Number(minM[1]) : true)
    return { matches, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent() { return false } } as MediaQueryList
  }) as typeof window.matchMedia
}

class FakeResizeObserver {
  private readonly cb: () => void
  constructor(cb: () => void) {
    this.cb = cb
  }
  observe() {
    callbacks.add(this.cb)
  }
  unobserve() {}
  disconnect() {
    callbacks.delete(this.cb)
  }
}

function installGeometry() {
  for (const k of GEOMETRY_KEYS) realGeometry.set(k, Object.getOwnPropertyDescriptor(HTMLElement.prototype, k))
  Object.defineProperty(HTMLElement.prototype, 'scrollHeight', { configurable: true, get: () => contentH })
  Object.defineProperty(HTMLElement.prototype, 'clientHeight', { configurable: true, get: () => VIEW_H })
  Object.defineProperty(HTMLElement.prototype, 'scrollTop', {
    configurable: true,
    get(this: Element) {
      return geo.get(this) ?? 0
    },
    set(this: Element, v: number) {
      geo.set(this, Math.max(0, Math.min(Number(v), maxTop())))
    },
  })
}

function restoreGeometry() {
  for (const [k, d] of realGeometry) {
    if (d) Object.defineProperty(HTMLElement.prototype, k, d)
    else delete (HTMLElement.prototype as unknown as Record<string, unknown>)[k]
  }
  realGeometry = new Map()
}

function flushResizeObservers() {
  for (const cb of [...callbacks]) cb()
}

before(async () => {
  await setupDom()
  realMatchMedia = window.matchMedia
  realResizeObserver = globalThis.ResizeObserver
})

afterEach(async () => {
  await unmountAll()
  resetStoreForTest()
  window.matchMedia = realMatchMedia
  globalThis.ResizeObserver = realResizeObserver as typeof ResizeObserver
  callbacks.clear()
  contentH = CONTENT_H
  restoreGeometry()
})

after(teardownDom)

const iso = (i: number) => new Date(Date.UTC(2026, 11, 31, 0, 0, i)).toISOString()

function msg(id: string, botId: string, role: 'user' | 'assistant', turnId: string, content: string, i: number) {
  return {
    id,
    conversation_id: `c-${botId}`,
    turn_id: turnId,
    bot_id: botId,
    role,
    content,
    source: 'web',
    incomplete: false,
    group_id: null,
    attachments: [],
    relay_from: null,
    terminal_snapshot: null,
    created_at: iso(i),
  }
}

function longHistory(botId: string) {
  const out = []
  for (let i = 0; i < 30; i++) {
    out.push(msg(`${botId}-f${i}-u`, botId, 'user', `${botId}-tf${i}`, `舊問題 ${i}`, i * 2))
    out.push(msg(`${botId}-f${i}-a`, botId, 'assistant', `${botId}-tf${i}`, `舊回答 ${i}`, i * 2 + 1))
  }
  out.push(msg(`${botId}-ask`, botId, 'user', `${botId}-t1`, `${botId} 的提問：這回合要問的很長很長的內容`, 100))
  out.push(msg(`${botId}-ans`, botId, 'assistant', `${botId}-t1`, `${botId} 的回答`, 101))
  return out
}

function seed(selected: string) {
  fakeApi(() => undefined)
  const bots = ['b1', 'b2'].map((id) => ({
    id,
    name: id,
    project_id: 'p1',
    kind: 'claude',
    identity: null,
    model: null,
    effort: null,
    args: [],
    env: {},
    autostart: false,
    voiceCall: null,
  }))
  const turns = Object.fromEntries(
    ['b1', 'b2'].map((botId) => [
      botId,
      {
        [`${botId}-tf0`]: { id: `${botId}-tf0`, run_id: `r-${botId}`, status: 'completed', created_at: iso(0), delivery: 'ok' },
        [`${botId}-t1`]: { id: `${botId}-t1`, run_id: `r-${botId}`, status: 'completed', created_at: iso(100), delivery: 'ok' },
      },
    ]),
  )
  useStore.setState({
    connected: true,
    defaultConnected: true,
    selectedBotId: selected,
    bots,
    projects: [{ id: 'p1', path: '/tmp/lastq-chat', host: 'local' }],
    runs: Object.fromEntries(['b1', 'b2'].map((id) => [id, toRun({ id: `r-${id}`, bot_id: id, state: 'running', agent_status: 'idle', pane_id: 'w1:p1' })])),
    turns,
    drafts: {},
    messages: { b1: longHistory('b1'), b2: longHistory('b2') },
    loadedBots: { b1: true, b2: true },
  } as never)
}

const lastqs = () => document.querySelectorAll<HTMLElement>('.lastq')
const body = () => document.querySelector<HTMLButtonElement>('.lastq-body')!
const msgList = () => document.querySelector<HTMLElement>('.msg-list')!

test('手機：提問浮窗掛在輸入列上方的 .lastq-host 裡，不在訊息列裡', async () => {
  installMatchMedia(390)
  seed('b1')
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await settle(20)
  assert.equal(lastqs().length, 1, '只畫一顆浮窗')
  assert.ok(document.querySelector('.lastq-host .lastq'), '在 .lastq-host 內')
  assert.equal(document.querySelector('.msg-list .lastq'), null, '不在訊息列內')
  assert.match(body().textContent ?? '', /b1 的提問/)
})

test('貼底時點展開的提問再點一下捲到那則，訊息列的貼底釘住不會把跳轉蓋掉', async () => {
  installMatchMedia(390)
  installGeometry()
  globalThis.ResizeObserver = FakeResizeObserver as unknown as typeof ResizeObserver
  seed('b1')
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await settle(20)
  const list = msgList()
  assert.equal(list.scrollTop, maxTop(), '進來時貼在底部')
  const target = document.querySelector<HTMLElement>('[data-msg-id="b1-ask"]')!
  assert.ok(target, '提問那則在訊息列裡')
  const topInContent = 3000
  target.getBoundingClientRect = () => ({ top: topInContent - maxTop(), bottom: topInContent - maxTop() + 40, left: 0, right: 0, width: 0, height: 40, x: 0, y: 0, toJSON() {} }) as DOMRect
  await click(body())
  await settle(20)
  assert.equal(lastqs()[0]?.classList.contains('open'), true, '第一下展開')
  await click(body())
  await settle(20)
  assert.equal(lastqs()[0]?.classList.contains('open') ?? false, false, '第二下收起浮窗')
  flushResizeObservers()
  await settle(20)
  assert.equal(list.scrollTop, topInContent - 72, '跳到那則，沒被貼底釘回底部')
})

async function jumpFromBar(topInContent: number) {
  installMatchMedia(1440)
  installGeometry()
  seed('b1')
  fakeApi((req) => (req.path.includes('/ledger?status=open')
    ? { items: [{ id: 'li1', code: 'L1', code_no: 1, project_id: 'p1', source_message_id: 'b1-ask', ordinal: 0, title: '追蹤項', status: 'following', version: 1, updated_at: iso(0) }] }
    : undefined))
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await until(() => document.querySelector('.track-summary') !== null, '追蹤列出現')
  const list = msgList()
  assert.equal(list.scrollTop, maxTop(), '進來時貼在底部')
  list.scrollTo = ((o: ScrollToOptions) => {
    const from = list.scrollTop
    list.scrollTop = o.top ?? 0
    if (list.scrollTop !== from) list.dispatchEvent(new Event('scroll', { bubbles: true }))
  }) as typeof list.scrollTo
  const target = document.querySelector<HTMLElement>('[data-msg-id="b1-ask"]')!
  target.getBoundingClientRect = () => ({ top: topInContent - list.scrollTop, bottom: topInContent - list.scrollTop + 40, left: 0, right: 0, width: 0, height: 40, x: 0, y: 0, toJSON() {} }) as DOMRect
  await click(document.querySelector('.track-summary')!)
  await click(document.querySelector('.track-jump')!)
  return list
}

async function newReply() {
  contentH += 600
  await act(async () => useStore.setState((s) => ({ messages: { ...s.messages, b1: [...s.messages.b1!, msg('b1-new', 'b1', 'assistant', 'b1-t2', '新回答', 200) as never] } })))
  await settle(20)
}

test('追蹤列跳到的訊息已在最後一屏：畫面沒動，之後的新訊息照樣貼底', async () => {
  const list = await jumpFromBar(CONTENT_H - 200)
  assert.equal(list.scrollTop, maxTop(), '目標已在最後一屏，捲不動')
  await newReply()
  assert.equal(list.scrollTop, maxTop(), '新訊息進來仍貼底')
})

test('追蹤列跳到上面的訊息：停在那則，新訊息進來不拉回底部', async () => {
  const list = await jumpFromBar(3000)
  assert.equal(list.scrollTop, 3000 - 72)
  await newReply()
  assert.equal(list.scrollTop, 3000 - 72)
})

test('切換 bot：浮窗換成新 bot 的提問、展開狀態不帶過去，且只剩一顆', async () => {
  installMatchMedia(390)
  installGeometry()
  seed('b1')
  await mount(<ChatPanel onOpenSidebar={() => {}} />)
  await settle(20)
  await click(body())
  await settle(20)
  assert.equal(lastqs()[0]?.classList.contains('open'), true, 'b1 先展開')
  await act(() => useStore.setState({ selectedBotId: 'b2' }))
  await settle(20)
  assert.equal(lastqs().length, 1, '還是只有一顆')
  assert.match(body().textContent ?? '', /b2 的提問/)
  assert.equal(lastqs()[0]?.classList.contains('open'), false, '新 bot 的浮窗從收合開始')
  assert.ok(document.querySelector('.lastq-host .lastq'), '仍在 .lastq-host 內')
})
