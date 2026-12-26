import test from 'node:test'
import assert from 'node:assert/strict'
import { toRun } from './normalize.ts'

const run = (status_json: unknown) => toRun({ id: 'r1', bot_id: 'b1', status_json })!

test('只有警告數的 status_json 不算狀態列讀數', () => {
  const r = run('{"codex_warnings":7}')
  assert.equal(r.codex_warnings, 7)
  assert.equal(r.status, null)
})

test('警告數跟 context 並存，欄位沒了就沒了', () => {
  assert.equal(run('{"codex_warnings":2,"context_window":{"used_percentage":3}}').status?.context_used_pct, 3)
  assert.equal(run('{"context_window":{"used_percentage":3}}').codex_warnings, undefined)
})
