import test, { after, before } from 'node:test'
import assert from 'node:assert/strict'
import { setupDom, teardownDom } from '../testing/domHarness'
import { installManualClockTimers } from '../testing/manualClockTimers'
import { installPresenceReporter, isMobilePresence } from './pushNotify'
import { rawTransport } from '../api'

before(async () => {
  await setupDom()
})
after(async () => {
  await teardownDom()
})

test('isMobilePresence：窄螢幕或粗指標均視為手機，桌機與缺 matchMedia 視為否', () => {
  assert.equal(isMobilePresence({ matchMedia: (q) => ({ matches: q.includes('max-width: 640px') }) }), true)
  assert.equal(isMobilePresence({ matchMedia: (q) => ({ matches: q.includes('coarse') || q.includes('max-width: 1024px') }) }), true)
  assert.equal(isMobilePresence({ matchMedia: () => ({ matches: false }) }), false)
  assert.equal(isMobilePresence({} as unknown as Window), false)
})

test('installPresenceReporter：回報帶 mobile、pageshow/focus/visibilitychange/pagehide 觸發回報與失敗短重試', async () => {
  const origRequest = rawTransport.request
  const origMatchMedia = window.matchMedia
  const reports: Array<Record<string, unknown>> = []
  let failOnce = false

  rawTransport.request = (async (_method: string, path: string, body?: unknown) => {
    if (path === '/push/presence' && body && typeof body === 'object') {
      reports.push(body as Record<string, unknown>)
      if (failOnce) {
        failOnce = false
        throw new Error('network waking up')
      }
    }
    return { ok: true }
  }) as typeof rawTransport.request

  window.matchMedia = ((q: string) => ({
    matches: q.includes('max-width: 640px'),
    media: q,
    addEventListener() {},
    removeEventListener() {},
  })) as unknown as typeof window.matchMedia

  let currentBot: string | null = 'bot-1'
  const stop = installPresenceReporter(() => currentBot, 20)

  assert.equal(reports.length, 1)
  assert.equal(reports[0].bot_id, 'bot-1')
  assert.equal(reports[0].mobile, true)
  assert.equal(typeof reports[0].client_id, 'string')

  currentBot = 'bot-2'
  document.dispatchEvent(new Event('visibilitychange'))
  assert.equal(reports.length, 2)
  assert.equal(reports[1].bot_id, 'bot-2')
  assert.equal(reports[1].mobile, true)

  window.dispatchEvent(new Event('pageshow'))
  window.dispatchEvent(new Event('focus'))
  assert.equal(reports.length, 4)
  assert.equal(reports[2].visible, true)
  assert.equal(reports[3].visible, true)

  failOnce = true
  window.dispatchEvent(new Event('focus'))
  assert.equal(reports.length, 5)
  await new Promise((r) => setTimeout(r, 60))
  assert.equal(reports.length, 6, '前景回報失敗應在短退避後重試')

  window.dispatchEvent(new Event('pagehide'))
  assert.equal(reports.length, 7)
  assert.equal(reports[6].visible, false)
  assert.equal(reports[6].mobile, true)

  stop()

  document.dispatchEvent(new Event('visibilitychange'))
  window.dispatchEvent(new Event('pageshow'))
  window.dispatchEvent(new Event('focus'))
  window.dispatchEvent(new Event('pagehide'))
  assert.equal(reports.length, 7)

  rawTransport.request = origRequest
  window.matchMedia = origMatchMedia
})

function setVisibility(v: 'visible' | 'hidden') {
  Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => v })
  document.dispatchEvent(new Event('visibilitychange'))
}

