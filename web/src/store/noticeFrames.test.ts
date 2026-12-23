import assert from 'node:assert/strict'
import test from 'node:test'
import { herdrRecoveryNotice, scheduleNotice } from './noticeFrames'

test('schedule_notice：依終態給一則通知，同一次執行的同一狀態重播不再給', () => {
  const base = { occurrence_id: 'occ-notice-frames-1', attempt_no: 1, schedule_code: 'S3', schedule_name: '早報' }
  const done = scheduleNotice({ ...base, status: 'done' })
  assert.equal(done?.kind, 'info')
  assert.match(done?.text ?? '', /S3 早報/)
  assert.equal(scheduleNotice({ ...base, status: 'done' }), null)
  const failed = scheduleNotice({ ...base, status: 'failed', error: 'boom' })
  assert.equal(failed?.kind, 'error')
  assert.match(failed?.text ?? '', /boom/)
  assert.equal(scheduleNotice({ ...base, attempt_no: 2, status: 'done', outcome: 'refused' })?.kind, 'error')
  assert.equal(scheduleNotice({ ...base, attempt_no: 3, status: 'unknown' })?.kind, 'error')
  assert.equal(scheduleNotice({ ...base, attempt_no: 4, status: 'running' }), null)
  assert.equal(scheduleNotice({ status: 'done' }), null)
  assert.equal(scheduleNotice('x'), null)
})

test('herdr_recovery_done：有失敗或達上限是 error，同一個 recovery_id 只給一次', () => {
  const ok = herdrRecoveryNotice({ recovery_id: 'rec-notice-frames-1', resumed: [{ name: 'a' }], failed: [], children_lost: [] })
  assert.equal(ok?.kind, 'info')
  assert.equal(herdrRecoveryNotice({ recovery_id: 'rec-notice-frames-1', resumed: [], failed: [], children_lost: [] }), null)
  const bad = herdrRecoveryNotice({ recovery_id: 'rec-notice-frames-2', resumed: [], failed: [{ name: 'b' }], children_lost: [] })
  assert.equal(bad?.kind, 'error')
  assert.match(bad?.text ?? '', /b/)
  assert.equal(herdrRecoveryNotice({ recovery_id: 'rec-notice-frames-3', resumed: [], failed: [], children_lost: [], limited: true })?.kind, 'error')
  assert.equal(herdrRecoveryNotice({ resumed: [] }), null)
})
