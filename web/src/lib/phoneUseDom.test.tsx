import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { setupDom, teardownDom } from '../testing/domHarness'
import { PHONE_QUERY } from '../hooks/useMediaQuery'
import { attachPhoneUseSocket, installPhoneUseReporter } from './phoneUse'

type Sent = { phone: boolean; visible: boolean; idle_ms: number }
let original: typeof window.matchMedia
const real = { now: Date.now, setTimeout: globalThis.setTimeout, clearTimeout: globalThis.clearTimeout }
let clock = 0
let timers: { at: number; run: () => void }[] = []
const tick = (ms: number) => {
  clock += ms
  for (const due of timers.filter((x) => x.at <= clock)) {
    timers = timers.filter((x) => x !== due)
    due.run()
  }
}
const fakeTime = () => {
  clock = 1_000_000
  timers = []
  Date.now = () => clock
  globalThis.setTimeout = ((run: () => void, ms = 0) => {
    const timer = { at: clock + ms, run }
    timers.push(timer)
    return timer
  }) as unknown as typeof setTimeout
  globalThis.clearTimeout = ((timer: unknown) => void (timers = timers.filter((x) => x !== timer))) as unknown as typeof clearTimeout
}
let stop = () => {}
let phone = true
let visibility = 'visible'
before(async () => {
  await setupDom()
  original = window.matchMedia
})
afterEach(() => {
  stop()
  attachPhoneUseSocket(null)
  Date.now = real.now
  globalThis.setTimeout = real.setTimeout
  globalThis.clearTimeout = real.clearTimeout
  window.matchMedia = original
  delete (document as unknown as Record<string, unknown>).visibilityState
})
after(teardownDom)

function rig() {
  phone = true
  visibility = 'visible'
  window.matchMedia = ((query: string) => ({ matches: phone && query === PHONE_QUERY })) as unknown as typeof window.matchMedia
  Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => visibility })
  fakeTime()
  const sent: Sent[] = []
  const attach = () => attachPhoneUseSocket((m) => void sent.push(m as Sent))
  attach()
  stop = installPhoneUseReporter()
  return { sent, attach, touch: () => window.dispatchEvent(new window.Event('pointerdown')) }
}

test('連續操作一分鐘只報一次，最後一次操作的時間不會漏', () => {
  const { sent, touch } = rig()
  assert.equal(sent.length, 1)
  for (let i = 0; i < 50; i++) {
    tick(1_000)
    touch()
  }
  assert.equal(sent.length, 1)
  tick(10_000)
  assert.deepEqual(sent.at(-1), { type: 'phone_use', phone: true, visible: true, idle_ms: 10_000 })
  tick(600_000)
  assert.equal(sent.length, 2, '沒人碰就不再送')
  touch()
  assert.equal(sent.length, 3, '再碰立刻送')
})

test('自動捲動不算使用', () => {
  const { sent } = rig()
  tick(120_000)
  window.dispatchEvent(new window.Event('scroll'))
  document.dispatchEvent(new window.Event('scroll'))
  tick(120_000)
  assert.equal(sent.length, 1)
})

test('切到背景立刻報，重連後帶著原本的閒置時間重報', () => {
  const { sent, attach } = rig()
  tick(30_000)
  attachPhoneUseSocket(null)
  tick(5_000)
  attach()
  assert.equal(sent.at(-1)?.idle_ms, 35_000)
  visibility = 'hidden'
  document.dispatchEvent(new window.Event('visibilitychange'))
  assert.equal(sent.at(-1)?.visible, false)
  const n = sent.length
  attach()
  assert.equal(sent.length, n, '背景頁重連不用報')
})

test('桌機頁什麼都不送', () => {
  const { sent, touch, attach } = rig()
  phone = false
  sent.length = 0
  attach()
  tick(120_000)
  touch()
  assert.equal(sent.length, 0)
})
