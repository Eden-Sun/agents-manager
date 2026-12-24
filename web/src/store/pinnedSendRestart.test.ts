import test from 'node:test'
import assert from 'node:assert/strict'
import type { Run } from '../api/types.ts'
import { ApiError } from '../api/types.ts'
import { requests, reset, routeDaemon } from './storeEnv.harness.ts'

const { useStore } = await import('./store.ts')

const mismatch = () => new Response(JSON.stringify({ error: 'conflict', reason: 'run mismatch', run_id: 'r2' }), { status: 409 })
const ok = () => new Response('{}', { status: 200 })

const keyRequests = () => requests.filter((r) => r.path.endsWith('/bots/b1/keys'))
const textRequests = () => requests.filter((r) => r.path.endsWith('/bots/b1/text'))
const expectOf = (r: { body: unknown }) => (r.body as { expect_run_id?: string }).expect_run_id

function seed(route: () => Response) {
  reset()
  useStore.setState({ runs: { b1: { id: 'r1' } as Run }, notices: [] })
  routeDaemon(route)
}

test('pinned key send: run mismatch is thrown once, not resent, not toasted', async () => {
  seed(mismatch)
  await assert.rejects(
    useStore.getState().sendKeys('b1', ['enter'], 'r1'),
    (e: unknown) => e instanceof ApiError && e.status === 409,
  )
  assert.deepEqual(keyRequests().map(expectOf), ['r1'])
  assert.equal(useStore.getState().notices.length, 0)
})

test('pinned text send: run mismatch is thrown so the caller can say the answer was not sent', async () => {
  seed(mismatch)
  await assert.rejects(
    useStore.getState().sendText('b1', 'x', false, false, 'r1'),
    (e: unknown) => e instanceof ApiError && e.status === 409,
  )
  assert.deepEqual(textRequests().map(expectOf), ['r1'])
  assert.equal(useStore.getState().notices.length, 0)
})

test('unpinned key send (ordinary input) still resends once to the run the daemon names', async () => {
  let n = 0
  seed(() => (n++ === 0 ? mismatch() : ok()))
  await useStore.getState().sendKeys('b1', ['a'])
  assert.deepEqual(keyRequests().map(expectOf), ['r1', 'r2'])
  assert.equal(useStore.getState().notices.length, 0)
})

test('pin never read (null): nothing is sent, key and text both refuse, ordinary undefined still sends', async () => {
  seed(ok)
  const { RunNotReadError } = await import('./store.ts')
  await assert.rejects(useStore.getState().sendKeys('b1', ['enter'], null), (e: unknown) => e instanceof RunNotReadError)
  await assert.rejects(useStore.getState().sendText('b1', 'x', false, false, null), (e: unknown) => e instanceof RunNotReadError)
  assert.equal(keyRequests().length + textRequests().length, 0, '一顆鍵都不送')
  await useStore.getState().sendKeys('b1', ['a'])
  assert.deepEqual(keyRequests().map(expectOf), ['r1'])
})

test('pinned run mismatch refreshes the store so the next tap sees the live run', async () => {
  seed(mismatch)
  let refreshed = 0
  useStore.setState({ refreshState: async () => void refreshed++ } as never)
  await assert.rejects(useStore.getState().sendKeys('b1', ['enter'], 'r1'))
  assert.equal(refreshed, 1)
})
