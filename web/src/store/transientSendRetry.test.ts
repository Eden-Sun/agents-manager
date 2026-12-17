import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { reset, requests, routeDaemon } from './storeEnv.harness.ts'
import type { Bot, Project } from '../api/types.ts'

const { useStore } = await import('./store.ts')
const { setRetryWaitForTest, TRANSIENT_RETRY_DELAYS_MS } = await import('./transientSendRetry.ts')

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status })
const notSent = (reason: string, extra: Record<string, unknown> = { retryable: true, sent: false }) =>
  json({ error: 'conflict', reason, run_id: 'r1', ...extra }, 409)
const accepted = () => json({ turn_id: 't1', message_id: 'm1', delivery: 'pending' }, 202)

const bot = { id: 'b1', name: 'b1', project_id: 'p1', kind: 'claude' } as Bot
const project = { id: 'p1', path: '/p1', label: 'p1', host: 'local' } as Project
const TEXT = '請把這段逐字稿整理成三點'

function seed(draft = TEXT) {
  reset()
  useStore.setState({
    bots: [bot],
    projects: [project],
    runs: { b1: { id: 'r1', bot_id: 'b1', state: 'running', agent_status: 'idle' } as never },
    turns: {},
    messages: {},
    drafts: { 'bot:b1': draft },
  } as never)
}

function promptReplies(...responses: Array<() => Response>) {
  let i = 0
  routeDaemon((req) => {
    if (req.method !== 'POST') return json({})
    return responses[Math.min(i++, responses.length - 1)]()
  })
}

const promptPosts = () => requests.filter((r) => r.method === 'POST' && r.path === '/api/bots/b1/prompt')
const errorNotices = () => useStore.getState().notices.filter((n) => n.kind === 'error')

let waits: number[] = []
function recordWaits(onWait?: () => void) {
  waits = []
  setRetryWaitForTest(async (ms) => {
    waits.push(ms)
    onWait?.()
  })
}

afterEach(() => setRetryWaitForTest(null))

test('composer_unreadable 兩次後成功：自動重試、沿用同一個 client_request_id、只送出一次、沒有錯誤提示', async () => {
  seed()
  recordWaits()
  promptReplies(() => notSent('composer_unreadable'), () => notSent('composer_unreadable'), accepted)
  const ok = await useStore.getState().sendPrompt('b1', TEXT)
  assert.equal(ok, true)
  assert.equal(promptPosts().length, 3)
  const crids = new Set(promptPosts().map((r) => (r.body as { client_request_id: string }).client_request_id))
  assert.equal(crids.size, 1)
  assert.deepEqual(waits, TRANSIENT_RETRY_DELAYS_MS.slice(0, 2))
  assert.equal(errorNotices().length, 0)
  assert.equal(useStore.getState().promptRetry.b1, undefined)
})

test('composer_busy 不重試：只送一次，走既有的草稿提示（不是重試中）', async () => {
  seed()
  recordWaits()
  promptReplies(() => notSent('composer_busy'), accepted)
  assert.equal(await useStore.getState().sendPrompt('b1', TEXT), false)
  assert.equal(promptPosts().length, 1)
  assert.deepEqual(waits, [])
  assert.ok(useStore.getState().composerDrafts.b1, 'the existing draft-block banner')
  assert.equal(useStore.getState().promptRetry.b1, undefined)
})

test('不可重試的錯誤不重試：retryable=false，或回應沒有 sent:false', async () => {
  for (const extra of [{ retryable: false, sent: false }, { retryable: true }]) {
    seed()
    recordWaits()
    promptReplies(() => notSent('composer_unreadable', extra), accepted)
    assert.equal(await useStore.getState().sendPrompt('b1', TEXT), false)
    assert.equal(promptPosts().length, 1)
    assert.deepEqual(waits, [])
  }
})

test('等待重試期間使用者改了草稿：取消重試，草稿保留使用者的修改', async () => {
  seed()
  recordWaits(() => useStore.setState((s) => ({ drafts: { ...s.drafts, 'bot:b1': '改過的草稿' } })))
  promptReplies(() => notSent('composer_unreadable'), accepted)
  assert.equal(await useStore.getState().sendPrompt('b1', TEXT), false)
  assert.equal(promptPosts().length, 1)
  assert.equal(errorNotices().length, 1)
  assert.equal(useStore.getState().drafts['bot:b1'], '改過的草稿')
})

test('三次重試都失敗：最後才顯示原本的錯誤，草稿原樣保留', async () => {
  seed()
  recordWaits()
  promptReplies(() => notSent('composer_unreadable'))
  assert.equal(await useStore.getState().sendPrompt('b1', TEXT), false)
  assert.equal(promptPosts().length, 1 + TRANSIENT_RETRY_DELAYS_MS.length)
  assert.equal(errorNotices().length, 1)
  assert.equal(useStore.getState().drafts['bot:b1'], TEXT)
  assert.equal(useStore.getState().promptRetry.b1, undefined)
})
