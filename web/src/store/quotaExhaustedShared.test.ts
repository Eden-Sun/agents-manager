import test from 'node:test'
import assert from 'node:assert/strict'
import { mergeExhausted } from './quotaExhausted.ts'

test('分頁 B 勾 cc2 不會洗掉分頁 A 剛勾的 cc1', () => {
  const disk = { 'local|claude|cc1': null }
  const prevB = {}
  const nextB = { 'local|claude|cc2': 1_700_000_000_000 }
  assert.deepEqual(mergeExhausted(prevB, nextB, disk), { 'local|claude|cc1': null, 'local|claude|cc2': 1_700_000_000_000 })
})

test('解除只刪這個分頁動過的鍵，別的分頁新增的留著', () => {
  const disk = { 'local|claude|cc1': null, 'local|claude|cc3': null }
  const prev = { 'local|claude|cc1': null }
  assert.deepEqual(mergeExhausted(prev, {}, disk), { 'local|claude|cc3': null })
})

test('改了到期時間的鍵才覆寫，沒動的鍵跟著磁碟走', () => {
  const disk = { a: 5, b: null }
  assert.deepEqual(mergeExhausted({ a: 1, b: null }, { a: 1, b: null, c: null }, disk), { a: 5, b: null, c: null })
  assert.deepEqual(mergeExhausted({ a: 1 }, { a: 9 }, disk), { a: 9, b: null })
})
