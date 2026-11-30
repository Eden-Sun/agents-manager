import test from 'node:test'
import assert from 'node:assert/strict'
import { popMenuPlacement } from './popMenuPlacement'

const menu = { width: 150, height: 44 }

test('手機上靠左的 ⋯：選單靠左往右長，不出畫面左緣', () => {
  assert.deepEqual(popMenuPlacement({ left: 12, right: 40, top: 400 }, { width: 390 }, menu), { align: 'left', up: true })
})

test('靠右的 ⋯：選單靠右往左長', () => {
  assert.equal(popMenuPlacement({ left: 340, right: 368, top: 400 }, { width: 390 }, menu).align, 'right')
})

test('上方放不下才往下開', () => {
  assert.equal(popMenuPlacement({ left: 12, right: 40, top: 20 }, { width: 390 }, menu).up, false)
})
