import test from 'node:test'
import assert from 'node:assert/strict'
import { dispatchFrameForTest, useStore } from './store.ts'
import { reset } from './storeEnv.harness.ts'
import { agyKickstartNotice } from './agyKickstart.ts'

test('agy_kickstart：開窗與叫醒排隊各跳一則 info，帶身分、主機與台北時間的下次重置', () => {
  const kicked = agyKickstartNotice({ host: 'local', identity: 'ag1', mode: 'kicked', next_reset: '2026-12-12T02:00:00.000Z' })
  assert.equal(kicked?.kind, 'info')
  assert.equal(kicked?.text, 'AGY（ag1@本機）7d 額度已重置，已自動開始使用（下次重置 12/12 10:00 (+8)）')
  const released = agyKickstartNotice({ host: 'm4p', identity: 'ag2', mode: 'released', next_reset: '2026-12-12T02:00:00.000Z' })
  assert.equal(released?.text, 'AGY（ag2@m4p）7d 額度已重置，已叫醒排隊中的工作（下次重置 12/12 10:00 (+8)）')
})

test('agy_kickstart：失敗是 error，帶原因；沒有 mode 或缺身分就不跳', () => {
  const failed = agyKickstartNotice({ host: 'local', identity: 'ag1', mode: 'failed', error: 'agy 未登入，需要重新登入' })
  assert.equal(failed?.kind, 'error')
  assert.match(failed!.text, /自動開窗失敗：agy 未登入，需要重新登入$/)
  assert.equal(agyKickstartNotice({ host: 'local', mode: 'kicked' }), null)
  assert.equal(agyKickstartNotice({ host: 'local', identity: 'ag1', mode: 'other' }), null)
})

test('agy_kickstart 經 WS 進來會跳 toast', () => {
  reset()
  useStore.setState({ notices: [] })
  dispatchFrameForTest({ type: 'agy_kickstart', data: { host: 'local', identity: 'ag1', mode: 'kicked', next_reset: null } })
  assert.ok(useStore.getState().notices.some((n) => n.text.includes('已自動開始使用')))
})
