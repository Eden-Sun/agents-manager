import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { installManualClockTimers } from '../testing/manualClockTimers'
import { rawTransport } from '../api'
import type { BuildSlots } from '../api/buildSlots'
import { receiveBuildSlots, reloadBuildSlots, resetBuildSlotsForTest, useBuildSlots } from './buildSlots'

before(setupDom)
afterEach(unmountAll)
after(teardownDom)

function setVisibility(v: 'visible' | 'hidden') {
  Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => v })
  document.dispatchEvent(new Event('visibilitychange'))
}

function setOnline(v: boolean) {
  Object.defineProperty(navigator, 'onLine', { configurable: true, get: () => v })
}

async function flush() {
  await act(async () => {
    for (let i = 0; i < 10; i++) await Promise.resolve()
  })
}

function snapshot(holder: string): BuildSlots {
  return { max_concurrent: 1, active: 1, slots: [{ holder, status: 'held', bot_id: null, purpose: null, host: 'local', since: '' }] }
}

function stubBuildSlots() {
  const origRequest = rawTransport.request
  const waiting: Array<(v: BuildSlots) => void> = []
  const counter = { n: 0 }
  rawTransport.request = ((method: string, path: string, body?: unknown) => {
    if (path === '/build-slots') {
      counter.n += 1
      return new Promise((resolve) => waiting.push(resolve))
    }
    return origRequest(method as never, path, body)
  }) as typeof rawTransport.request
  return { waiting, counter, restore: () => { rawTransport.request = origRequest } }
}

function Probe({ onValue }: { onValue?: (v: BuildSlots | null) => void }) {
  const v = useBuildSlots()
  onValue?.(v)
  return null
}

test('useBuildSlots：online 與 visibilitychange 同時到、快照已過期時只發一次請求', async () => {
  const { restore } = installManualClockTimers()
  const stub = stubBuildSlots()
  resetBuildSlotsForTest()
  try {
    setVisibility('visible')
    setOnline(true)
    await mount(<Probe />)
    await flush()
    assert.equal(stub.counter.n, 1, '掛載時無快照，發一次')

    window.dispatchEvent(new Event('online'))
    setVisibility('visible')
    await flush()
    assert.equal(stub.counter.n, 1, '同時到的喚醒不得疊出第二個請求')

    stub.waiting[0](snapshot('first'))
    await flush()
  } finally {
    resetBuildSlotsForTest()
    stub.restore()
    restore()
  }
})

test('useBuildSlots：較早送出的拉取不得覆蓋較新的推送快照', async () => {
  const { restore } = installManualClockTimers()
  const stub = stubBuildSlots()
  resetBuildSlotsForTest()
  const seen: { v: BuildSlots | null } = { v: null }
  try {
    setVisibility('visible')
    setOnline(true)
    await mount(<Probe onValue={(v) => { seen.v = v }} />)
    await flush()
    assert.equal(stub.counter.n, 1)

    receiveBuildSlots(snapshot('pushed'))
    await flush()
    assert.equal(seen.v?.slots[0].holder, 'pushed')

    stub.waiting[0](snapshot('stale'))
    await flush()
    assert.equal(seen.v?.slots[0].holder, 'pushed', '較早送出的拉取不得覆蓋推送')
  } finally {
    resetBuildSlotsForTest()
    stub.restore()
    restore()
  }
})

test('reloadBuildSlots：進行中再呼叫會共用同一個請求', async () => {
  const stub = stubBuildSlots()
  resetBuildSlotsForTest()
  try {
    const first = reloadBuildSlots()
    const second = reloadBuildSlots()
    assert.equal(stub.counter.n, 1, '進行中不另發請求')
    stub.waiting[0](snapshot('only'))
    await Promise.all([first, second])
  } finally {
    resetBuildSlotsForTest()
    stub.restore()
  }
})
