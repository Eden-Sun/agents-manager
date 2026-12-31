import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { installManualTimers } from '../testing/manualTimers'
import { resetStoreForTest, useStore } from './store'

beforeEach(() => {
  resetStoreForTest()
})

afterEach(() => {
  resetStoreForTest()
})

const notices = () => useStore.getState().notices

test('一般通知 6 秒後先淡出，再 200ms 從清單移除', async () => {
  const timers = installManualTimers()
  try {
    useStore.getState().notify('info', '一般通知')
    await timers.clock.advance(5999)
    assert.equal(notices()[0]?.leaving, undefined)
    await timers.clock.advance(1)
    assert.equal(notices()[0]?.leaving, true)
    await timers.clock.advance(200)
    assert.equal(notices().length, 0)
  } finally {
    timers.restore()
  }
})

test('帶 action 的通知也是 6 秒自動消失，不再是 15 秒', async () => {
  const timers = installManualTimers()
  try {
    useStore.getState().notify('info', '有新版本', { label: '更新', run: () => {} })
    await timers.clock.advance(6000)
    assert.equal(notices()[0]?.leaving, true)
    await timers.clock.advance(200)
    assert.equal(notices().length, 0)
  } finally {
    timers.restore()
  }
})

test('warn 通知與一般通知同樣 6 秒自動消失', async () => {
  const timers = installManualTimers()
  try {
    useStore.getState().notify('warn', '注意')
    await timers.clock.advance(6000)
    await timers.clock.advance(200)
    assert.equal(notices().length, 0)
  } finally {
    timers.restore()
  }
})

test('錯誤通知不自動消失，只能由 dismiss 關閉', async () => {
  const timers = installManualTimers()
  try {
    const id = useStore.getState().notify('error', '儲存失敗')
    await timers.clock.advance(10 * 60 * 1000)
    assert.equal(notices().length, 1)
    assert.equal(notices()[0]?.leaving, undefined)
    useStore.getState().dismiss(id)
    assert.equal(notices().length, 0)
  } finally {
    timers.restore()
  }
})

test('錯誤通知即使帶 action 也不自動消失', async () => {
  const timers = installManualTimers()
  try {
    useStore.getState().notify('error', '失敗', { label: '重試', run: () => {} })
    await timers.clock.advance(60000)
    assert.equal(notices()[0]?.leaving, undefined)
    assert.equal(notices().length, 1)
  } finally {
    timers.restore()
  }
})

test('暫停期間一般通知不倒數，恢復後照剩餘時間消失；錯誤通知不受影響', async () => {
  const timers = installManualTimers()
  try {
    useStore.getState().holdNotices()
    useStore.getState().notify('info', '暫停中')
    useStore.getState().notify('error', '暫停中的錯誤')
    await timers.clock.advance(60000)
    assert.equal(notices().length, 2)
    assert.equal(notices().find((n) => n.kind === 'info')?.leaving, undefined)
    useStore.getState().releaseNotices()
    await timers.clock.advance(6000)
    await timers.clock.advance(200)
    assert.deepEqual(
      notices().map((n) => n.kind),
      ['error'],
    )
  } finally {
    timers.restore()
  }
})

test('超過上限時先移除最舊的一般通知，錯誤通知保留', () => {
  const timers = installManualTimers()
  try {
    useStore.getState().notify('error', 'E1')
    useStore.getState().notify('info', 'I1')
    useStore.getState().notify('info', 'I2')
    useStore.getState().notify('info', 'I3')
    useStore.getState().notify('info', 'I4')
    assert.deepEqual(
      notices().map((n) => n.text),
      ['E1', 'I2', 'I3', 'I4'],
    )
  } finally {
    timers.restore()
  }
})

test('連續 5 個錯誤只留最新 4 個，最舊的錯誤先移除', () => {
  const timers = installManualTimers()
  try {
    for (const n of [1, 2, 3, 4, 5]) useStore.getState().notify('error', `E${n}`)
    assert.deepEqual(
      notices().map((n) => n.text),
      ['E2', 'E3', 'E4', 'E5'],
    )
    assert.equal(timers.clock.pending, 0, '錯誤通知不排自動消失 timer')
  } finally {
    timers.restore()
  }
})

test('4 個錯誤後的帶 action 一般通知會保留，移除最舊的錯誤，並照 6 秒消失', async () => {
  const timers = installManualTimers()
  try {
    for (const n of [1, 2, 3, 4]) useStore.getState().notify('error', `E${n}`)
    useStore.getState().notify('info', '有新版本', { label: '更新', run: () => {} })
    assert.deepEqual(
      notices().map((n) => n.text),
      ['E2', 'E3', 'E4', '有新版本'],
    )
    await timers.clock.advance(6000)
    await timers.clock.advance(200)
    assert.deepEqual(
      notices().map((n) => n.text),
      ['E2', 'E3', 'E4'],
    )
  } finally {
    timers.restore()
  }
})

test('被擠掉的一般通知不留下自動消失 timer', () => {
  const timers = installManualTimers()
  try {
    useStore.getState().notify('info', '舊的一般通知')
    for (const n of [1, 2, 3, 4]) useStore.getState().notify('error', `E${n}`)
    assert.deepEqual(
      notices().map((n) => n.text),
      ['E1', 'E2', 'E3', 'E4'],
    )
    assert.equal(timers.clock.pending, 0)
  } finally {
    timers.restore()
  }
})
