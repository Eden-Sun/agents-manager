import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { installManualClockTimers } from '../testing/manualClockTimers'
import { resetStoreForTest, useStore } from '../store/store'
import type { Turn } from '../api/types'
import { rawTransport } from '../api'
import { ApiBotUsageBar } from './ApiBotUsageBar'

before(setupDom)
afterEach(unmountAll)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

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

function usageFor(recorded: number) {
  return {
    attempts: { total: 1, recorded: 1, reserved: 0, unknown: 0, failed: 0 },
    cost_microusd: { recorded, reserved: 0, unknown: 0 },
    tokens: { input: 1, output: 1, cache_read: 0, cache_creation: 0 },
    cache_hit_rate: null,
    last: { speed: 'standard', at: null, input_tokens: 1, output_tokens: 1 },
  }
}

function costText() {
  return document.querySelector('[data-k="cost-overview"] .sl-v')?.textContent ?? ''
}

function inFlightTurns() {
  return { 'bot-1': { t1: { status: 'in_flight' } as unknown as Turn } }
}

test('ApiBotUsageBar：較新的用量先到時，較早送出的週期與掛載回應不得覆蓋', async () => {
  const { clock, restore } = installManualClockTimers()
  const origRequest = rawTransport.request
  const waiting: Array<(recorded: number) => void> = []
  rawTransport.request = ((method: string, path: string, body?: unknown) => {
    if (path.includes('/api-usage')) {
      return new Promise((resolve) => waiting.push((recorded) => resolve(usageFor(recorded))))
    }
    if (path === '/claude-api/cap') return { cap_usd: null, since: null, spent_usd: 0 }
    return origRequest(method as never, path, body)
  }) as typeof rawTransport.request
  useStore.setState({ turns: { 'bot-1': {} } })
  try {
    setVisibility('visible')
    setOnline(true)
    await mount(<ApiBotUsageBar botId="bot-1" onToggleOverview={() => {}} />)
    await flush()
    assert.equal(waiting.length, 1, '掛載時發一次')

    await clock.advance(10_000)
    assert.equal(waiting.length, 2, '週期拍子發一次')

    useStore.setState({ turns: inFlightTurns() })
    await flush()
    assert.equal(waiting.length, 3, 'turn 狀態變動發一次')

    waiting[2](2_000_000)
    await flush()
    assert.equal(costText(), '$2.00')

    waiting[1](1_000_000)
    await flush()
    assert.equal(costText(), '$2.00', '較早的週期回應不得覆蓋較新的用量')

    waiting[0](500_000)
    await flush()
    assert.equal(costText(), '$2.00', '最早的掛載回應也不得覆蓋')
  } finally {
    restore()
    rawTransport.request = origRequest
  }
})

test('ApiBotUsageBar：背景分頁掛載與 turn 變動都不打；回前景補一次', async () => {
  const { restore } = installManualClockTimers()
  const origRequest = rawTransport.request
  let usageCalls = 0
  rawTransport.request = ((method: string, path: string, body?: unknown) => {
    if (path.includes('/api-usage')) {
      usageCalls += 1
      return Promise.resolve(usageFor(0))
    }
    if (path === '/claude-api/cap') return Promise.resolve({ cap_usd: null, since: null, spent_usd: 0 })
    return origRequest(method as never, path, body)
  }) as typeof rawTransport.request
  useStore.setState({ turns: { 'bot-1': {} } })
  try {
    setVisibility('hidden')
    setOnline(true)
    await mount(<ApiBotUsageBar botId="bot-1" onToggleOverview={() => {}} />)
    await flush()
    assert.equal(usageCalls, 0, '背景掛載時不該打用量')

    useStore.setState({ turns: inFlightTurns() })
    await flush()
    assert.equal(usageCalls, 0, '背景時 turn 變動不該打用量')

    setVisibility('visible')
    await flush()
    assert.equal(usageCalls, 1, '回前景補一次')
  } finally {
    setVisibility('visible')
    rawTransport.request = origRequest
    restore()
  }
})

test('ApiBotUsageBar：週期請求未完成時回前景，結束後補刷一次', async () => {
  const { clock, restore } = installManualClockTimers()
  const origRequest = rawTransport.request
  const waiting: Array<(recorded: number) => void> = []
  rawTransport.request = ((method: string, path: string, body?: unknown) => {
    if (path.includes('/api-usage')) {
      return new Promise((resolve) => waiting.push((recorded) => resolve(usageFor(recorded))))
    }
    if (path === '/claude-api/cap') return { cap_usd: null, since: null, spent_usd: 0 }
    return origRequest(method as never, path, body)
  }) as typeof rawTransport.request
  useStore.setState({ turns: { 'bot-1': {} } })
  try {
    setVisibility('visible')
    setOnline(true)
    await mount(<ApiBotUsageBar botId="bot-1" onToggleOverview={() => {}} />)
    await flush()
    assert.equal(waiting.length, 1)

    await clock.advance(10_000)
    assert.equal(waiting.length, 2, '週期拍子發一次')

    setVisibility('hidden')
    setVisibility('visible')
    await flush()
    assert.equal(waiting.length, 2, '週期請求未完成時回前景先不重打')

    waiting[1](1_000_000)
    await flush()
    assert.equal(waiting.length, 3, '未完成的週期請求結束後補刷一次')
  } finally {
    restore()
    rawTransport.request = origRequest
  }
})
