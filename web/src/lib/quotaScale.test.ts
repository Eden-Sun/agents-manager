import test from 'node:test'
import assert from 'node:assert/strict'
import { DAY_MS, THREE_DAYS_MS, WEEK_MS, scaledFillPct, scaledWindowName, weekScaleLabel, windowScale } from './quotaScale'

const NOW = Date.parse('2026-12-17T00:00:00.000Z')
const at = (ms: number) => new Date(NOW + ms).toISOString()

test('windowScale: 7d at or above 3d stays 1x with raw mark', () => {
  const s3 = windowScale(WEEK_MS, at(THREE_DAYS_MS), NOW)
  assert.equal(s3.unit, null)
  assert.equal(s3.factor, 1)
  assert.ok(Math.abs((s3.mark ?? 0) - (3 / 7) * 100) < 0.01)

  const s5 = windowScale(WEEK_MS, at(5 * DAY_MS), NOW)
  assert.equal(s5.unit, null)
  assert.equal(s5.factor, 1)
  assert.ok(Math.abs((s5.mark ?? 0) - (5 / 7) * 100) < 0.01)
})

test('windowScale: 7d below 3d and at or above 1d scales to 3d', () => {
  const s = windowScale(WEEK_MS, at(1.5 * DAY_MS), NOW)
  assert.equal(s.unit, '3d')
  assert.ok(Math.abs(s.factor - 7 / 3) < 0.0001)
  assert.ok(Math.abs((s.mark ?? 0) - 50) < 0.01)
  assert.ok(Math.abs((s.rawMark ?? 0) - (1.5 / 7) * 100) < 0.01)

  const s1 = windowScale(WEEK_MS, at(DAY_MS), NOW)
  assert.equal(s1.unit, '3d')
  assert.ok(Math.abs((s1.mark ?? 0) - (1 / 3) * 100) < 0.01)
})

test('windowScale: 7d below 1d scales to 1d', () => {
  const s = windowScale(WEEK_MS, at(12 * 3_600_000), NOW)
  assert.equal(s.unit, '1d')
  assert.equal(s.factor, 7)
  assert.ok(Math.abs((s.mark ?? 0) - 50) < 0.01)
  assert.ok(Math.abs((s.rawMark ?? 0) - (0.5 / 7) * 100) < 0.01)

  const s0 = windowScale(WEEK_MS, at(-1000), NOW)
  assert.equal(s0.unit, '1d')
  assert.equal(s0.factor, 7)
  assert.equal(s0.mark, 0)
  assert.equal(s0.rawMark, 0)
})

test('windowScale: 5h window never rescales to 3d/1d', () => {
  const FIVE_H = 5 * 3_600_000
  const s = windowScale(FIVE_H, at(2.5 * 3_600_000), NOW)
  assert.equal(s.unit, null)
  assert.equal(s.factor, 1)
  assert.ok(Math.abs((s.mark ?? 0) - 50) < 0.01)
})

test('windowScale: missing or invalid resetsAt returns null mark and 1x', () => {
  assert.deepEqual(windowScale(WEEK_MS, null, NOW), { unit: null, factor: 1, mark: null, rawMark: null })
  assert.deepEqual(windowScale(WEEK_MS, 'not-a-date', NOW), { unit: null, factor: 1, mark: null, rawMark: null })
})

test('scaledFillPct clamps to 0..100', () => {
  assert.equal(scaledFillPct(50, 7 / 3), 100)
  assert.ok(Math.abs(scaledFillPct(21, 7 / 3) - 49) < 0.01)
  assert.equal(scaledFillPct(10, 7), 70)
  assert.equal(scaledFillPct(20, 7), 100)
  assert.equal(scaledFillPct(-5, 7), 0)
})

test('scaledWindowName only renames 7d', () => {
  assert.equal(scaledWindowName('7d', '3d'), '3d')
  assert.equal(scaledWindowName('7d', '1d'), '1d')
  assert.equal(scaledWindowName('7d', null), '7d')
  assert.equal(scaledWindowName('F', '3d'), 'F')
  assert.equal(scaledWindowName('Ar', '1d'), 'Ar')
  assert.equal(scaledWindowName('週', '3d'), '週')
  assert.equal(scaledWindowName('5h', null), '5h')
})

test('weekScaleLabel: 7d above 3d, 3d below 3d, 1d below 1d, none when missing', () => {
  assert.equal(weekScaleLabel(at(5 * DAY_MS), NOW), '7d')
  assert.equal(weekScaleLabel(at(THREE_DAYS_MS), NOW), '7d')
  assert.equal(weekScaleLabel(at(2 * DAY_MS), NOW), '3d')
  assert.equal(weekScaleLabel(at(DAY_MS), NOW), '3d')
  assert.equal(weekScaleLabel(at(12 * 3_600_000), NOW), '1d')
  assert.equal(weekScaleLabel(null, NOW), '7d')
  assert.equal(weekScaleLabel('not-a-date', NOW), '7d')
})