test('installPresenceReporter：隱藏時二十分鐘心跳停打，回前景立刻補一發', async () => {
  const { clock, restore } = installManualClockTimers()
  const origRequest = rawTransport.request
  const reports: Array<Record<string, unknown>> = []
  rawTransport.request = (async (_method: string, path: string, body?: unknown) => {
    if (path === '/push/presence' && body && typeof body === 'object') {
      reports.push(body as Record<string, unknown>)
    }
    return { ok: true }
  }) as typeof rawTransport.request
  try {
    setVisibility('hidden')
    const stop = installPresenceReporter(() => 'bot-1', 20)
    assert.equal(reports.length, 1, '安裝時送一發目前狀態')
    assert.equal(reports[0].visible, false)

    clock.advance(20_000 * 3)
    assert.equal(reports.length, 1, '隱藏時心跳不該再送')

    setVisibility('visible')
    assert.equal(reports.length, 2, '回前景立刻送一發')
    assert.equal(reports[1].visible, true)

    clock.advance(20_000)
    assert.equal(reports.length, 3, '前景之後照二十秒心跳')

    setVisibility('hidden')
    assert.equal(reports.length, 4, '轉隱藏時送一發 visible=false')
    assert.equal(reports[3].visible, false)
    clock.advance(20_000 * 3)
    assert.equal(reports.length, 4, '再次隱藏後心跳停打')

    stop()
  } finally {
    setVisibility('visible')
    rawTransport.request = origRequest
    restore()
  }
})

function setOnline(v: boolean) {
  Object.defineProperty(navigator, 'onLine', { configurable: true, get: () => v })
}

async function flushMicrotasks() {
  for (let i = 0; i < 10; i++) await Promise.resolve()
}

test('installPresenceReporter：離線時心跳與失敗重試都停打，連線回來立刻補一發', async () => {
  const { clock, restore } = installManualClockTimers()
  const origRequest = rawTransport.request
  const reports: Array<Record<string, unknown>> = []
  let fail = false
  rawTransport.request = (async (_method: string, path: string, body?: unknown) => {
    if (path === '/push/presence' && body && typeof body === 'object') {
      reports.push(body as Record<string, unknown>)
      if (fail) throw new Error('offline')
    }
    return { ok: true }
  }) as typeof rawTransport.request
  try {
    setVisibility('visible')
    setOnline(true)
    const stop = installPresenceReporter(() => 'bot-1', 2_000)
    assert.equal(reports.length, 1)

    setOnline(false)
    clock.advance(20_000 * 3)
    assert.equal(reports.length, 1, '離線時二十秒心跳不該再送')

    fail = true
    window.dispatchEvent(new Event('focus'))
    assert.equal(reports.length, 2)
    await flushMicrotasks()
    clock.advance(2_000 * 3)
    assert.equal(reports.length, 2, '離線時的失敗不排短重試')

    fail = false
    setOnline(true)
    window.dispatchEvent(new Event('online'))
    assert.equal(reports.length, 3, '連線回來立刻補一發')
    assert.equal(reports[2].visible, true)

    clock.advance(20_000)
    assert.equal(reports.length, 4, '連線後照二十秒心跳')

    stop()
  } finally {
    setOnline(true)
    setVisibility('visible')
    rawTransport.request = origRequest
    restore()
  }
})

test('installPresenceReporter：排好的失敗重試觸發時若已離線，不再送', async () => {
  const { clock, restore } = installManualClockTimers()
  const origRequest = rawTransport.request
  const reports: Array<Record<string, unknown>> = []
  let fail = false
  rawTransport.request = (async (_method: string, path: string, body?: unknown) => {
    if (path === '/push/presence' && body && typeof body === 'object') {
      reports.push(body as Record<string, unknown>)
      if (fail) throw new Error('offline')
    }
    return { ok: true }
  }) as typeof rawTransport.request
  try {
    setVisibility('visible')
    setOnline(true)
    const stop = installPresenceReporter(() => 'bot-1', 2_000)
    assert.equal(reports.length, 1)

    fail = true
    window.dispatchEvent(new Event('focus'))
    assert.equal(reports.length, 2)
    await flushMicrotasks()

    setOnline(false)
    await clock.advance(2_000)
    assert.equal(reports.length, 2, '排好的重試觸發時已離線，不該再送')

    stop()
  } finally {
    setOnline(true)
    setVisibility('visible')
    rawTransport.request = origRequest
    restore()
  }
})
