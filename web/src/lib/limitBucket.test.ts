import test from 'node:test'
import assert from 'node:assert/strict'
import { resolveBucketlessLimit } from './limitBucket.ts'

const NOW = Date.parse('2026-12-26T06:00:00Z')
const at = (msFromNow: number) => new Date(NOW + msFromNow).toISOString()
const HOUR = 3600_000
const MIN = 60_000

const base = {
  bucket: null,
  until: at(3 * HOUR + 20 * MIN),
  fiveHour: { used_pct: 100, resets_at: at(3 * HOUR + 20 * MIN + 59_000) },
  sevenDay: { used_pct: 16, resets_at: at(7 * 24 * HOUR) },
  kind: 'codex',
  nowMs: NOW,
}

test('規則 a：只有一窗的 resets_at 在 until 的 5 分鐘內，選該窗', () => {
  assert.equal(resolveBucketlessLimit(base), 'five_hour')
})

test('規則 a：until 附近是七天窗時，選七天窗', () => {
  assert.equal(resolveBucketlessLimit({
    ...base,
    until: at(2 * HOUR),
    fiveHour: { used_pct: 40, resets_at: at(4 * HOUR) },
    sevenDay: { used_pct: 16, resets_at: at(2 * HOUR + 4 * MIN) },
  }), 'seven_day')
})

test('規則 a 落空時用規則 b：只有一窗幾乎用滿且重置在未來', () => {
  assert.equal(resolveBucketlessLimit({
    bucket: null,
    until: at(10 * HOUR),
    fiveHour: { used_pct: 99.6, resets_at: at(2 * HOUR) },
    sevenDay: { used_pct: 16, resets_at: at(7 * 24 * HOUR) },
    kind: 'codex',
    nowMs: NOW,
  }), 'five_hour')
})

test('兩窗都用滿且規則 a 沒分出勝負：留空（整帳號）', () => {
  assert.equal(resolveBucketlessLimit({
    bucket: null,
    until: at(10 * HOUR),
    fiveHour: { used_pct: 100, resets_at: at(2 * HOUR) },
    sevenDay: { used_pct: 100, resets_at: at(3 * HOUR) },
    kind: 'codex',
    nowMs: NOW,
  }), null)
})

test('兩窗都用滿但規則 a 分得出：用規則 a', () => {
  assert.equal(resolveBucketlessLimit({
    ...base,
    sevenDay: { used_pct: 100, resets_at: at(7 * 24 * HOUR) },
  }), 'five_hour')
})

test('已給 bucket 永遠不改', () => {
  assert.equal(resolveBucketlessLimit({ ...base, bucket: 'seven_day' }), 'seven_day')
  assert.equal(resolveBucketlessLimit({ ...base, bucket: 'opus', kind: 'claude' }), 'opus')
})

test('agy 不猜：留空不動', () => {
  assert.equal(resolveBucketlessLimit({ ...base, kind: 'agy' }), null)
})

test('until 讀不出來：規則 a 跳過，規則 b 仍可分', () => {
  assert.equal(resolveBucketlessLimit({
    ...base,
    until: 'not-a-date',
  }), 'five_hour')
  assert.equal(resolveBucketlessLimit({
    bucket: null,
    until: null,
    fiveHour: { used_pct: 40, resets_at: at(2 * HOUR) },
    sevenDay: { used_pct: 16, resets_at: at(7 * 24 * HOUR) },
    kind: 'codex',
    nowMs: NOW,
  }), null)
})

test('規則 b 要求重置在未來：只剩過去時刻的滿窗不選', () => {
  assert.equal(resolveBucketlessLimit({
    bucket: null,
    until: at(10 * HOUR),
    fiveHour: { used_pct: 100, resets_at: at(-HOUR) },
    sevenDay: { used_pct: 16, resets_at: at(7 * 24 * HOUR) },
    kind: 'codex',
    nowMs: NOW,
  }), null)
})

test('沒有讀數的窗不參與判定', () => {
  assert.equal(resolveBucketlessLimit({
    bucket: null,
    until: at(2 * HOUR),
    fiveHour: null,
    sevenDay: { used_pct: 99.9, resets_at: at(3 * HOUR) },
    kind: 'codex',
    nowMs: NOW,
  }), 'seven_day')
  assert.equal(resolveBucketlessLimit({
    bucket: null,
    until: at(2 * HOUR),
    fiveHour: null,
    sevenDay: null,
    kind: 'codex',
    nowMs: NOW,
  }), null)
})
