import test from 'node:test'
import assert from 'node:assert/strict'
import { cc1WeekFromUltra, fmtWorthUsd, quotaBarWorth, worthTimes } from './quotaBarWorth.ts'

test('claude Ultra 的 7d 與 Fable 各有一筆，帶量測日與預計調降日', () => {
  const week = quotaBarWorth('claude', 'Ultra', 'seven_day')
  const fable = quotaBarWorth('claude', 'Ultra', 'fable')
  assert.equal(week?.usdPerFull, 4500)
  assert.equal(fable?.usdPerFull, 2040)
  for (const e of [week, fable]) {
    assert.equal(e?.measuredOn, '2027-01-01')
    assert.equal(e?.nextChange, '2027-01-04')
  }
})

test('codex plus 的 5h 與 7d 各有一筆，沒有預計變動日', () => {
  assert.equal(quotaBarWorth('codex', 'plus', 'five_hour')?.usdPerFull, 17.5)
  assert.equal(quotaBarWorth('codex', 'plus', 'seven_day')?.usdPerFull, 110)
  assert.equal(quotaBarWorth('codex', 'plus', 'seven_day')?.nextChange, null)
  assert.equal(quotaBarWorth('codex', 'pro', 'seven_day'), null)
  assert.equal(quotaBarWorth('claude', 'Ultra', 'five_hour'), null)
})

test('其他方案、其他種類、沒有方案都查不到', () => {
  for (const plan of ['Max 20x', 'Pro', 'Team', 'other', '', null, undefined]) assert.equal(quotaBarWorth('claude', plan, 'seven_day'), null)
  for (const kind of ['codex', 'agy', 'grok', 'muse'] as const) assert.equal(quotaBarWorth(kind, 'Ultra', 'seven_day'), null)
})

test('金額格式：滿 1000 整數加千分位，未滿最多一位小數', () => {
  assert.equal(fmtWorthUsd(4500), '4,500')
  assert.equal(fmtWorthUsd(2040), '2,040')
  assert.equal(fmtWorthUsd(103), '103')
  assert.equal(fmtWorthUsd(16.5), '16.5')
})

test('cc1 依 Ultra 的比例推估：金額照月費縮放、倍數與 Ultra 相同、標成 derived；月費未填就沒有這一筆', () => {
  for (const [fee, usd] of [[20, 450], [100, 2250]] as const) {
    const [e] = cc1WeekFromUltra(fee)
    assert.equal(e?.usdPerFull, usd)
    assert.equal(e?.derived, true)
    assert.equal(worthTimes(e!), '96.4')
  }
  assert.deepEqual(cc1WeekFromUltra(null), [])
  assert.equal(quotaBarWorth('claude', 'Ultra', 'seven_day')?.derived, undefined)
})

test('推估那一筆只對得上方案 Team 的 claude cc1 的 7d', () => {
  const find = (kind: 'claude' | 'codex', plan: string, pool: 'five_hour' | 'seven_day' | 'fable', identity: string | null) => quotaBarWorth(kind, plan, pool, identity)
  assert.equal(find('claude', 'Team', 'seven_day', 'cc1')?.usdPerFull, 450)
  assert.equal(find('claude', 'Team', 'five_hour', 'cc1'), null)
  assert.equal(find('claude', 'Team', 'fable', 'cc1'), null)
  assert.equal(find('claude', 'Pro', 'seven_day', 'cc1'), null)
  assert.equal(find('claude', 'other', 'seven_day', 'cc1'), null)
  assert.equal(find('claude', 'Team', 'seven_day', 'cc2'), null)
  assert.equal(find('claude', 'Team', 'seven_day', null), null)
  assert.equal(find('codex', 'Team', 'seven_day', 'cc1'), null)
})

test('登記的月費：Ultra 200、plus 20 算出的倍數', () => {
  assert.equal(worthTimes(quotaBarWorth('claude', 'Ultra', 'seven_day')!), '96.4')
  assert.equal(worthTimes(quotaBarWorth('claude', 'Ultra', 'fable')!), '43.7')
  assert.equal(worthTimes(quotaBarWorth('codex', 'plus', 'seven_day')!), '23.6')
  assert.equal(worthTimes(quotaBarWorth('codex', 'plus', 'five_hour')!), null)
})

test('倍數＝整條價值 ÷（月費 × 7 / 30），一位小數；7d 與 Fable 都有，月費未定或 5h 沒有倍數', () => {
  const week = quotaBarWorth('claude', 'Ultra', 'seven_day')!
  const fable = quotaBarWorth('claude', 'Ultra', 'fable')!
  assert.equal(worthTimes({ ...week, monthlyFeeUsd: 300 }), '64.3')
  assert.equal(worthTimes({ ...week, monthlyFeeUsd: 30 }), '642.9')
  assert.equal(worthTimes({ ...week, monthlyFeeUsd: null }), null)
  assert.equal(worthTimes({ ...fable, monthlyFeeUsd: 300 }), '29.1')
  assert.equal(worthTimes({ ...fable, monthlyFeeUsd: null }), null)
  assert.equal(worthTimes({ ...quotaBarWorth('codex', 'plus', 'seven_day')!, monthlyFeeUsd: 30 }), '15.7')
  assert.equal(worthTimes({ ...quotaBarWorth('codex', 'plus', 'five_hour')!, monthlyFeeUsd: 30 }), null)
})
