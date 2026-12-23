import test from 'node:test'
import assert from 'node:assert/strict'
import { installManualClockTimers } from '../testing/manualClockTimers'
import { SHARE_RETRY_MAX_MS, httpShareClient, shareRetryDelayMs } from './shareApi'

class FakeSource {
  static all: FakeSource[] = []
  onerror: (() => void) | null = null
  onopen: (() => void) | null = null
  closed = false
  url: string
  constructor(url: string) {
    this.url = url
    FakeSource.all.push(this)
  }
  addEventListener() {}
  close() {
    this.closed = true
  }
}

type Doc = { visibilityState: string; addEventListener: (t: string, f: () => void) => void; removeEventListener: (t: string, f: () => void) => void }

function env() {
  const g = globalThis as unknown as { EventSource?: unknown; document?: Doc }
  const prev = { es: g.EventSource, doc: g.document, random: Math.random }
  const listeners = new Set<() => void>()
  const doc: Doc = {
    visibilityState: 'visible',
    addEventListener: (_t, f) => void listeners.add(f),
    removeEventListener: (_t, f) => void listeners.delete(f),
  }
  FakeSource.all = []
  g.EventSource = FakeSource
  g.document = doc
  Math.random = () => 1
  const timers = installManualClockTimers()
  return {
    doc,
    clock: timers.clock,
    listeners,
    show: (state: string) => {
      doc.visibilityState = state
      for (const f of [...listeners]) f()
    },
    restore: () => {
      timers.restore()
      g.EventSource = prev.es
      g.document = prev.doc
      Math.random = prev.random
    },
  }
}

const events = () => ({ onMessage: () => {}, onStatus: () => {}, onDown: () => {} })
const last = () => FakeSource.all[FakeSource.all.length - 1]

test('重連間隔：4 秒起倍增、上限 60 秒、帶一半的抖動', () => {
  assert.equal(shareRetryDelayMs(0, 1), 4000)
  assert.equal(shareRetryDelayMs(0, 0), 2000)
  assert.equal(shareRetryDelayMs(1, 1), 8000)
  assert.equal(shareRetryDelayMs(3, 1), 32_000)
  assert.equal(shareRetryDelayMs(4, 1), SHARE_RETRY_MAX_MS)
  assert.equal(shareRetryDelayMs(500, 0), SHARE_RETRY_MAX_MS / 2)
})

test('事件流一直連不上：重連愈隔愈久，不是每 4 秒打一次；連上後從頭算', () => {
  const e = env()
  try {
    const stop = httpShareClient('tok_0123456789abcdef').subscribe(events())
    assert.equal(FakeSource.all.length, 1)
    last().onerror?.()
    e.clock.advance(3999)
    assert.equal(FakeSource.all.length, 1)
    e.clock.advance(1)
    assert.equal(FakeSource.all.length, 2)
    last().onerror?.()
    e.clock.advance(7999)
    assert.equal(FakeSource.all.length, 2)
    e.clock.advance(1)
    assert.equal(FakeSource.all.length, 3)
    for (let i = 0; i < 6; i++) {
      last().onerror?.()
      e.clock.advance(SHARE_RETRY_MAX_MS)
    }
    assert.equal(FakeSource.all.length, 9)
    last().onerror?.()
    e.clock.advance(SHARE_RETRY_MAX_MS - 1)
    assert.equal(FakeSource.all.length, 9, '封頂在 60 秒')
    e.clock.advance(1)
    assert.equal(FakeSource.all.length, 10)
    last().onopen?.()
    last().onerror?.()
    e.clock.advance(4000)
    assert.equal(FakeSource.all.length, 11, '連上過就回到 4 秒')
    stop()
    assert.equal(e.listeners.size, 0)
  } finally {
    e.restore()
  }
})

test('分頁在背景：不重連；回到前景立刻連一次', () => {
  const e = env()
  try {
    const stop = httpShareClient('tok_0123456789abcdef').subscribe(events())
    last().onerror?.()
    e.show('hidden')
    e.clock.advance(10 * SHARE_RETRY_MAX_MS)
    assert.equal(FakeSource.all.length, 1)
    e.show('visible')
    assert.equal(FakeSource.all.length, 2)
    e.show('visible')
    assert.equal(FakeSource.all.length, 2)
    stop()
    e.show('hidden')
    e.show('visible')
    assert.equal(FakeSource.all.length, 2)
  } finally {
    e.restore()
  }
})
