import test, { after, afterEach, before, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import type { FakeRequest } from '../testing/domHarness'
import { act, click, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { installManualTimers } from '../testing/manualTimers'
import { resetStoreForTest, useStore } from '../store/store'
import { UnreadChip } from './UnreadChip'

let timers: ReturnType<typeof installManualTimers>
let origMatchMedia: typeof window.matchMedia | undefined
let desktopViewport = false

before(async () => {
  await setupDom()
  origMatchMedia = window.matchMedia
  window.matchMedia = ((query: string) => ({
    matches: query.includes('720px') && !desktopViewport,
    media: query,
    onchange: null,
    addListener: () => {},
    removeListener: () => {},
    addEventListener: () => {},
    removeEventListener: () => {},
    dispatchEvent: () => false,
  })) as unknown as typeof window.matchMedia
})

beforeEach(() => {
  timers = installManualTimers()
  desktopViewport = false
})

afterEach(async () => {
  timers.restore()
  await unmountAll()
  resetStoreForTest()
})

after(async () => {
  if (origMatchMedia) window.matchMedia = origMatchMedia
  resetStoreForTest()
  await teardownDom()
})

const recent = () => new Date(Date.now() - 60_000).toISOString()

const mkBot = (id: string, over: Record<string, unknown> = {}) => ({
  id,
  name: id,
  project_id: 'p1',
  kind: 'claude',
  role: 'manager',
  managed_by: 'user',
  parent_bot_id: null,
  primary: true,
  primary_position: 1,
  pending: false,
  ...over,
})

const mkProj = (over: Record<string, unknown> = {}) => ({
  id: 'p1',
  label: 'Alpha',
  mode: 'expert',
  work_mode: false,
  ...over,
})

const warmRun = (tokens: number) => ({
  state: 'running',
  last_api_at: recent(),
  cache_ttl_secs: 3600,
  prompt_cache: { context_used_tokens: tokens, context_size: 1_000_000 },
})

function stubFetch(): FakeRequest[] {
  const requests: FakeRequest[] = []
  globalThis.fetch = (async (input: string, init?: { method?: string; body?: string }) => {
    const path = String(input).replace(/^\/api/, '')
    requests.push({ method: init?.method ?? 'GET', path, body: init?.body ? JSON.parse(init.body) : undefined })
    if (path === '/session') return new Response(JSON.stringify({ token: 't' }), { status: 200 })
    return new Response('{}', { status: 200 })
  }) as unknown as typeof fetch
  return requests
}

const ptr = (type: string, x: number, y: number, pointerId = 1, pointerType = 'touch') =>
  new PointerEvent(type, { bubbles: true, clientX: x, clientY: y, pointerType, button: 0, pointerId })

const chip = (id: string) => document.querySelector<HTMLButtonElement>(`.unread-chip[data-bot-id="${id}"]`)!
const popover = () => document.querySelector<HTMLElement>('[data-k="wm-chip-popover"]')
const popBtn = () => document.querySelector<HTMLButtonElement>('[data-k="wm-chip-popover-toggle"]')!
const popBackdrop = () => document.querySelector<HTMLElement>('[data-k="wm-chip-popover-backdrop"]')!
const dialog = () => document.querySelector<HTMLElement>('.confirm-dialog')
const workModeCalls = (requests: FakeRequest[]) => requests.filter((r) => r.method === 'PUT' && r.path.endsWith('/work-mode'))

function seed(bots: unknown[], projects: unknown[], runs: Record<string, unknown> = {}) {
  return act(() =>
    useStore.setState({
      bots: bots as never,
      projects: projects as never,
      runs: runs as never,
      selectedBotId: null,
    }),
  )
}

function placeChips(ids: string[]) {
  ids.forEach((id, i) => {
    const el = chip(id)
    const left = i * 95 + 6
    el.getBoundingClientRect = () =>
      ({ x: left, y: 40, left, right: left + 90, top: 40, bottom: 62, width: 90, height: 22, toJSON: () => ({}) }) as DOMRect
  })
}

test('long-press opens popover only on non-child manager of expert project with defined work_mode', async () => {
  const requests = stubFetch()
  await seed(
    [
      mkBot('mgr', { primary_position: 1 }),
      mkBot('adv', { role: 'advisor', primary_position: 2 }),
      mkBot('exe', { role: 'executor', primary_position: 3 }),
      mkBot('kid', { parent_bot_id: 'mgr', primary_position: 4 }),
      mkBot('pc-mgr', { project_id: 'p2', primary_position: 5 }),
      mkBot('undef-mgr', { project_id: 'p3', primary_position: 6 }),
    ],
    [
      mkProj({ id: 'p1', label: 'Alpha', mode: 'expert', work_mode: false }),
      mkProj({ id: 'p2', label: 'Beta', mode: 'parent_child', work_mode: false }),
      mkProj({ id: 'p3', label: 'Gamma', mode: 'expert', work_mode: undefined }),
    ],
  )
  await mount(<UnreadChip />)
  placeChips(['mgr', 'adv', 'exe', 'kid', 'pc-mgr', 'undef-mgr'])

  for (const id of ['adv', 'exe', 'kid', 'pc-mgr', 'undef-mgr']) {
    await act(async () => {
      chip(id).dispatchEvent(ptr('pointerdown', 10, 50))
      await timers.clock.advance(400)
      window.dispatchEvent(ptr('pointerup', 10, 50))
      await timers.clock.advance(10)
    })
    assert.equal(popover(), null, `${id} must not open popover`)
  }

  await act(async () => {
    chip('mgr').dispatchEvent(ptr('pointerdown', 10, 50))
    await timers.clock.advance(400)
    window.dispatchEvent(ptr('pointerup', 10, 50))
  })
  assert.ok(popover(), 'expert manager chip opens popover')
  assert.match(popBtn().textContent ?? '', /開啟工作模式/)
  assert.equal(workModeCalls(requests).length, 0, 'long-press alone must not flip work_mode')

  await act(async () => {
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
  })
  assert.equal(popover(), null, 'Escape closes popover')
  assert.equal(workModeCalls(requests).length, 0)

  await act(async () => {
    chip('mgr').dispatchEvent(ptr('pointerdown', 10, 50))
    await timers.clock.advance(400)
    window.dispatchEvent(ptr('pointerup', 10, 50))
  })
  assert.ok(popover())
  await click(popBackdrop())
  assert.equal(popover(), null, 'tapping outside closes popover')
  assert.equal(workModeCalls(requests).length, 0)
})

test('moving finger after long-press closes popover and commits drag-to-reorder', async () => {
  const requests = stubFetch()
  const moved: string[][] = []
  await seed(
    [mkBot('mgr', { primary_position: 1 }), mkBot('other', { role: 'executor', primary_position: 2 })],
    [mkProj({ id: 'p1', work_mode: false })],
  )
  useStore.setState({ movePrimary: ((order: string[]) => moved.push(order)) as never })
  await mount(<UnreadChip />)
  placeChips(['mgr', 'other'])

  await act(async () => {
    chip('mgr').dispatchEvent(ptr('pointerdown', 20, 50))
    await timers.clock.advance(400)
  })
  assert.ok(popover(), 'popover opens on hold')

  await act(async () => {
    window.dispatchEvent(ptr('pointermove', 160, 50))
  })
  assert.equal(popover(), null, 'moving >10px dismisses popover')

  await act(async () => {
    window.dispatchEvent(ptr('pointerup', 160, 50))
  })
  assert.deepEqual(moved, [['other', 'mgr']], 'drag reorder still commits')
  assert.equal(workModeCalls(requests).length, 0)
})

test('tapping popover row flips work_mode ON and OFF opens compact-ask dialog', async () => {
  const requests = stubFetch()
  await seed(
    [
      mkBot('mgr', { primary_position: 1 }),
      mkBot('adv', { role: 'advisor', primary: false }),
    ],
    [mkProj({ id: 'p1', work_mode: false })],
    { adv: warmRun(212_000) },
  )
  await mount(<UnreadChip />)
  placeChips(['mgr'])

  await act(async () => {
    chip('mgr').dispatchEvent(ptr('pointerdown', 20, 50))
    await timers.clock.advance(400)
    window.dispatchEvent(ptr('pointerup', 20, 50))
  })
  assert.ok(popover())
  await click(popBtn())
  assert.equal(popover(), null, 'popover closes on action tap')
  await until(() => workModeCalls(requests).length === 1, 'PUT work-mode true')
  assert.deepEqual(workModeCalls(requests)[0]!.body, { work_mode: true })

  await act(() => useStore.setState({ projects: [mkProj({ id: 'p1', work_mode: true })] as never }))

  await act(async () => {
    chip('mgr').dispatchEvent(ptr('pointerdown', 20, 50))
    await timers.clock.advance(400)
    window.dispatchEvent(ptr('pointerup', 20, 50))
  })
  assert.match(popBtn().textContent ?? '', /關閉工作模式/)
  await click(popBtn())
  assert.equal(popover(), null)
  await until(() => dialog() !== null, 'compact-ask dialog stays mounted and opens')
  assert.equal(workModeCalls(requests).length, 2)
  assert.deepEqual(workModeCalls(requests)[1]!.body, { work_mode: false })
  assert.match(dialog()!.textContent ?? '', /要順便壓縮這些顧問嗎？/)
})

test('flame corner badge and accessible label appear only when work_mode is ON on manager chip', async () => {
  stubFetch()
  await seed(
    [
      mkBot('mgr', { primary_position: 1 }),
      mkBot('exe', { role: 'executor', primary_position: 2 }),
    ],
    [mkProj({ id: 'p1', work_mode: false })],
  )
  await mount(<UnreadChip />)

  assert.equal(chip('mgr').querySelector('.unread-chip-wm-badge'), null)
  assert.doesNotMatch(chip('mgr').textContent ?? '', /工作模式開啟/)
  assert.equal(chip('exe').querySelector('.unread-chip-wm-badge'), null)

  await act(() => useStore.setState({ projects: [mkProj({ id: 'p1', work_mode: true })] as never }))

  const badge = chip('mgr').querySelector('.unread-chip-wm-badge')
  assert.ok(badge, 'manager chip shows flame badge when ON')
  assert.ok(badge!.querySelector('svg'), 'badge uses inline SVG')
  assert.equal(badge!.getAttribute('aria-hidden'), 'true')
  assert.match(chip('mgr').textContent ?? '', /工作模式開啟/)
  assert.equal(chip('exe').querySelector('.unread-chip-wm-badge'), null, 'non-manager chip never shows badge')
})

test('normal tap on manager chip still selects the bot without opening popover', async () => {
  stubFetch()
  const selected: string[] = []
  await seed([mkBot('mgr', { primary_position: 1 })], [mkProj({ id: 'p1', work_mode: false })])
  useStore.setState({ selectBot: ((id: string) => selected.push(id)) as never })
  await mount(<UnreadChip />)
  await click(chip('mgr'))
  assert.deepEqual(selected, ['mgr'])
  assert.equal(popover(), null)
})

test('stray click after long-press release does not close popover or trigger toggle; real pointer tap closes it', async () => {
  const requests = stubFetch()
  await seed([mkBot('mgr', { primary_position: 1 })], [mkProj({ id: 'p1', work_mode: false })])
  await mount(<UnreadChip />)
  placeChips(['mgr'])

  await act(async () => {
    chip('mgr').dispatchEvent(ptr('pointerdown', 20, 50))
    await timers.clock.advance(400)
    window.dispatchEvent(ptr('pointerup', 20, 50))
  })
  assert.ok(popover())

  await act(async () => {
    popBackdrop().dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, detail: 1 }))
  })
  assert.ok(popover(), 'stray click on backdrop must not close popover')
  assert.equal(workModeCalls(requests).length, 0)

  await act(async () => {
    popBtn().dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, detail: 1 }))
  })
  assert.ok(popover(), 'stray click on row button must not close popover')
  assert.equal(workModeCalls(requests).length, 0, 'stray click on row button must not PUT')

  await act(async () => {
    popBackdrop().dispatchEvent(ptr('pointerdown', 200, 200, 2))
    popBackdrop().dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, detail: 1 }))
  })
  assert.equal(popover(), null, 'pointerdown + click on backdrop closes popover')
  assert.equal(workModeCalls(requests).length, 0)
})

