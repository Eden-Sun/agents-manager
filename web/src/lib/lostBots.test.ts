import test from 'node:test'
import assert from 'node:assert/strict'
import type { LostBot, LostHost } from '../api/lostBots.ts'
import { ApiError } from '../api/types.ts'
import { defaultPicked, isSkipped, restartSequentially, skipWave, type RestartOutcome } from './lostBots.ts'

const bot = (id: string, role: string | null, run = `${id}-run`): LostBot => ({
  bot_id: id, name: id, project_id: 'p', project_label: 'p', kind: 'claude', role, run_id: run, ended_at: '2026-01-02T10:00:00.000Z',
})
const wave = (host: string, ...bots: LostBot[]): LostHost => ({ host, connected: true, lost_at: bots[0].ended_at, bots })

test('managers, deputies, advisors and specialists are preticked; executors are not', () => {
  const picked = defaultPicked([bot('m', 'manager'), bot('d', 'deputy'), bot('a', 'advisor'), bot('s', 'specialist'), bot('e', 'executor'), bot('n', null)])
  assert.deepEqual([...picked], ['m', 'd', 'a', 's'])
})

test('a skipped wave stays skipped, even as bots drop off it; a new wave returns', () => {
  const store = new Map<string, string>()
  ;(globalThis as { localStorage?: unknown }).localStorage = {
    getItem: (k: string) => store.get(k) ?? null,
    setItem: (k: string, v: string) => void store.set(k, v),
  }
  const first = wave('gpu', bot('a', null), bot('b', null), bot('c', null))
  assert.equal(isSkipped(first), false)
  skipWave(first)
  assert.equal(isSkipped(first), true)
  assert.equal(isSkipped(wave('gpu', first.bots[1], first.bots[2])), true)
  assert.equal(isSkipped(wave('other', ...first.bots)), false)
  assert.equal(isSkipped(wave('gpu', bot('a', null, 'a-run2'), bot('b', null, 'b-run2'))), false)
})

test('a failure does not stop the queue, one at a time, and already running counts as running', async () => {
  const calls: string[] = []
  let inflight = 0
  const last: Record<string, RestartOutcome> = {}
  await restartSequentially(
    ['a', 'b', 'c'],
    async (id) => {
      assert.equal(inflight++, 0)
      calls.push(id)
      await Promise.resolve()
      inflight--
      if (id === 'a') throw new ApiError(502, { reason: 'herdr failed' }, 'x')
      if (id === 'b') throw new ApiError(409, { reason: 'active run already exists' }, 'x')
    },
    (id, outcome) => (last[id] = outcome),
  )
  assert.deepEqual(calls, ['a', 'b', 'c'])
  assert.deepEqual(last, { a: { state: 'failed', reason: 'herdr failed' }, b: { state: 'ok' }, c: { state: 'ok' } })
})
