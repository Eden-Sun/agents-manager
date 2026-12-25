import test from 'node:test'
import assert from 'node:assert/strict'
import { reset, routeDaemon, type FakeRequest } from './storeEnv.harness.ts'

const { useStore } = await import('./store.ts')

const msg = (id: string, created_at: string) => ({ id, conversation_id: 'c1', bot_id: 'b1', role: 'assistant', content: id, created_at })

const turn = (id: string, created_at: string) => ({
  id,
  conversation_id: 'c1',
  bot_id: 'b1',
  run_id: null,
  origin: 'web',
  status: 'queued',
  delivery: 'pending',
  unverified: false,
  autoResend: true,
  awaitsStart: false,
  awaitsIdle: true,
  startError: null,
  client_request_id: null,
  created_at,
  completed_at: null,
})

function holdPage(): Array<(r: Response) => void> {
  const waiting: Array<(r: Response) => void> = []
  routeDaemon((r: FakeRequest) =>
    r.path.includes('/bots/b1/messages') ? new Promise<Response>((resolve) => waiting.push(resolve)) : new Response('{}', { status: 200 }),
  )
  return waiting
}

const emptyPage = () => new Response(JSON.stringify({ messages: [], turns: [], has_more: false }), { status: 200 })

test('rows that arrived during the fetch survive an empty page even when the server clock is behind the browser', async () => {
  reset()
  const waiting = holdPage()
  useStore.setState({ messages: {}, turns: {}, loadedBots: {} })
  const load = useStore.getState().loadMessages('b1')
  useStore.setState({
    messages: { b1: [msg('late', '2000-01-01T00:00:00.000Z') as never] },
    turns: { b1: { lateq: turn('lateq', '2000-01-01T00:00:00.000Z') as never } },
  })
  waiting[0](emptyPage())
  await load
  assert.deepEqual((useStore.getState().messages.b1 ?? []).map((m) => m.id), ['late'])
  assert.equal(useStore.getState().turns.b1?.lateq?.status, 'queued')
})

test('rows held before the fetch and missing from the page go away even when the server clock is ahead of the browser', async () => {
  reset()
  const waiting = holdPage()
  useStore.setState({
    messages: { b1: [msg('gone', '2999-01-01T00:00:00.000Z') as never] },
    turns: { b1: { goneq: turn('goneq', '2999-01-01T00:00:00.000Z') as never } },
    loadedBots: {},
  })
  const load = useStore.getState().loadMessages('b1')
  waiting[0](emptyPage())
  await load
  assert.deepEqual(useStore.getState().messages.b1 ?? [], [])
  assert.equal(useStore.getState().turns.b1?.goneq, undefined)
})
