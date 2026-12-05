import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { DeployWhy } from './DeployWhy'
import type { DeployAutoDecision, DeployStatus } from '../lib/deployNow'

afterEach(async () => {
  await unmountAll()
})
before(setupDom)
after(async () => {
  await teardownDom()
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

const status = (d: DeployAutoDecision | null): DeployStatus => ({
  live_sha: 'aaaa1111',
  target_sha: '9f3c2a1d0b7e4c5f8a6d2e1f0c9b8a7d6e5f4c3b',
  target_short: '9f3c2a1d',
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
  auto_decision: d,
})

const fmt = (ms: number) => new Date(ms).toISOString().slice(11, 16)
const pending = [{ sha: '9f3c2a1d0b', state: 'pending' }]

test('確認框最上面說明為什麼還沒自動部署：各 outcome 的白話原因', async () => {
  await mount(<DeployWhy status={status(dec({ candidates: pending }))} waiting={false} fmtWhen={fmt} />)
  const box = document.querySelector('.deploy-why')
  assert.ok(box, '有決定紀錄就要有說明區')
  assert.match(box.textContent ?? '', /為什麼還沒自動部署/)
  assert.match(box.textContent ?? '', /最新的 commit 9f3c2a1d 的 ubuntu-ci 還在跑/)
  assert.match(box.textContent ?? '', /05:03 再檢查/)
  assert.equal(box.classList.contains('stale'), false)
  await unmountAll()

  await mount(<DeployWhy status={status(dec({ outcome: 'ci_failed', candidates: [{ sha: '9f3c2a1d0b', state: 'failure' }] }))} waiting={false} fmtWhen={fmt} />)
  assert.match(document.querySelector('.deploy-why')?.textContent ?? '', /ubuntu-ci 失敗，往回也沒有綠燈的 commit/)
  await unmountAll()

  await mount(<DeployWhy status={status(dec({ outcome: 'deploying', target_sha: '9f3c2a1d0b' }))} waiting={false} fmtWhen={fmt} />)
  assert.match(document.querySelector('.deploy-why')?.textContent ?? '', /正在建置或換版 9f3c2a1d/)
  await unmountAll()

  await mount(<DeployWhy status={status(dec({ outcome: 'check_failed', detail: 'gh rc=1' }))} waiting={false} fmtWhen={fmt} />)
  assert.match(document.querySelector('.deploy-why')?.textContent ?? '', /檢查失敗：gh rc=1，這輪不動/)
  await unmountAll()

  await mount(<DeployWhy status={status(dec({ outcome: 'rejected' }))} waiting={false} fmtWhen={fmt} />)
  assert.match(document.querySelector('.deploy-why')?.textContent ?? '', /換上去被回滾過/)
  await unmountAll()
})

test('deploy_wait 在等換版窗口時，說明區改寫已建好在等', async () => {
  await mount(<DeployWhy status={status(dec({ outcome: 'deploying', target_sha: '9f3c2a1d0b' }))} waiting fmtWhen={fmt} />)
  assert.match(document.querySelector('.deploy-why')?.textContent ?? '', /已建好，等換版時機（bot 正在送訊息）/)
})

test('決定檔超過 15 分鐘沒更新：標 stale，另外提醒可能沒在跑', async () => {
  await mount(<DeployWhy status={status(dec({ stale: true, candidates: pending }))} waiting={false} fmtWhen={fmt} />)
  const box = document.querySelector('.deploy-why')
  assert.equal(box?.classList.contains('stale'), true)
  assert.match(box?.textContent ?? '', /自動部署 15 分鐘沒有回報，可能沒在跑/)
})

test('沒有決定紀錄：說明還沒有檢查紀錄，不假裝有原因', async () => {
  await mount(<DeployWhy status={status(null)} waiting={false} fmtWhen={fmt} />)
  assert.equal(document.querySelector('.deploy-why'), null)
  assert.match(document.querySelector('.deploy-why-none')?.textContent ?? '', /還沒有自動部署的檢查紀錄/)
})
