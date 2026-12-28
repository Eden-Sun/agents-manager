import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { installManualClockTimers } from '../testing/manualClockTimers'
import { mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { usePollWhileVisible } from './usePollWhileVisible'

before(setupDom)
afterEach(unmountAll)
after(teardownDom)

function setVisibility(v: 'visible' | 'hidden') {
  Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => v })
  document.dispatchEvent(new Event('visibilitychange'))
}

function Probe({ onTick, opts }: { onTick: () => void | Promise<unknown>; opts?: { onlineOnly?: boolean; inFlightGuard?: boolean } }) {
  usePollWhileVisible(onTick, 30_000, opts)
  return null
}

function setOnline(v: boolean) {
  Object.defineProperty(navigator, 'onLine', { configurable: true, get: () => v })
}

async function flushMicrotasks() {
  await Promise.resolve()
  await Promise.resolve()
  await Promise.resolve()
}

test('背景分頁不打：十拍都不跑；回前景補一次；之後照拍子跑', async () => {
  const { clock, restore } = installManualClockTimers()
  let ticks = 0
  try {
    setVisibility('hidden')
    await mount(<Probe onTick={() => { ticks += 1 }} />)
    clock.advance(30_000 * 10)
    assert.equal(ticks, 0, '背景時每一拍都該跳過')

    setVisibility('visible')
    assert.equal(ticks, 1, '回到前景立刻補一次')

    clock.advance(30_000)
    assert.equal(ticks, 2, '前景之後照原本的拍子')
  } finally {
    restore()
  }
})

test('卸載後計時器與 visibilitychange 監聽都拿掉', async () => {
  const { clock, restore } = installManualClockTimers()
  let ticks = 0
  try {
    setVisibility('visible')
    await mount(<Probe onTick={() => { ticks += 1 }} />)
    clock.advance(30_000)
    assert.equal(ticks, 1)
    await unmountAll()
    clock.advance(30_000 * 5)
    setVisibility('visible')
    assert.equal(ticks, 1, '卸載後不該再跑')
  } finally {
    restore()
  }
})

test('onlineOnly：離線時前景也不打；online 事件回來立刻補一次', async () => {
  const { clock, restore } = installManualClockTimers()
  let ticks = 0
  try {
    setVisibility('visible')
    setOnline(false)
    await mount(<Probe onTick={() => { ticks += 1 }} opts={{ onlineOnly: true }} />)
    clock.advance(30_000 * 3)
    assert.equal(ticks, 0, '離線時每一拍都該跳過')

    setOnline(true)
    window.dispatchEvent(new Event('online'))
    assert.equal(ticks, 1, 'online 事件立刻補一次')

    clock.advance(30_000)
    assert.equal(ticks, 2, 'online 之後照拍子跑')
  } finally {
    setOnline(true)
    restore()
  }
})

test('inFlightGuard：前一拍還在飛時後面的拍子跳過；飛完才繼續', async () => {
  const { clock, restore } = installManualClockTimers()
  let ticks = 0
  const releaseBox: { fn: (() => void) | null } = { fn: null }
  try {
    setVisibility('visible')
    setOnline(true)
    await mount(
      <Probe
        onTick={() => {
          ticks += 1
          return new Promise<void>((r) => {
            releaseBox.fn = r
          })
        }}
        opts={{ inFlightGuard: true }}
      />,
    )
    clock.advance(30_000)
    assert.equal(ticks, 1)
    clock.advance(30_000 * 3)
    assert.equal(ticks, 1, '前一拍未完成時不該再打')

    releaseBox.fn?.()
    await flushMicrotasks()
    clock.advance(30_000)
    assert.equal(ticks, 2, '前一拍完成後下一拍才跑')
  } finally {
    restore()
  }
})

test('inFlightGuard：未完成時的回前景排一次補跑，多次喚醒也只補一次', async () => {
  const { clock, restore } = installManualClockTimers()
  let ticks = 0
  const releases: Array<() => void> = []
  try {
    setVisibility('visible')
    setOnline(true)
    await mount(
      <Probe
        onTick={() => {
          ticks += 1
          return new Promise<void>((r) => releases.push(r))
        }}
        opts={{ inFlightGuard: true }}
      />,
    )
    await clock.advance(30_000)
    assert.equal(ticks, 1)

    setVisibility('hidden')
    setVisibility('visible')
    setVisibility('visible')
    await flushMicrotasks()
    assert.equal(ticks, 1, '未完成時回前景不立即重打')

    releases[0]()
    await flushMicrotasks()
    assert.equal(ticks, 2, '未完成的請求結束後補跑一次')
  } finally {
    restore()
  }
})
