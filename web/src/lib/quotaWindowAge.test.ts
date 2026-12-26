import test from 'node:test'
import assert from 'node:assert/strict'
import { carriedOverAt, readingOverPeriod, windowUpdatedAt } from './quotaWindowAge.ts'

const T1 = '2026-09-24T10:00:00.000Z'
const T2 = '2026-09-24T12:00:00.000Z'

test('#540：observed_at 比整筆的 updated_at 舊＝這一桶是沿用上一份的', () => {
  assert.equal(carriedOverAt({ observed_at: T1 }, T2), T1)
  assert.equal(carriedOverAt({ observed_at: T2 }, T2), null)
})

test('#540：沒有或解不開的時間戳一律不標——不知道就不要亂講', () => {
  assert.equal(carriedOverAt({ observed_at: null }, T2), null, '舊 daemon 沒有這一欄')
  assert.equal(carriedOverAt(null, T2), null)
  assert.equal(carriedOverAt(undefined, T2), null)
  assert.equal(carriedOverAt({ observed_at: 'not-a-date' }, T2), null)
  assert.equal(carriedOverAt({ observed_at: T1 }, 'not-a-date'), null)
  assert.equal(carriedOverAt({ observed_at: T1 }, null), null)
  assert.equal(carriedOverAt({ observed_at: T2 }, T1), null)
})

test('每一格的時間：有 observed_at 用它，沒有退回整筆 updated_at，兩個都解不開就沒有', () => {
  assert.equal(windowUpdatedAt({ observed_at: T1 }, T2), T1)
  assert.equal(windowUpdatedAt({ observed_at: null }, T2), T2)
  assert.equal(windowUpdatedAt({ observed_at: 'not-a-date' }, T2), T2)
  assert.equal(windowUpdatedAt(null, T2), T2)
  assert.equal(windowUpdatedAt({ observed_at: null }, null), null)
  assert.equal(windowUpdatedAt(null, 'not-a-date'), null)
})

test('連續漏掉兩輪才算舊讀數：codex/agy/muse/grok 10 分鐘、claude 20 分鐘', () => {
  const now = Date.parse(T2)
  const minsAgo = (m: number) => new Date(now - m * 60_000).toISOString()
  assert.equal(readingOverPeriod('codex', minsAgo(6), now), false)
  assert.equal(readingOverPeriod('codex', minsAgo(10), now), false)
  assert.equal(readingOverPeriod('codex', minsAgo(11), now), true)
  assert.equal(readingOverPeriod('claude', minsAgo(11), now), false)
  assert.equal(readingOverPeriod('claude', minsAgo(20), now), false)
  assert.equal(readingOverPeriod('claude', minsAgo(21), now), true)
  assert.equal(readingOverPeriod('agy', minsAgo(10), now), false)
  assert.equal(readingOverPeriod('agy', minsAgo(11), now), true)
  assert.equal(readingOverPeriod('muse', minsAgo(10), now), false)
  assert.equal(readingOverPeriod('muse', minsAgo(11), now), true)
  assert.equal(readingOverPeriod('grok', minsAgo(10), now), false)
  assert.equal(readingOverPeriod('grok', minsAgo(11), now), true)
  assert.equal(readingOverPeriod('codex', 'not-a-date', now), false)
  assert.equal(readingOverPeriod('codex', '', now), false)
})
