import test from 'node:test'
import assert from 'node:assert/strict'
import { ApiError } from '../api/types.ts'
import { deployNowNotice, deployVisible, lastAttemptWarning, runningText, type DeployStatus } from './deployNow.ts'

const status = (o: Partial<DeployStatus>): DeployStatus => ({
  live_sha: 'aaaa1111',
  target_sha: 'b'.repeat(40),
  target_short: 'bbbbbbbb',
  behind: 3,
  code_commits: 1,
  code_changed: true,
  commits: [],
  commits_truncated: false,
  running: null,
  working: [],
  log_path: '/x/daemon-update.log',
  kick_ready: true,
  error: null,
  last_attempt: null,
  ...o,
})

test('落後且有程式碼差異才出現按鈕', () => {
  assert.equal(deployVisible(null), false)
  assert.equal(deployVisible(status({})), true)
  assert.equal(deployVisible(status({ code_changed: false })), false)
  assert.equal(deployVisible(status({ behind: 0, code_changed: false })), false)
})

test('部署在跑時照樣出現（寫部署中），不因為差異算不出來就消失', () => {
  assert.equal(deployVisible(status({ code_changed: false, behind: 0, running: { kind: 'lease', resource: 'restart', owner: 'b1' } })), true)
  assert.match(runningText({ kind: 'lease', resource: 'restart', owner: 'b1' }), /b1.*restart/)
  assert.match(runningText({ kind: 'requested', sha: 'c'.repeat(40) }), /cccccccc/)
})

test('送出的結果分得清楚：開始了／已經在跑／不用部署／其他錯', () => {
  const ok = deployNowNotice({ short: 'bbbbbbbb', log_path: '/x/log' }, null)
  assert.equal(ok.level, 'info')
  assert.match(ok.text, /bbbbbbbb/)
  assert.match(ok.text, /見左上角「部署中」/)
  assert.ok(!ok.text.includes('/x/log'), ok.text)
  const busy = deployNowNotice(null, new ApiError(409, { error: 'conflict', reason: 'deploy_in_progress', message: '已經有部署在跑' }, 'x'))
  assert.deepEqual([busy.level, /沒有再開一趟/.test(busy.text), /已經有部署在跑/.test(busy.text)], ['error', true, true])
  const none = deployNowNotice(null, new ApiError(409, { error: 'conflict', reason: 'nothing_to_deploy', message: '只動到文件' }, 'x'))
  assert.equal(none.level, 'info')
  const older = deployNowNotice(null, new ApiError(409, { error: 'conflict', reason: 'target_older_than_live', message: '線上已經比要部署的這顆新，不會降版' }, 'x'))
  assert.equal(older.level, 'error')
  assert.match(older.text, /部署已拒絕.*不會降版/)
  const old = deployNowNotice(null, new ApiError(503, { reason: 'kick_outdated', message: '先 install 新版' }, 'x'))
  assert.match(old.text, /沒有開始：先 install 新版/)
  assert.match(deployNowNotice(null, new TypeError('Failed to fetch')).text, /Failed to fetch/)
})

test('上一次換版回滾時寫出 sha、原因與時間；同一顆 sha 另外提醒', () => {
  const when = (ms: number) => `T${ms}`
  const attempt = {
    sha: 'c'.repeat(40),
    started_at: '2026-11-30T02:00:00.000Z',
    finished_at: '2026-11-30T02:03:00.000Z',
    outcome: 'rolled_back',
    stage: 'supervisor',
    reason: 'supervisor status 不健康或未知（stopped）',
    detail: null,
  }
  assert.equal(lastAttemptWarning(status({}), when), null)
  assert.equal(lastAttemptWarning(status({ last_attempt: { ...attempt, outcome: 'deployed', reason: null } }), when), null)
  const w = lastAttemptWarning(status({ last_attempt: attempt }), when)
  assert.ok(w)
  assert.match(w.text, /cccccccc 已回滾：supervisor status 不健康或未知（stopped）/)
  assert.ok(w.text.includes(`T${Date.parse(attempt.finished_at)}`), w.text)
  assert.equal(w.sameTarget, false)
  assert.equal(lastAttemptWarning(status({ target_sha: 'c'.repeat(40), last_attempt: attempt }), when)?.sameTarget, true)
  const failed = lastAttemptWarning(status({ last_attempt: { ...attempt, outcome: 'rollback_failed' } }), when)
  assert.match(failed?.text ?? '', /回滾失敗.*人工處理/)
  assert.match(lastAttemptWarning(status({ last_attempt: { ...attempt, reason: null, finished_at: null, started_at: null } }), when)?.text ?? '', /原因不明.*時間不明/)
})
