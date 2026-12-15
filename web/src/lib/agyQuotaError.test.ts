import { test } from 'node:test'
import assert from 'node:assert/strict'
import { toToolMap } from '../api/normalize'
import { agyQuotaErrorText, agyOwnQuotaError, gaugePlaceholderKey } from './agyQuotaError'

test('quota_error 只在 daemon 帶了才出現，登入旗標不受影響', () => {
  const none = toToolMap({ agy: { installed: true, logged_in: true } })
  assert.equal(none.agy.quota_error, undefined)
  const withErr = toToolMap({
    agy: { installed: true, logged_in: true, quota_error: { reason: 'timeout', message: 'did not finish', at: '2026-10-07T01:00:00.000Z' } },
  })
  assert.equal(withErr.agy.logged_in, true)
  assert.deepEqual(withErr.agy.quota_error, { reason: 'timeout', message: 'did not finish', at: '2026-10-07T01:00:00.000Z' })
  assert.equal(toToolMap({ agy: { installed: true, quota_error: 'x' } }).agy.quota_error, undefined)
  assert.equal(toToolMap({ agy: { installed: true, quota_error: { message: 'm' } } }).agy.quota_error, undefined)
})

test('各種原因都有人話，沒見過的原因退回 daemon 的訊息', () => {
  const e = (reason: string, message = 'raw') => ({ reason, message, at: '2026-10-07T01:00:00.000Z' })
  assert.match(agyQuotaErrorText(e('timeout')), /逾時/)
  assert.match(agyQuotaErrorText(e('unreadable')), /讀不懂/)
  assert.match(agyQuotaErrorText(e('exit')), /失敗/)
  assert.match(agyQuotaErrorText(e('pane')), /pane/)
  assert.equal(agyQuotaErrorText(e('something-new', 'raw detail')), 'raw detail')
})

test('verify 說人話：要求先在瀏覽器驗證，不是未登入', () => {
  const v = agyQuotaErrorText({ reason: 'verify', message: 'raw', at: '2026-12-04T01:00:00.000Z' })
  assert.match(v, /驗證/)
  assert.doesNotMatch(v, /raw/)
})

test('agy 預設帳號的錯誤只給預設帳號的格子；ag2 不受 ag0 影響', () => {
  const err = { reason: 'verify', message: 'm', at: '2026-12-04T01:00:00.000Z' }
  const tools = toToolMap({ agy: { installed: true, logged_in: true, quota_error: err } })
  assert.deepEqual(agyOwnQuotaError({ kind: 'agy', identity: null }, tools), err)
  assert.equal(agyOwnQuotaError({ kind: 'agy', identity: 'ag2' }, tools), null)
  assert.equal(agyOwnQuotaError({ kind: 'claude', identity: null }, tools), null)
  assert.equal(agyOwnQuotaError({ kind: 'agy', identity: null }, toToolMap({ agy: { installed: true, logged_in: true } })), null)
})

test('格子的佔位字：驗證→需驗證；其他錯誤→查詢失敗；沒有錯誤→查詢中；未登入與未安裝先於錯誤', () => {
  const err = (reason: string) => ({ reason, message: 'm', at: '2026-12-04T01:00:00.000Z' })
  const base = { missing: false, loggedOut: false, unsupported: false }
  assert.equal(gaugePlaceholderKey({ ...base, quotaError: err('verify') }), '需驗證')
  assert.equal(gaugePlaceholderKey({ ...base, quotaError: err('exit') }), '查詢失敗')
  assert.equal(gaugePlaceholderKey({ ...base, quotaError: null }), '查詢中…')
  assert.equal(gaugePlaceholderKey({ ...base, loggedIn: true, quotaError: null }), '尚無用量資料')
  assert.equal(gaugePlaceholderKey({ ...base, loggedOut: true, quotaError: err('verify') }), '未登入')
  assert.equal(gaugePlaceholderKey({ ...base, missing: true, quotaError: err('verify') }), '未安裝')
  assert.equal(gaugePlaceholderKey({ ...base, unsupported: true, quotaError: null }), '不支援')
})
