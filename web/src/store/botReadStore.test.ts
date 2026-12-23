import test from 'node:test'
import assert from 'node:assert/strict'
import { requests, reset, routeDaemon } from './storeEnv.harness.ts'
import type { Bot, Project } from '../api/types.ts'

const { useStore, dispatchFrameForTest } = await import('./store.ts')

const bot = (id: string, extra: Partial<Bot> = {}) =>
  ({ id, name: id, project_id: 'p1', kind: 'claude', identity: null, ...extra }) as Bot
const project = () => ({ id: 'p1', label: 'p', path: '/p', host: 'local' }) as Project
const flush = async () => {
  for (let i = 0; i < 5; i++) await new Promise<void>((r) => setImmediate(r))
}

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

test('bot_read 就地更新已讀與未讀，不重抓 /api/state', async () => {
  seed(['b1', 'b2'], null)
  useStore.setState({ bots: [bot('b1', { unread: 2 }), bot('b2', { unread: 1 })], botUnread: { b1: 2, b2: 1 } })
  routeDaemon(() => new Response('{}', { status: 200 }))
  dispatchFrameForTest({ type: 'bot_read', data: { bot_id: 'b1', unread: 0, read_mark: { at: '2026-12-23T00:00:00Z', id: 'm1', seq: 4 } } })
  await flush()
  assert.deepEqual(useStore.getState().botUnread, { b2: 1 })
  assert.deepEqual(useStore.getState().bots[0].read_mark, { at: '2026-12-23T00:00:00Z', id: 'm1', seq: 4 })
  assert.equal(requests.some((r) => r.path.endsWith('/api/state')), false)
})

test('bot_read 指到不認得的 bot：退回整份重抓', async () => {
  seed(['b1'], null)
  routeDaemon(() => new Response('{}', { status: 200 }))
  dispatchFrameForTest({ type: 'bot_read', data: { bot_id: 'gone', unread: 0, read_mark: { at: '2026-12-23T00:00:00Z', id: 'm1' } } })
  await flush()
  assert.equal(requests.some((r) => r.path.endsWith('/api/state')), true)
})
