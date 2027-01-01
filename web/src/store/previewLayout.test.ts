import assert from 'node:assert/strict'
import { test } from 'node:test'
import { PREVIEW_COL_MIN, clampPreviewWidth, defaultPreviewWidth, parseOpenMap } from './previewLayout'

test('clampPreviewWidth: 下限 320、上限視窗 50%，放不下時下限優先', () => {
  assert.equal(clampPreviewWidth(100, 1600), PREVIEW_COL_MIN)
  assert.equal(clampPreviewWidth(5000, 1600), 800)
  assert.equal(clampPreviewWidth(700, 1600), 700)
  assert.equal(clampPreviewWidth(700, 400), PREVIEW_COL_MIN)
})

test('defaultPreviewWidth: 視窗的 40%，但要讓側欄、最小聊天欄與開著的暫存欄放得下', () => {
  assert.equal(defaultPreviewWidth(1600), 640)
  assert.equal(defaultPreviewWidth(1440), 576)
  assert.equal(defaultPreviewWidth(1280), 443)
  assert.equal(defaultPreviewWidth(1366), 518)
  assert.equal(defaultPreviewWidth(1367), 511)
  assert.equal(defaultPreviewWidth(1100), PREVIEW_COL_MIN)
})

test('parseOpenMap: 每顆 bot 各一格，壞資料當空、只認 true', () => {
  assert.deepEqual(parseOpenMap('{"a":true,"b":false,"c":1}'), { a: true })
  assert.deepEqual(parseOpenMap(null), {})
  assert.deepEqual(parseOpenMap('not json'), {})
  assert.deepEqual(parseOpenMap('[1]'), {})
})
