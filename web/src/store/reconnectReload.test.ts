import test from 'node:test'
import assert from 'node:assert/strict'
import { requests, reset, routeDaemon } from './storeEnv.harness.ts'
import type { Bot, Project } from '../api/types.ts'

const { useStore, reloadLoadedConversations } = await import('./store.ts')

const bot = (id: string, extra: Partial<Bot> = {}) =>
  ({ id, name: id, project_id: 'p1', kind: 'claude', identity: null, ...extra }) as Bot
const project = () => ({ id: 'p1', label: 'p', path: '/p', host: 'local' }) as Project
const page = () => new Response(JSON.stringify({ messages: [], turns: [], has_more: false }), { status: 200 })
const flush = async () => {
  for (let i = 0; i < 5; i++) await new Promise<void>((r) => setImmediate(r))
}
const messagePaths = () => requests.map((r) => r.path).filter((p) => p.includes('/messages'))

function seed(ids: string[], selected: string | null) {
  reset()
  useStore.setState({
    projects: [project()],
    bots: ids.map((id) => bot(id)),
    loadedBots: Object.fromEntries(ids.map((id) => [id, true])),
    turns: {},
    botUnread: {},
    notices: [],
    selectedBotId: selected,
    selectedProjectId: null,
  })
}

test('重連重抓：先抓正在看的那顆，其餘最多三顆同時在途', async () => {
  seed(['b1', 'b2', 'b3', 'b4', 'b5', 'b6'], 'b4')
  let inFlight = 0
  let peak = 0
  const release: (() => void)[] = []
  routeDaemon(async () => {
    inFlight += 1
    peak = Math.max(peak, inFlight)
    await new Promise<void>((r) => release.push(r))
    inFlight -= 1
    return page()
  })
  const done = reloadLoadedConversations(useStore.getState)
  await flush()
  assert.match(messagePaths()[0], /\/bots\/b4\/messages/)
  assert.equal(messagePaths().length, 3)
  while (release.length > 0) {
    release.shift()!()
    await flush()
  }
  await done
  assert.equal(peak, 3)
  assert.deepEqual(messagePaths().map((p) => /bots\/(b\d)\//.exec(p)![1]).sort(), ['b1', 'b2', 'b3', 'b4', 'b5', 'b6'])
})

test('重連重抓進行中又來一輪：舊的那輪不再發新請求，由新的那輪補齊', async () => {
  seed(['b1', 'b2', 'b3', 'b4', 'b5', 'b6'], null)
  const release: (() => void)[] = []
  routeDaemon(async () => {
    await new Promise<void>((r) => release.push(r))
    return page()
  })
  const first = reloadLoadedConversations(useStore.getState)
  await flush()
  assert.equal(messagePaths().length, 3)
  const second = reloadLoadedConversations(useStore.getState)
  await flush()
  assert.equal(messagePaths().length, 6)
  while (release.length > 0) {
    release.shift()!()
    await flush()
  }
  await Promise.all([first, second])
  assert.equal(messagePaths().length, 9, '舊輪停在已送出的三個，新輪抓滿六顆')
})
