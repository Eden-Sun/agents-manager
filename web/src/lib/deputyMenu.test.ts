import test from 'node:test'
import assert from 'node:assert/strict'
import type { Bot, Project } from '../api/types'
import { DEPUTY_DEFAULT_AFTER_SEC, deputyMenuAction } from './deputyMenu'

const project = (over: Partial<Project> = {}) => ({ id: 'p1', mode: 'expert', deputy: null, ...over }) as Project
const bot = (over: Partial<Bot> = {}) => ({ id: 'spc', project_id: 'p1', role: 'specialist', parent_bot_id: null, ...over }) as Bot

test('專家模式專案裡的頂層專家：可設為副管理者，沒存過門檻用預設', () => {
  assert.deepEqual(deputyMenuAction(bot(), project()), {
    kind: 'set',
    replacesBotId: null,
    patch: { deputy: { bot_id: 'spc', after_sec: DEPUTY_DEFAULT_AFTER_SEC } },
  })
  assert.equal(DEPUTY_DEFAULT_AFTER_SEC, 180)
})

test('已有別的副管理者：沿用存的門檻並指出被取代的是誰', () => {
  assert.deepEqual(deputyMenuAction(bot(), project({ deputy: { bot_id: 'adv', after_sec: 90 } })), {
    kind: 'set',
    replacesBotId: 'adv',
    patch: { deputy: { bot_id: 'spc', after_sec: 90 } },
  })
})

test('自己就是副管理者：改成取消，送 null', () => {
  assert.deepEqual(deputyMenuAction(bot(), project({ deputy: { bot_id: 'spc', after_sec: 90 } })), {
    kind: 'clear',
    replacesBotId: null,
    patch: { deputy: null },
  })
})

test('不顯示：非專家模式、別的專案、沒載到專案', () => {
  assert.equal(deputyMenuAction(bot(), project({ mode: 'parent_child' })), null)
  assert.equal(deputyMenuAction(bot(), project({ mode: undefined })), null)
  assert.equal(deputyMenuAction(bot({ project_id: 'p2' }), project()), null)
  assert.equal(deputyMenuAction(bot(), undefined), null)
})

test('不顯示：專家以外的角色與子 agent', () => {
  for (const role of ['manager', 'executor', 'advisor', 'scheduler', null, undefined] as const) {
    assert.equal(deputyMenuAction(bot({ role }), project()), null, String(role))
  }
  assert.equal(deputyMenuAction(bot({ parent_bot_id: 'mgr' }), project()), null)
})

test('不是專家的副管理者也不出現取消', () => {
  assert.equal(deputyMenuAction(bot({ id: 'adv', role: 'advisor' }), project({ deputy: { bot_id: 'adv', after_sec: 90 } })), null)
})
