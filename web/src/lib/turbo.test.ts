import test from 'node:test'
import assert from 'node:assert/strict'
import { mergeBotPatch, toBot } from '../api/normalize.ts'
import { MockTurbo } from '../api/mockTurbo.ts'
import { runtimeDrift } from './runtimeDrift.ts'
import { turboApplies, turboPatch } from './turbo.ts'
import type { Run } from '../api/types.ts'

const bot = (over: Record<string, unknown> = {}) => toBot({ id: 'b1', project_id: 'p', name: 'a', kind: 'claude', model: 'opus', ...over })!
const run = (over: Partial<Run> = {}) =>
  ({ state: 'running', runtime_model: 'opus', runtime_effort: null, runtime_fast: null, runtime_identity: null, ...over }) as Run
const fields = (b: ReturnType<typeof bot>, r: Run) => runtimeDrift(b, r).map((d) => d.field)

test('舊 daemon 不帶欄位：Bot 不多 key、漂移照舊跟 model 比', () => {
  const b = bot()
  assert.equal('turbo' in b, false)
  assert.equal('effective_model' in b, false)
  assert.equal(turboApplies(b), false)
  assert.deepEqual(fields(b, run({ runtime_model: 'sonnet' })), ['model'])
})

test('有 effective_model 就跟它比；waiting 不算漂移', () => {
  const on = bot({ effective_model: 'fable', turbo: 'switched' })
  assert.equal(turboApplies(on), true)
  assert.deepEqual(fields(on, run({ runtime_model: 'claude-fable-5-2', runtime_effort: 'high' })), [])
  assert.deepEqual(fields(on, run()), ['model'])
  const pending = bot({ effective_model: 'fable', turbo: 'waiting' })
  assert.deepEqual(fields(pending, run()), [])
  assert.equal(turboApplies(pending), true)
  const reverting = bot({ effective_model: 'opus', turbo: 'waiting' })
  assert.deepEqual(fields(reverting, run({ runtime_model: 'fable' })), [])
  assert.equal(turboApplies(reverting), false)
  assert.equal(turboApplies(bot({ effective_model: 'opus', turbo: 'excluded' })), false)
})

test('事件只帶有出現的欄位，turbo: null 會清掉', () => {
  assert.deepEqual(turboPatch({ bot_id: 'b1' }), {})
  const b = mergeBotPatch(bot({ effective_model: 'fable', turbo: 'switched' }), { effective_model: 'opus', turbo: null })
  assert.equal(b.effective_model, 'opus')
  assert.equal(b.turbo, null)
})

test('mock：閒置的立刻換、忙的等待、關閉後換回、略過的帳號不換', () => {
  const bots = [
    { id: 'idle', kind: 'claude' as const, model: 'opus', identity: null, managed_by: 'user' as const },
    { id: 'busy', kind: 'claude' as const, model: 'sonnet', identity: null, managed_by: 'user' as const },
    { id: 'skip', kind: 'claude' as const, model: 'opus', identity: 'cc1', managed_by: 'user' as const },
  ]
  const runs: Record<string, { agent_status: string; runtime_model: string | null }> = {
    idle: { agent_status: 'idle', runtime_model: 'opus' },
    busy: { agent_status: 'working', runtime_model: 'sonnet' },
    skip: { agent_status: 'idle', runtime_model: 'opus' },
  }
  const turbo = new MockTurbo(() => bots, (id) => runs[id])
  assert.deepEqual(turbo.update({ enabled: true, skip_identities: ['cc1'] }).counts, { switched: 1, waiting: 1, excluded: 1 })
  assert.equal(runs.idle.runtime_model, 'fable')
  assert.equal(runs.busy.runtime_model, 'sonnet')
  runs.busy.agent_status = 'idle'
  assert.equal(turbo.view('busy').turbo, 'switched')
  assert.deepEqual(turbo.update({ enabled: false }).counts, { switched: 0, waiting: 0, excluded: 0 })
  assert.equal(runs.idle.runtime_model, 'opus')
  assert.equal(runs.busy.runtime_model, 'sonnet')
})
