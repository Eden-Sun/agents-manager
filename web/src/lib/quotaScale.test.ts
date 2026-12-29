import test from 'node:test'
import assert from 'node:assert/strict'
import { DAY_MS, FIVE_HOUR_MS, HOUR_MS, THREE_DAYS_MS, WEEK_MS, fiveHourSoonMinutes, scaledFillPct, scaledWindowName, windowScale } from './quotaScale'

const NOW = Date.parse('2026-12-26T00:00:00.000Z')
const at = (ms: number) => new Date(NOW + ms).toISOString()

test('windowScale: 7d at or above 3 days stays unscaled', () => {
  const s3 = windowScale('7d', at(THREE_DAYS_MS), NOW)
  assert.equal(s3.unit, null)
  assert.equal(s3.factor, 1)
  assert.ok(Math.abs((s3.mark ?? 0) - (3 / 7) * 100) < 0.01)

  const sAbove = windowScale('7d', at(THREE_DAYS_MS + 1000), NOW)
  assert.equal(sAbove.unit, null)
  assert.equal(sAbove.factor, 1)

  const s5 = windowScale('7d', at(5 * DAY_MS), NOW)
  assert.equal(s5.unit, null)
  assert.equal(s5.factor, 1)
  assert.ok(Math.abs((s5.mark ?? 0) - (5 / 7) * 100) < 0.01)
})

test('windowScale: 7d just below 3 days and at or above 1 day scales to 3d', () => {
  const sBelow3 = windowScale('7d', at(THREE_DAYS_MS - 1000), NOW)
  assert.equal(sBelow3.unit, '3d')
  assert.ok(Math.abs(sBelow3.factor - 7 / 3) < 0.0001)
  assert.ok((sBelow3.mark ?? 0) > 99.9 && (sBelow3.mark ?? 0) <= 100)

  const sMid = windowScale('7d', at(1.5 * DAY_MS), NOW)
  assert.equal(sMid.unit, '3d')
  assert.ok(Math.abs(sMid.factor - 7 / 3) < 0.0001)
  assert.ok(Math.abs((sMid.mark ?? 0) - 50) < 0.01)

  const s1 = windowScale('7d', at(DAY_MS), NOW)
  assert.equal(s1.unit, '3d')
  assert.ok(Math.abs((s1.mark ?? 0) - (1 / 3) * 100) < 0.01)
})

test('windowScale: 7d just below 1 day scales to 1d', () => {
  const sBelow1 = windowScale('7d', at(DAY_MS - 1000), NOW)
  assert.equal(sBelow1.unit, '1d')
  assert.equal(sBelow1.factor, 7)
  assert.ok((sBelow1.mark ?? 0) > 99.9 && (sBelow1.mark ?? 0) <= 100)

  const sHalf = windowScale('7d', at(12 * 3_600_000), NOW)
  assert.equal(sHalf.unit, '1d')
  assert.equal(sHalf.factor, 7)
  assert.ok(Math.abs((sHalf.mark ?? 0) - 50) < 0.01)
})

test('windowScale: all weekly windows scale, 5h never scales', () => {
  for (const name of ['7d', '週', 'F', 'Ar']) {
    const s3 = windowScale(name, at(1.5 * DAY_MS), NOW)
    assert.equal(s3.unit, '3d', name)
    assert.ok(Math.abs((s3.mark ?? 0) - 50) < 0.01, name)
    const s1 = windowScale(name, at(12 * 3_600_000), NOW)
    assert.equal(s1.unit, '1d', name)
    assert.equal(s1.factor, 7, name)
    assert.ok(Math.abs((s1.mark ?? 0) - 50) < 0.01, name)
  }

  const s5h = windowScale('5h', at(2.5 * 3_600_000), NOW)
  assert.equal(s5h.unit, null)
  assert.equal(s5h.factor, 1)
  assert.ok(Math.abs((s5h.mark ?? 0) - 50) < 0.01)

  const s5hOver = windowScale('5h', at(FIVE_HOUR_MS * 2), NOW)
  assert.equal(s5hOver.mark, 100)
  const s7dOver = windowScale('7d', at(WEEK_MS * 2), NOW)
  assert.equal(s7dOver.unit, null)
  assert.equal(s7dOver.mark, 100)
})

