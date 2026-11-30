import test from 'node:test'
import assert from 'node:assert/strict'
import { interruptSuffix, phoneAskTurn, turnEndOf, turnEnds, withdrawnNote } from './turnEndNote.ts'

const m = (id: string, role: string, turn: string, content = '') => ({ id, role, turn_id: turn, content }) as never

test('completed 回合後面有被撤回／中斷的新訊息：不顯示舊題', () => {
  const list = [m('u0', 'user', 'old'), m('a0', 'assistant', 'old'), m('u1', 'user', 't1'), m('s1', 'system', 't1', 'interrupted by user')]
  assert.equal(phoneAskTurn(list, 'old'), null)
  assert.equal(phoneAskTurn(list.slice(0, 2), 'old'), 'old')
  assert.equal(phoneAskTurn([...list.slice(0, 2), m('s9', 'system', 'old', 'x')], 'old'), 'old', '系統訊息不算新提問')
  assert.equal(phoneAskTurn(list, null), null)
})

test('辨認撤回與中斷的系統說明', () => {
  assert.equal(turnEndOf('interrupted by user'), 'interrupted')
  assert.equal(turnEndOf('interrupted by user（在 daemon 重啟之前；重啟時照 session log 補收）'), 'interrupted')
  assert.equal(turnEndOf('已撤回「分析後派給child」：還沒送出，已放回輸入框。'), 'withdrawn')
  assert.equal(turnEndOf('使用者取消了這一則：bot 忙碌時先排進佇列，還沒送出，不會再送。'), 'withdrawn')
  assert.equal(turnEndOf('使用者撤回了這則 daemon 自動通知：沒有送出，不會再送。'), null, 'daemon 通知不是使用者泡泡')
  assert.equal(turnEndOf('別的系統訊息'), null)
  assert.equal(interruptSuffix('interrupted by user'), '')
  assert.equal(interruptSuffix('interrupted by user（重啟補收）'), '（重啟補收）')
  assert.equal(interruptSuffix('已撤回'), null)
})

test('turnEnds 依回合標記', () => {
  const ends = turnEnds([m('u1', 'user', 't1'), m('s1', 'system', 't1', 'interrupted by user'), m('u2', 'user', 't2'), m('s2', 'system', 't2', '已撤回「x」：還沒送出，已放回輸入框。')])
  assert.equal(ends.get('t1'), 'interrupted')
  assert.equal(ends.get('t2'), 'withdrawn')
})

test('撤回文案與 daemon 同一句', () => {
  assert.equal(withdrawnNote('分析後派給child', false), '已撤回「分析後派給child」：還沒送出，已放回輸入框。')
  assert.equal(withdrawnNote('一二三四五六七八九十\n一二三四五六七八九十多', true), '已撤回「一二三四五六七八九十 一二三四五六七八九…」：bot 還沒起來，這則還沒送出，已放回輸入框。')
  assert.equal(withdrawnNote('  ', false), '已撤回這一則：還沒送出，已放回輸入框。')
})
