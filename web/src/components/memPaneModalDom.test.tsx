import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { installManualClockTimers } from '../testing/manualClockTimers'
import { act, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import type { MemProcess } from '../api/types'
import { MemPaneModal } from './MemPaneModal'

before(setupDom)
afterEach(unmountAll)
after(async () => {
  await teardownDom()
})

const proc = { pane_id: 'p1', socket_path: null, argv: 'claude' } as unknown as MemProcess
const frame = (text: string) => new Response(JSON.stringify({ text, pane_id: 'p1', columns: 80, rows: 24 }), { status: 200 })

function holdPaneReads() {
  const orig = globalThis.fetch
  const calls = { n: 0 }
  const resolvers: Array<(r: Response) => void> = []
  globalThis.fetch = ((input: string) => {
    if (!String(input).includes('/mem/processes/pane')) return orig(input)
    calls.n += 1
    return new Promise<Response>((r) => resolvers.push(r))
  }) as typeof fetch
  return { calls, resolvers, restore: () => (globalThis.fetch = orig) }
}

test('上一趟還沒回來就不發下一趟', async () => {
  const timers = installManualClockTimers()
  try {
    const h = holdPaneReads()
    try {
      await mount(<MemPaneModal host="local" p={proc} onClose={() => {}} />)
      await act(async () => timers.clock.advance(4500))
      assert.equal(h.calls.n, 1, '兩個 2 秒週期過去，第一趟還沒回來：只有那一條在飛')
    } finally {
      h.restore()
    }
  } finally {
    timers.restore()
  }
})

test('回來之後才排下一趟，畫面是最後回來的那一張', async () => {
  const timers = installManualClockTimers()
  try {
    const h = holdPaneReads()
    try {
      await mount(<MemPaneModal host="local" p={proc} onClose={() => {}} />)
      await act(async () => timers.clock.advance(20))
      await act(async () => {
        h.resolvers[0](frame('frame-1'))
        await timers.clock.advance(20)
      })
      await act(async () => timers.clock.advance(2200))
      assert.equal(h.calls.n, 2, '第一趟回來後約 2 秒發第二趟')
      await act(async () => {
        h.resolvers[1](frame('frame-2'))
        await timers.clock.advance(20)
      })
      await act(async () => timers.clock.advance(50))
      assert.match(document.querySelector('.mem-pane-term')!.textContent ?? '', /frame-2/)
    } finally {
      h.restore()
    }
  } finally {
    timers.restore()
  }
})

test('回前景時上一趟還沒回來：等它回來就立刻補讀', async () => {
  const timers = installManualClockTimers()
  const h = holdPaneReads()
  try {
    await mount(<MemPaneModal host="local" p={proc} onClose={() => {}} />)
    await act(async () => void document.dispatchEvent(new Event('visibilitychange')))
    assert.equal(h.calls.n, 1)
    await act(async () => {
      h.resolvers[0](frame('frame-1'))
      await timers.clock.advance(20)
    })
    assert.equal(h.calls.n, 2)
  } finally {
    h.restore()
    timers.restore()
  }
})