test('windowScale: missing, invalid, or passed resetsAt stays unscaled with null mark', () => {
  for (const v of [null, undefined, '', 'not-a-date', at(0), at(-1000)]) {
    assert.deepEqual(windowScale('7d', v, NOW), { unit: null, factor: 1, mark: null })
    assert.deepEqual(windowScale('5h', v, NOW), { unit: null, factor: 1, mark: null })
  }
})

test('scaledFillPct clamps to 0..100', () => {
  assert.equal(scaledFillPct(50, 7 / 3), 100)
  assert.ok(Math.abs(scaledFillPct(21, 7 / 3) - 49) < 0.01)
  assert.equal(scaledFillPct(10, 7), 70)
  assert.equal(scaledFillPct(20, 7), 100)
  assert.equal(scaledFillPct(-5, 7), 0)
  assert.equal(scaledFillPct(0, 7), 0)
})

test('scaledWindowName renames 7d and 週 only', () => {
  assert.equal(scaledWindowName('7d', '3d'), '3d')
  assert.equal(scaledWindowName('7d', '1d'), '1d')
  assert.equal(scaledWindowName('7d', null), '7d')
  assert.equal(scaledWindowName('週', '3d'), '3d')
  assert.equal(scaledWindowName('週', '1d'), '1d')
  assert.equal(scaledWindowName('週', null), '週')
  assert.equal(scaledWindowName('F', '3d'), 'F')
  assert.equal(scaledWindowName('Fable', '1d'), 'Fable')
  assert.equal(scaledWindowName('Ar', '1d'), 'Ar')
  assert.equal(scaledWindowName('5h', null), '5h')
})

test('fiveHourSoonMinutes: under 60m returns 1..59, at or above 60m or <=0 or non-5h returns null', () => {
  const MIN = 60_000
  assert.equal(fiveHourSoonMinutes('5h', at(61 * MIN), NOW), null)
  assert.equal(fiveHourSoonMinutes('5h', at(HOUR_MS), NOW), null)
  assert.equal(fiveHourSoonMinutes('5h', at(59 * MIN + 59_000), NOW), 59)
  assert.equal(fiveHourSoonMinutes('5h', at(59 * MIN), NOW), 59)
  assert.equal(fiveHourSoonMinutes('5h', at(12 * MIN), NOW), 12)
  assert.equal(fiveHourSoonMinutes('5h', at(MIN), NOW), 1)
  assert.equal(fiveHourSoonMinutes('5h', at(20_000), NOW), 1)
  assert.equal(fiveHourSoonMinutes('5h', at(0), NOW), null)
  assert.equal(fiveHourSoonMinutes('5h', at(-MIN), NOW), null)
  assert.equal(fiveHourSoonMinutes('5h', null, NOW), null)
  assert.equal(fiveHourSoonMinutes('5h', 'bad', NOW), null)
  assert.equal(fiveHourSoonMinutes('7d', at(12 * MIN), NOW), null)
})

test('windowScale panel mode: weekly windows never rescale, mark sits on the 7-day axis', () => {
  const left = 2 * DAY_MS + 20 * HOUR_MS
  for (const name of ['7d', '週', 'F', 'Ar']) {
    const s = windowScale(name, at(left), NOW, false)
    assert.equal(s.unit, null, name)
    assert.equal(s.factor, 1, name)
    assert.ok(Math.abs((s.mark ?? 0) - (left / WEEK_MS) * 100) < 0.01, name)
    const soon = windowScale(name, at(12 * HOUR_MS), NOW, false)
    assert.equal(soon.unit, null, name)
    assert.equal(soon.factor, 1, name)
    assert.ok(Math.abs((soon.mark ?? 0) - (12 * HOUR_MS / WEEK_MS) * 100) < 0.01, name)
  }
})

test('windowScale panel mode: 5h and missing reset behave as before', () => {
  assert.deepEqual(windowScale('5h', at(FIVE_HOUR_MS / 2), NOW, false), windowScale('5h', at(FIVE_HOUR_MS / 2), NOW))
  assert.deepEqual(windowScale('7d', null, NOW, false), { unit: null, factor: 1, mark: null })
})
