import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { rawTransport } from '../api/index'
import { toDeployWait } from '../api/deployWait'
import { DRAWER_QUERY, PHONE_QUERY } from '../hooks/useMediaQuery'
import { resetStoreForTest, useStore } from '../store/store'
import { onDeployWaitFrame, setDeployWait } from '../store/deployWait'
import { DeployWaitChip } from './DeployWaitChip'
import { SidebarMenuButton } from './SidebarMenuButton'

const realMatchMedia = () => window.matchMedia
let original: ReturnType<typeof realMatchMedia>
before(async () => {
  await setupDom()
  original = realMatchMedia()
})
afterEach(async () => {
  await unmountAll()
  resetStoreForTest()
  setDeployWait(null)
  window.matchMedia = original
})
after(teardownDom)

const screen = (...matching: string[]) => {
  window.matchMedia = ((query: string) => ({
    matches: matching.includes(query),
    media: query,
    addEventListener: () => {},
    removeEventListener: () => {},
  })) as unknown as typeof window.matchMedia
}
const wait = (over: Record<string, unknown> = {}) => ({
  id: 'w1',
  commit: 'abcdef1234567',
  since: new Date().toISOString(),
  waited_secs: 0,
  blockers: [{ bot_id: null, name: '手機', why: 'phone' }],
  escalates_at: null,
  user_escalated: false,
  dismissed: false,
  notified_at: null,
  phase: 'waiting',
  rev: 0,
  summary: '',
  ...over,
})
const show = (over?: Record<string, unknown>) => act(async () => setDeployWait(toDeployWait(wait(over))))
const menu = () => document.querySelector('.menu-btn')!
const marked = () => document.querySelector('.menu-update-mark') !== null
const btn = (label: string) => [...document.querySelectorAll('button')].find((b) => b.textContent?.trim() === label)!

test('手機擋著更新：選單鈕繪製 SVG 並帶記號與名稱，開始換版、按了現在換版或先等就消失', async () => {
  screen(PHONE_QUERY, DRAWER_QUERY)
  await mount(<SidebarMenuButton onClick={() => {}} />)
  assert.equal(menu().textContent?.includes('☰'), false)
  const svg = menu().querySelector('svg.menu-icon')
  assert.ok(svg)
  assert.equal(svg?.getAttribute('aria-hidden'), 'true')
  assert.equal(marked(), false)
  assert.equal(menu().getAttribute('aria-label'), '開啟側邊欄')
  await show()
  assert.equal(marked(), true)
  assert.equal(menu().querySelector('.menu-update-mark')?.textContent, '↑')
  assert.equal(menu().textContent?.includes('☰'), false)
  assert.ok(menu().querySelector('svg.menu-icon'))
  assert.equal(menu().getAttribute('aria-label'), '開啟側邊欄，有新版本可更新')
  for (const over of [{ phase: 'swapping' }, { user_escalated: true }, { dismissed: true }, { blockers: [{ bot_id: 'b', name: 'b', why: 'call' }] }]) {
    await show(over)
    assert.equal(marked(), false, JSON.stringify(over))
  }
})

test('1024 的觸控平板算手機，滑鼠桌機不算', async () => {
  screen(DRAWER_QUERY, '(pointer: coarse)')
  await mount(<SidebarMenuButton onClick={() => {}} />)
  await show()
  assert.equal(marked(), true)
  await unmountAll()
  screen(DRAWER_QUERY)
  await mount(
    <>
      <SidebarMenuButton onClick={() => {}} />
      <DeployWaitChip />
    </>,
  )
  assert.equal(marked(), false)
  assert.equal(document.querySelector('.deploy-wait-chip'), null, '桌機在滿 3 分鐘通知之前什麼都不多')
})

test('手機擋著更新不跳通知；使用者按了才報進度', () => {
  assert.equal(onDeployWaitFrame({ wait: wait(), first: false }), null)
  assert.equal(onDeployWaitFrame({ wait: wait({ phase: 'swapping' }), first: false }), null)
  setDeployWait(toDeployWait(wait({ user_escalated: true })))
  assert.equal(onDeployWaitFrame({ wait: wait({ user_escalated: true, phase: 'swapping' }), first: false })?.kind, 'info')
})

test('選單裡的標籤說有新版本，「現在換版」送出', async () => {
  screen(PHONE_QUERY, DRAWER_QUERY)
  const calls: unknown[] = []
  const orig = rawTransport.request
  rawTransport.request = (async (...args: unknown[]) => {
    calls.push(args)
    return wait({ user_escalated: true })
  }) as typeof rawTransport.request
  try {
    await act(async () => useStore.setState({ notify: () => {} } as never))
    await show()
    await mount(<DeployWaitChip />)
    const chip = document.querySelector('.deploy-wait-chip')!
    assert.equal(chip.textContent, '↑ 有新版本')
    await click(chip)
    assert.match(document.querySelector('.deploy-wait-pop')!.textContent!, /新版本 abcdef12 準備好了。.*3 分鐘沒碰手機就會自動更新/s)
    await click(btn('現在換版'))
    assert.deepEqual(calls, [['POST', '/deploy/wait/escalate', { id: 'w1' }]])
  } finally {
    rawTransport.request = orig
  }
})
