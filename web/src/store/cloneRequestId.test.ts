import test from 'node:test'
import assert from 'node:assert/strict'
import { requests, reset, routeDaemon } from './storeEnv.harness.ts'
import type { Bot, Project } from '../api/types.ts'

const { useStore } = await import('./store.ts')

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status })
const project = () => ({ id: 'p1', label: 'p', path: '/p', host: 'local' }) as Project
const bot = (id: string) => ({ id, name: id, project_id: 'p1', kind: 'claude', identity: null }) as Bot

test('cloneBot 被 daemon 以 request_id_reused 拒絕後，下一次用新的 client_request_id', async () => {
  reset()
  routeDaemon((r) => {
    if (r.path.endsWith('/projects/p1/bots') && r.method === 'POST') return json({ error: 'conflict', reason: 'request_id_reused' }, 409)
    return json({})
  })
  useStore.setState({ bots: [bot('b1')], projects: [project()], selectedBotId: 'b1' } as never)
  assert.equal(await useStore.getState().cloneBot('b1'), null)
  assert.equal(await useStore.getState().cloneBot('b1'), null)
  const ids = requests
    .filter((r) => r.path.endsWith('/projects/p1/bots') && r.method === 'POST')
    .map((r) => (r.body as { client_request_id?: string }).client_request_id)
  assert.equal(ids.length, 2)
  assert.notEqual(ids[0], ids[1])
})

async function cloneIdsOnError(status: number, body: unknown): Promise<(string | undefined)[]> {
  reset()
  routeDaemon((r) => {
    if (r.path.endsWith('/projects/p1/bots') && r.method === 'POST') return json(body, status)
    return json({})
  })
  useStore.setState({ bots: [bot('b1')], projects: [project()], selectedBotId: 'b1' } as never)
  assert.equal(await useStore.getState().cloneBot('b1'), null)
  assert.equal(await useStore.getState().cloneBot('b1'), null)
  return requests
    .filter((r) => r.path.endsWith('/projects/p1/bots') && r.method === 'POST')
    .map((r) => (r.body as { client_request_id?: string }).client_request_id)
}

test('cloneBot 被 daemon 明確拒絕（400）後，下一次用新的 client_request_id', async () => {
  const ids = await cloneIdsOnError(400, { error: 'bad_request', message: 'name taken' })
  assert.equal(ids.length, 2)
  assert.notEqual(ids[0], ids[1])
})

test('cloneBot 遇到 gateway 錯誤（結果不明）時保留 client_request_id', async () => {
  const ids = await cloneIdsOnError(502, '')
  assert.equal(ids.length, 2)
  assert.equal(ids[0], ids[1])
})

async function addIdsOnError(status: number, body: unknown): Promise<(string | undefined)[]> {
  reset()
  routeDaemon((r) => {
    if (r.path.endsWith('/projects/p1/bots') && r.method === 'POST') return json(body, status)
    return json({})
  })
  useStore.setState({ bots: [], projects: [project()], selectedBotId: null } as never)
  const input = { name: 'nb1', kind: 'claude' } as never
  assert.equal(await useStore.getState().addBot('p1', input), null)
  assert.equal(await useStore.getState().addBot('p1', input), null)
  return requests
    .filter((r) => r.path.endsWith('/projects/p1/bots') && r.method === 'POST')
    .map((r) => (r.body as { client_request_id?: string }).client_request_id)
}

test('addBot 被 daemon 明確拒絕（400）後，下一次用新的 client_request_id', async () => {
  const ids = await addIdsOnError(400, { error: 'bad_request', message: 'name taken' })
  assert.equal(ids.length, 2)
  assert.notEqual(ids[0], ids[1])
})

test('addBot 遇到 gateway 錯誤（結果不明）時保留 client_request_id', async () => {
  const ids = await addIdsOnError(502, '')
  assert.equal(ids.length, 2)
  assert.equal(ids[0], ids[1])
})