test('popover closes if the chip is unpinned or loses eligibility while open', async () => {
  stubFetch()
  await seed(
    [mkBot('mgr', { primary_position: 1 }), mkBot('other', { role: 'executor', primary_position: 2 })],
    [mkProj({ id: 'p1', work_mode: false })],
  )
  await mount(<UnreadChip />)
  placeChips(['mgr', 'other'])

  await act(async () => {
    chip('mgr').dispatchEvent(ptr('pointerdown', 20, 50))
    await timers.clock.advance(400)
    window.dispatchEvent(ptr('pointerup', 20, 50))
  })
  assert.ok(popover())

  await act(() =>
    useStore.setState({
      bots: [mkBot('mgr', { primary: false }), mkBot('other', { role: 'executor', primary_position: 2 })] as never,
    }),
  )
  assert.equal(popover(), null, 'unpinning chip closes open popover')
})

test('desktop: expert manager pinned chip shows the work-mode marker, other chips never do, and hold does not open the popover', async () => {
  desktopViewport = true
  const requests = stubFetch()
  const selected: string[] = []
  await seed(
    [mkBot('mgr', { primary_position: 1 }), mkBot('exe', { role: 'executor', primary_position: 2 })],
    [mkProj({ id: 'p1', work_mode: false })],
  )
  useStore.setState({ selectBot: ((id: string) => selected.push(id)) as never })
  await mount(<UnreadChip />)

  assert.equal(chip('mgr').querySelector('.unread-chip-wm-badge'), null, 'OFF hides the badge on desktop')
  assert.equal(chip('mgr').classList.contains('work-mode-on'), false, 'OFF has no work-mode-on class')
  assert.doesNotMatch(chip('mgr').textContent ?? '', /工作模式開啟/)

  await act(() => useStore.setState({ projects: [mkProj({ id: 'p1', work_mode: true })] as never }))

  assert.ok(chip('mgr').querySelector('.unread-chip-wm-badge'), 'ON shows the badge on desktop')
  assert.equal(chip('mgr').classList.contains('work-mode-on'), true, 'ON adds work-mode-on on desktop')
  assert.match(chip('mgr').textContent ?? '', /工作模式開啟/)
  assert.match(chip('mgr').getAttribute('title') ?? '', /工作模式開啟/)
  assert.equal(chip('exe').querySelector('.unread-chip-wm-badge'), null, 'non-manager chip never shows the badge')
  assert.equal(chip('exe').classList.contains('work-mode-on'), false, 'non-manager chip never gets work-mode-on')

  for (const pointerType of ['mouse', 'touch']) {
    await act(async () => {
      chip('mgr').dispatchEvent(ptr('pointerdown', 10, 50, 1, pointerType))
      await timers.clock.advance(400)
      window.dispatchEvent(ptr('pointerup', 10, 50, 1, pointerType))
      await timers.clock.advance(10)
    })
    assert.equal(popover(), null, `desktop ${pointerType} hold must not open the popover`)
  }
  assert.equal(workModeCalls(requests).length, 0, 'desktop hold does not flip work_mode')

  await click(chip('mgr'))
  assert.deepEqual(selected, ['mgr'], 'desktop click still selects the bot')
  assert.equal(popover(), null)
  assert.equal(workModeCalls(requests).length, 0, 'desktop click does not flip work_mode')
})
