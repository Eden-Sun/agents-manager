import test from 'node:test'
import assert from 'node:assert/strict'
import { requests, reset, routeDaemon } from './storeEnv.harness.ts'
import type { Bot, Project } from '../api/types.ts'

const { useStore } = await import('./store.ts')

const sendIds = () =>
  requests.filter((r) => r.path.endsWith('/prompt')).map((r) => (r.body as { client_request_id?: string }).client_request_id)

function setup(first: Response) {
  reset()
  useStore.setState({
    bots: [{ id: 'b1', name: 'b1', project_id: 'p1', kind: 'claude' } as Bot],
    projects: [{ id: 'p1', path: '/p1', label: 'p1', host: 'local' } as Project],
  })
  let n = 0
  routeDaemon((req) => {
    if (!req.path.endsWith('/prompt')) return new Response('{}', { status: 200 })
    n++
    return n === 1 ? first : new Response(JSON.stringify({ turn_id: 't1', delivery: 'sent' }), { status: 200 })
  })
}

test('a gateway error with unknown outcome keeps the send id for the retry', async () => {
  setup(new Response('', { status: 502 }))
  assert.equal(await useStore.getState().sendPrompt('b1', 'gateway retry', [], false), false)
  await useStore.getState().sendPrompt('b1', 'gateway retry', [], false)
  const ids = sendIds()
  assert.equal(ids.length, 2)
  assert.equal(ids[0], ids[1])
})

test('an error the daemon answered drops the send id', async () => {
  setup(new Response(JSON.stringify({ error: 'bad_request' }), { status: 400 }))
  assert.equal(await useStore.getState().sendPrompt('b1', 'daemon refused', [], false), false)
  await useStore.getState().sendPrompt('b1', 'daemon refused', [], false)
  const ids = sendIds()
  assert.equal(ids.length, 2)
  assert.notEqual(ids[0], ids[1])
})
