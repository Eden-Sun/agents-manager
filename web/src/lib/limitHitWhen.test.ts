import { useStore } from '../store/store'
import test from 'node:test'
import assert from 'node:assert/strict'
import { limitHitMessage, limitHitWhen } from './limitHitWhen.ts'

test('被擋的重置時間：今天顯示時分，其他日期帶月日', () => {
  useStore.setState({ userTimeZone: Intl.DateTimeFormat().resolvedOptions().timeZone })
  const now = new Date(2026, 9, 11, 15, 0).getTime()
  assert.equal(limitHitWhen(new Date(2026, 9, 11, 18, 30).toISOString(), now), '18:30')
  assert.equal(limitHitWhen(new Date(2026, 9, 17, 9, 0).toISOString(), now), '10/17 09:00')
  assert.equal(limitHitWhen(new Date(2026, 9, 12, 0, 5).toISOString(), now), '10/12 00:05')
})

test('被擋的重置時間沒寫或讀不懂就回 null', () => {
  assert.equal(limitHitWhen(null), null)
  assert.equal(limitHitWhen(''), null)
  assert.equal(limitHitWhen('not a date'), null)
})

test('撞限訊息不照抄會過時的 Resets in 倒數，絕對時間由 until 顯示', () => {
  assert.equal(
    limitHitMessage('Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 10h30m31s.'),
    'Individual quota reached. Please upgrade your subscription to increase your limits.',
  )
  assert.equal(limitHitMessage("You've hit your usage limit · resets 5pm"), "You've hit your usage limit · resets 5pm")
  assert.equal(limitHitMessage(''), '')
})

test('跨年：去年的日子要帶年份，不然 1 月的重置會被讀成今年已過的日子', () => {
  useStore.setState({ userTimeZone: Intl.DateTimeFormat().resolvedOptions().timeZone })
  const now = new Date(2026, 11, 31, 22, 0).getTime()
  assert.equal(limitHitWhen(new Date(2027, 0, 1, 9, 0).toISOString(), now), '2027/1/1 09:00')
  assert.equal(limitHitWhen(new Date(2026, 11, 31, 23, 30).toISOString(), now), '23:30')
})
