import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { installManualClockTimers } from '../testing/manualClockTimers'
import { rawTransport } from '../api'
import { resetBuildSlotsForTest, useBuildSlots } from '../store/buildSlots'
import { useClaudeApiBalance } from './useClaudeApiBalance'
import { ApiBalanceInline } from '../components/ApiBalanceInline'
import { setUpcomingApiForTest, useUpcomingMeetings } from '../meeting/useUpcomingMeetings'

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

function countRequests(prefix: string) {
  const origRequest = rawTransport.request
  const counter = { n: 0 }
  rawTransport.request = (async (method: string, path: string, body?: unknown) => {
    if (path.startsWith(prefix)) counter.n += 1
    if (path.startsWith(prefix)) return {}
    return origRequest(method as never, path, body)
  }) as typeof rawTransport.request
  return { counter, restore: () => { rawTransport.request = origRequest } }
}

function BalanceProbe() {
  useClaudeApiBalance()
  return null
}

function BuildSlotsProbe() {
  useBuildSlots()
  return null
}

function UpcomingProbe() {
  useUpcomingMeetings('bot-1')
  return null
}

test('ApiBalanceInline：背景分頁掛載不打；回前景補一次', async () => {
  const { restore } = installManualClockTimers()
  const req = countRequests('/claude-api/balance')
  try {
    setVisibility('hidden')
    setOnline(true)
    await mount(<ApiBalanceInline />)
    await flush()
    assert.equal(req.counter.n, 0, '背景掛載時不該打餘額')

    setVisibility('visible')
    await flush()
    assert.equal(req.counter.n, 1, '回前景補一次')
  } finally {
    setVisibility('visible')
    req.restore()
    restore()
  }
})

test('useClaudeApiBalance：背景分頁訂閱不打；回前景補一次', async () => {
  const { restore } = installManualClockTimers()
  const req = countRequests('/claude-api/balance')
  try {
    setVisibility('hidden')
    setOnline(true)
    await mount(<BalanceProbe />)
    await flush()
    assert.equal(req.counter.n, 0, '背景訂閱時不該打餘額')

    setVisibility('visible')
    await flush()
    assert.equal(req.counter.n, 1, '回前景補一次')
  } finally {
    setVisibility('visible')
    req.restore()
    restore()
  }
})

test('useClaudeApiBalance：離線訂閱不打；連線回來補一次', async () => {
  const { restore } = installManualClockTimers()
  const req = countRequests('/claude-api/balance')
  try {
    setVisibility('visible')
    setOnline(false)
    await mount(<BalanceProbe />)
    await flush()
    assert.equal(req.counter.n, 0, '離線訂閱時不該打餘額')

    setOnline(true)
    window.dispatchEvent(new Event('online'))
    await flush()
    assert.equal(req.counter.n, 1, '連線回來補一次')
  } finally {
    setOnline(true)
    req.restore()
    restore()
  }
})

test('useBuildSlots：背景分頁掛載不打；回前景補一次', async () => {
  const { restore } = installManualClockTimers()
  const req = countRequests('/build-slots')
  resetBuildSlotsForTest()
  try {
    setVisibility('hidden')
    setOnline(true)
    await mount(<BuildSlotsProbe />)
    await flush()
    assert.equal(req.counter.n, 0, '背景掛載時不該打名額')

    setVisibility('visible')
    await flush()
    assert.equal(req.counter.n, 1, '回前景補一次')
  } finally {
    setVisibility('visible')
    resetBuildSlotsForTest()
    req.restore()
    restore()
  }
})

test('useUpcomingMeetings：背景分頁掛載與 meeting-upcoming 事件都不打；回前景補一次', async () => {
  const { restore } = installManualClockTimers()
  let gets = 0
  setUpcomingApiForTest({
    async get() {
      gets += 1
      return { meetings: [] }
    },
    async update() {},
  })
  try {
    setVisibility('hidden')
    setOnline(true)
    await mount(<UpcomingProbe />)
    await flush()
    assert.equal(gets, 0, '背景掛載時不該打行程')

    window.dispatchEvent(new CustomEvent('meeting-upcoming', { detail: 'bot-1' }))
    await flush()
    assert.equal(gets, 0, '背景時行程事件不該打')

    setVisibility('visible')
    await flush()
    assert.equal(gets, 1, '回前景補一次')
  } finally {
    setVisibility('visible')
    setUpcomingApiForTest(null)
    restore()
  }
})

test('useUpcomingMeetings：輪詢未完成時回前景，結束後補刷一次，不被丟掉', async () => {
  const { clock, restore } = installManualClockTimers()
  let gets = 0
  const releases: Array<() => void> = []
  setUpcomingApiForTest({
    async get() {
      gets += 1
      if (gets === 1) return { meetings: [] }
      return new Promise((resolve) => releases.push(() => resolve({ meetings: [] })))
    },
    async update() {},
  })
  try {
    setVisibility('visible')
    setOnline(true)
    await mount(<UpcomingProbe />)
    await flush()
    assert.equal(gets, 1)

    await clock.advance(60_000)
    assert.equal(gets, 2, '輪詢發出第二次請求')

    setVisibility('hidden')
    window.dispatchEvent(new CustomEvent('meeting-upcoming', { detail: 'bot-1' }))
    setVisibility('visible')
    await flush()
    assert.equal(gets, 2, '未完成時回前景先排著')

    releases[0]()
    await flush()
    assert.equal(gets, 3, '未完成的請求結束後補刷一次')
  } finally {
    setVisibility('visible')
    setUpcomingApiForTest(null)
    restore()
  }
})
