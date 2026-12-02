import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { installManualClockTimers } from '../testing/manualClockTimers'
import { resetStoreForTest, useStore } from '../store/store'
import type { TerminalSnapshot } from '../api/types'
import { useTerminalSnapshot } from './useTerminalSnapshot'

afterEach(unmountAll)
before(setupDom)
after(() => {
  resetStoreForTest()
  teardownDom()
})

function setVisibility(state: 'hidden' | 'visible') {
  Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => state })
}

function Probe({ botId }: { botId: string }) {
  useTerminalSnapshot(botId, { intervalMs: 1000 })
  return null
}

test('背景時不打 /terminal，回前景立刻補一次', async () => {
  resetStoreForTest()
  let reads = 0
  useStore.setState({
    readTerminal: async () => {
      reads += 1
      return { text: '', revision: null, truncated: false, source: 'visible', pane_id: null, columns: null, rows: null } as TerminalSnapshot
    },
  })
  setVisibility('visible')
  const timers = installManualClockTimers()
  try {
    await mount(<Probe botId="b1" />)
    assert.equal(reads, 1, '掛上去先讀一次')

    setVisibility('hidden')
    await act(async () => timers.clock.advance(5000))
    assert.equal(reads, 1, '背景：輪詢照排但不打 API')

    setVisibility('visible')
    await act(async () => {
      document.dispatchEvent(new Event('visibilitychange'))
    })
    assert.equal(reads, 2, '回前景：立刻補一次')

    await act(async () => timers.clock.advance(1000))
    assert.equal(reads, 3, '之後照常每 intervalMs 一次，不會變成兩條輪詢鏈')
  } finally {
    timers.restore()
    setVisibility('visible')
  }
})

test('回前景時前一趟還沒回來：等它回來立刻補一次，不變成兩條輪詢鏈；卸載後不補', async () => {
  resetStoreForTest()
  const pending: (() => void)[] = []
  useStore.setState({
    readTerminal: () =>
      new Promise<TerminalSnapshot>((resolve) => {
        pending.push(() => resolve({ text: '', revision: null, truncated: false, source: 'visible', pane_id: null, columns: null, rows: null } as TerminalSnapshot))
      }),
  })
  const show = () => act(async () => void document.dispatchEvent(new Event('visibilitychange')))
  setVisibility('visible')
  const timers = installManualClockTimers()
  try {
    await mount(<Probe botId="b1" />)
    await show()
    assert.equal(pending.length, 1, '前一趟還在路上，不同時讀兩趟')
    await act(async () => pending[0]())
    assert.equal(pending.length, 2, '回來後立刻補一次')

    await act(async () => pending[1]())
    assert.equal(pending.length, 2, '補過就回到一般間隔')
    await act(async () => timers.clock.advance(1000))
    assert.equal(pending.length, 3)

    await show()
    timers.restore()
    await unmountAll()
    await act(async () => pending[2]())
    assert.equal(pending.length, 3, '卸載後不再讀')
  } finally {
    timers.restore()
  }
})
