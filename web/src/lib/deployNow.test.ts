import test from 'node:test'
import assert from 'node:assert/strict'
import { ApiError } from '../api/types.ts'
import { autoDecisionWhy, candidateLabel, candidateStateOf, deployNowNotice, deployVisible, lastAttemptWarning, runningText, type DeployAutoDecision, type DeployStatus } from './deployNow.ts'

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
  auto_decision: null,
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

const dec = (o: Partial<DeployAutoDecision>): DeployAutoDecision => ({
  checked_at: '2026-12-05T04:58:00.000Z',
  next_check_at: '2026-12-05T05:03:00.000Z',
  outcome: 'waiting_ci',
  stage: null,
  detail: null,
  message: null,
  head_sha: null,
  live_sha: null,
  target_sha: null,
  candidates: [],
  stale: false,
  ...o,
})
const at = (ms: number) => new Date(ms).toISOString().slice(11, 16)

test('決定檔沒有或還沒有紀錄：不說原因', () => {
  assert.equal(autoDecisionWhy(status({ auto_decision: null }), false, at), null)
})

test('決定檔每個 outcome 一句白話，附下一次檢查時間', () => {
  const why = (d: Partial<DeployAutoDecision>, waiting = false) => autoDecisionWhy(status({ auto_decision: dec(d) }), waiting, at)
  const pending = [{ sha: '9f3c2a1d0b', state: 'pending' }]
  assert.deepEqual(why({ outcome: 'waiting_ci', candidates: pending }), { text: '最新的 commit 9f3c2a1d 的 ubuntu-ci 還在跑，等它有結果再換，05:03 再檢查', stale: false })
  assert.equal(why({ outcome: 'waiting_ci', candidates: [{ sha: '9f3c2a1d0b', state: 'none' }] })?.text, '最新的 commit 9f3c2a1d 還沒有 ubuntu-ci 結果，等它有結果再換，05:03 再檢查')
  assert.equal(why({ outcome: 'ci_failed', candidates: [{ sha: 'ef7a0a16ff', state: 'failure' }] })?.text, '最新的 commit ef7a0a16 的 ubuntu-ci 失敗，往回也沒有綠燈的 commit，等後面有通過的 commit，05:03 再檢查')
  assert.equal(why({ outcome: 'deploying', target_sha: 'ef7a0a16ff' })?.text, '正在建置或換版 ef7a0a16，05:03 再檢查')
  assert.equal(why({ outcome: 'build_failed', stage: 'web', target_sha: 'ef7a0a16ff' })?.text, '建置 ef7a0a16 失敗（web），下一輪會再試，05:03 再檢查')
  assert.equal(why({ outcome: 'rejected' })?.text, '往回的候選都是換上去被回滾過的版本，已跳過，不再自動挑它們，05:03 再檢查')
  assert.equal(why({ outcome: 'lookback_exhausted', candidates: [{ sha: 'a', state: 'none' }, { sha: 'b', state: 'none' }] })?.text, '往回看了 2 顆都沒有綠燈的 commit，還沒走到線上版本（綠燈的可能在更早的地方），05:03 再檢查')
  assert.equal(why({ outcome: 'no_code_change' })?.text, '線上之後沒有會進 binary 的差異，不用換版，05:03 再檢查')
  assert.equal(why({ outcome: 'check_failed', detail: 'gh rc=1' })?.text, '檢查失敗：gh rc=1，這輪不動，05:03 再檢查')
  assert.equal(why({ outcome: 'future_kind', message: '新的原因' })?.text, 'kick 回報的狀態「future_kind」：新的原因，05:03 再檢查')
  assert.equal(why({ outcome: 'no_code_change', next_check_at: null })?.text, '線上之後沒有會進 binary 的差異，不用換版')
})

test('deploy_wait 在等換版窗口時，說已建好在等', () => {
  assert.equal(
    autoDecisionWhy(status({ auto_decision: dec({ outcome: 'deploying', target_sha: 'ef7a0a16ff' }) }), true, at)?.text,
    '已建好，等換版時機（bot 正在送訊息）',
  )
})

test('決定檔超過 15 分鐘沒更新：標 stale，原因照說', () => {
  const r = autoDecisionWhy(status({ auto_decision: dec({ outcome: 'no_code_change', stale: true }) }), false, at)
  assert.deepEqual(r, { text: '線上之後沒有會進 binary 的差異，不用換版，05:03 再檢查', stale: true })
})

test('候選的 CI 狀態：依 commit 短 sha 對回候選，標籤白話', () => {
  const d = dec({ candidates: [{ sha: '9f3c2a1d0b', state: 'pending' }, { sha: '5e8d7c6aa1', state: 'error' }, { sha: '2b4a6c8001', state: 'rejected' }] })
  assert.equal(candidateStateOf(d, '9f3c2a1'), 'pending')
  assert.equal(candidateStateOf(d, '5e8d7c6'), 'error')
  assert.equal(candidateStateOf(d, '0000000'), null, '不在候選清單的 commit 不標')
  assert.equal(candidateStateOf(null, '9f3c2a1'), null)
  assert.equal(candidateLabel('pending'), '跑中')
  assert.equal(candidateLabel('error'), '失敗')
  assert.equal(candidateLabel('success'), '通過')
  assert.equal(candidateLabel('rejected'), '被回滾過')
  assert.equal(candidateLabel('none'), '沒有狀態')
})
