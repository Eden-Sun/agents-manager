import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  claimAutoTranslate,
  getTranslation,
  MAX_REMEMBERED,
  resetTranslationStore,
  setTranslation,
} from './messageTranslationStore'

test('翻譯條目超過上限時最舊的被淘汰', () => {
  resetTranslationStore()
  for (let i = 0; i < MAX_REMEMBERED + 10; i++) {
    setTranslation(`m${i}`, { status: 'done', text: `t${i}`, show: true, cost: null, cached: false, model: 'm' })
  }
  assert.equal(getTranslation('m0').status, 'idle')
  const last = getTranslation(`m${MAX_REMEMBERED + 9}`)
  assert.equal(last.status, 'done')
})

test('自動翻譯已試集合超過上限時最舊的被淘汰', () => {
  resetTranslationStore()
  for (let i = 0; i < MAX_REMEMBERED + 10; i++) assert.equal(claimAutoTranslate(`a${i}`), true)
  assert.equal(claimAutoTranslate('a0'), true)
})

test('翻譯條目被淘汰時，自動翻譯已試紀錄也一起清掉，再開聊天室會重新問伺服器', () => {
  resetTranslationStore()
  assert.equal(claimAutoTranslate('m0'), true)
  assert.equal(claimAutoTranslate('m0'), false)
  for (let i = 0; i < MAX_REMEMBERED + 10; i++) {
    setTranslation(`m${i}`, { status: 'done', text: `t${i}`, show: true, cost: null, cached: false, model: 'm' })
  }
  assert.equal(getTranslation('m0').status, 'idle', 'm0 的翻譯條目已被淘汰')
  assert.equal(claimAutoTranslate('m0'), true, '淘汰時也要忘記已試過，伺服器快取會直接回答')
})
