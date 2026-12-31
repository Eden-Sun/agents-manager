import test, { after, afterEach, before, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { setMeetingEntry } from './entry'
import { resetMockUpcomingForTest, setUpcomingApiForTest, type UpcomingItem } from './useUpcomingMeetings'

let UpcomingMeetings: typeof import('./UpcomingMeetings').UpcomingMeetings
let MeetingFloatSlot: typeof import('./floatSlot').MeetingFloatSlot

let realNow: () => number
let realRect: typeof Element.prototype.getBoundingClientRect
let realResizeObserver: typeof ResizeObserver

before(async () => {
  await setupDom()
  realNow = Date.now
  realRect = Element.prototype.getBoundingClientRect
  realResizeObserver = globalThis.ResizeObserver
  UpcomingMeetings = (await import('./UpcomingMeetings')).UpcomingMeetings
  MeetingFloatSlot = (await import('./floatSlot')).MeetingFloatSlot
})

after(() => {
  resetStoreForTest()
  teardownDom()
})

const CONTENT = 683
const SHEET_CLIENT = 490
const INFLOW_CLIENT = 466
let fabTop = 0
let observers: Array<() => void> = []

beforeEach(() => {
  Date.now = () => Date.parse('2026-12-25T04:00:00Z')
  fabTop = 0
  observers = []
  globalThis.ResizeObserver = class {
    constructor(cb: () => void) { observers.push(cb) }
    observe() {}
    disconnect() {}
    unobserve() {}
  } as unknown as typeof ResizeObserver
  Element.prototype.getBoundingClientRect = function (this: Element) {
    const top = this.classList.contains('meeting-fab') ? fabTop : 0
    return { top, left: 0, right: 0, bottom: top, width: 0, height: 0, x: 0, y: top, toJSON() {} } as DOMRect
  }
  useStore.setState({ userTimeZone: 'UTC' } as never)
  seedLead()
})

afterEach(async () => {
  Date.now = realNow
  Element.prototype.getBoundingClientRect = realRect
  globalThis.ResizeObserver = realResizeObserver
  await unmountAll()
  setUpcomingApiForTest({ get: async () => ({ meetings: null }), update: async () => {} })
  resetMockUpcomingForTest()
  setMeetingEntry('')
  resetStoreForTest()
})

function seedLead() {
  useStore.setState({
    bots: [{ id: 'lead', name: 'Lead', project_id: 'p1', kind: 'claude', identity: null, managed_by: 'user', primary: true, primary_position: 1, voiceCall: { ready: true, reason: null } } as never],
    projects: [{ id: 'p1', label: 'One', host: 'local', path: '/tmp/one' } as never],
  })
  setMeetingEntry('p1', 'Lead', [
    { id: 'a', name: 'Lead', style: '' },
    { id: 'b', name: 'Lead B', style: '' },
  ])
}

const at = (minutes: number) => new Date(Date.now() + minutes * 60000).toISOString()
const meetings = (count: number): UpcomingItem[] => Array.from({ length: count }, (_, i) => ({
  id: String(i), title: `Meeting ${i + 1}`, start: at(180 + i * 20), end: at(210 + i * 20), guest: true, auto: false, role: 'a' as const,
}))

type Layout = { inner: number; clientOverride: number | null; relayout: () => void }

function fakeLayout(list: HTMLElement): Layout {
  const layout: Layout = { inner: 0, clientOverride: null, relayout: () => {} }
  const clientOf = () => layout.clientOverride ?? (list.classList.contains('is-sheet') ? SHEET_CLIENT : INFLOW_CLIENT)
  const max = () => Math.max(0, CONTENT - clientOf())
  const scrolled = () => list.dispatchEvent(new Event('scroll'))
  Object.defineProperty(list, 'clientHeight', { configurable: true, get: clientOf })
  Object.defineProperty(list, 'scrollHeight', { configurable: true, get: () => CONTENT })
  Object.defineProperty(list, 'scrollTop', {
    configurable: true,
    get: () => layout.inner,
    set(value: number) {
      const next = Math.min(Math.max(value, 0), max())
      if (next !== layout.inner) {
        layout.inner = next
        scrolled()
      }
    },
  })
  layout.relayout = () => {
    const next = Math.min(layout.inner, max())
    if (next !== layout.inner) {
      layout.inner = next
      scrolled()
    }
  }
  return layout
}

async function openList(count = 8) {
  setUpcomingApiForTest({ get: async () => ({ meetings: meetings(count) }), update: async () => {} })
  await mount(<><MeetingFloatSlot botId="lead" /><UpcomingMeetings botId="lead" /></>)
  await settle()
  await click(document.querySelector<HTMLButtonElement>('[data-k="upcoming-later-toggle"]')!)
  await settle()
  const list = document.querySelector<HTMLElement>('[data-k="upcoming-later-list"]')!
  return { list, layout: fakeLayout(list) }
}

async function flipSheet(on: boolean, layout: Layout) {
  fabTop = on ? 0 : 400
  await act(() => { observers.forEach((cb) => cb()) })
  await settle()
  layout.relayout()
}

test('a list the user never scrolled stays at its top when the sheet flips both ways', async () => {
  const { list, layout } = await openList()
  assert.ok(list.classList.contains('is-sheet'), 'opened over the keyboard, so the first measure flips the sheet on')
  assert.equal(layout.inner, 0)
  await flipSheet(false, layout)
  assert.equal(list.classList.contains('is-sheet'), false)
  assert.equal(layout.inner, 0, 'a list the user never scrolled stays at the top in the page flow')
  await flipSheet(true, layout)
  assert.equal(layout.inner, 0, 'and at the top again in the sheet')
})

test('a middle position is kept across sheet flips', async () => {
  const { list, layout } = await openList()
  list.scrollTop = 100
  assert.equal(layout.inner, 100)
  await flipSheet(false, layout)
  assert.equal(layout.inner, 100, 'page-flow list keeps the same scrollTop')
  await flipSheet(true, layout)
  assert.equal(layout.inner, 100, 'sheet keeps the same scrollTop')
})

test('closing the keyboard while the list is scrolled to the end keeps the place, even when the sheet clamps it during the change', async () => {
  const { list, layout } = await openList()
  list.scrollTop = 9999
  assert.equal(layout.inner, CONTENT - SHEET_CLIENT, 'scrolled to the end of the sheet')

  layout.clientOverride = CONTENT
  layout.relayout()
  assert.equal(layout.inner, 0, 'while the sheet is still applied, the browser may clamp to the top when the list fits')

  layout.clientOverride = null
  await flipSheet(false, layout)
  assert.equal(list.classList.contains('is-sheet'), false, 'the list is back in the page flow')
  assert.equal(layout.inner, CONTENT - INFLOW_CLIENT, 'the list keeps its place (the end of the page-flow list)')
})

test('a changed number of rows drops the remembered place', async () => {
  const { list, layout } = await openList()
  list.scrollTop = 100
  setUpcomingApiForTest({ get: async () => ({ meetings: meetings(7) }), update: async () => {} })
  await act(() => { window.dispatchEvent(new CustomEvent('meeting-upcoming', { detail: 'lead' })) })
  await settle()
  assert.equal(list.querySelectorAll('.upcoming-row').length, 7)
  layout.inner = 0
  await flipSheet(false, layout)
  assert.equal(layout.inner, 0, 'the old 100 is not restored for a list of different rows')
})

test('closing and reopening the list does not restore an old place', async () => {
  const { list } = await openList()
  list.scrollTop = 100
  await click(document.querySelector<HTMLButtonElement>('[data-k="upcoming-pop-close"]')!)
  await settle()
  await click(document.querySelector<HTMLButtonElement>('[data-k="upcoming-later-toggle"]')!)
  await settle()
  const reopened = document.querySelector<HTMLElement>('[data-k="upcoming-later-list"]')!
  const next = fakeLayout(reopened)
  assert.equal(next.inner, 0)
  await flipSheet(false, next)
  assert.equal(next.inner, 0, 'a reopened list that was never scrolled stays at the top')
})

test('a partial clamp caused by a taller sheet is not stored as the place', async () => {
  const { list, layout } = await openList()
  list.scrollTop = 100
  layout.clientOverride = 600
  layout.relayout()
  assert.equal(layout.inner, 83, 'the taller sheet clamps the list to its new maximum')
  layout.clientOverride = null
  await flipSheet(false, layout)
  assert.equal(layout.inner, 100, 'back in the page flow the list returns to the place the user chose, not to the clamped one')
})

test('a full clamp caused by a taller sheet is not stored as the place', async () => {
  const { list, layout } = await openList()
  list.scrollTop = 100
  layout.clientOverride = CONTENT
  layout.relayout()
  assert.equal(layout.inner, 0)
  layout.clientOverride = null
  await flipSheet(false, layout)
  assert.equal(layout.inner, 100)
})

test('a real scroll after the height changed is stored at the new height', async () => {
  const { list, layout } = await openList()
  list.scrollTop = 100
  layout.clientOverride = 600
  layout.relayout()
  assert.equal(layout.inner, 83)
  list.scrollTop = 40
  assert.equal(layout.inner, 40)
  layout.clientOverride = null
  await flipSheet(false, layout)
  assert.equal(layout.inner, 40, 'the list keeps the position the user scrolled to at the new height')
})

test('a user at the end who loses height stays at the end', async () => {
  const { list, layout } = await openList()
  list.scrollTop = 9999
  assert.equal(layout.inner, CONTENT - SHEET_CLIENT)
  layout.clientOverride = 600
  layout.relayout()
  assert.equal(layout.inner, 83)
  layout.clientOverride = null
  await flipSheet(false, layout)
  assert.equal(layout.inner, CONTENT - INFLOW_CLIENT, 'the end stays the end in the page flow')
})
