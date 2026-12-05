import test from 'node:test'
import assert from 'node:assert/strict'
import { autoCompactLimit, COMPACT_HINT_TOKENS, compactHintOf, type CompactHintInput } from './compactHint'

const on: CompactHintInput = {
  primary: true,
  kind: 'claude',
  agentStatus: 'idle',
  compacting: false,
  usedTokens: 300_000,
  limitTokens: 500_000,
  dismissed: false,
}

test('the hint appears at 300k tokens for an idle primary claude bot', () => {
  assert.equal(COMPACT_HINT_TOKENS, 300_000)
  assert.deepEqual(compactHintOf(on), { usedTokens: 300_000, limitTokens: 500_000 })
  assert.equal(compactHintOf({ ...on, usedTokens: 299_999 }), null)
})

test('the hint stays hidden for non-primary, non-claude, working, compacting, dismissed or unknown usage', () => {
  assert.equal(compactHintOf({ ...on, primary: false }), null)
  assert.equal(compactHintOf({ ...on, kind: 'codex' }), null)
  assert.equal(compactHintOf({ ...on, agentStatus: 'working' }), null)
  assert.equal(compactHintOf({ ...on, compacting: true }), null)
  assert.equal(compactHintOf({ ...on, dismissed: true }), null)
  assert.equal(compactHintOf({ ...on, usedTokens: null }), null)
  assert.deepEqual(compactHintOf({ ...on, agentStatus: 'blocked' }), { usedTokens: 300_000, limitTokens: 500_000 })
})

test('the auto-compact limit is total_input_tokens over used_percentage, only on versions where that percentage uses it', () => {
  assert.equal(autoCompactLimit(284_905, 57, "2.1.336"), 499_833)
  assert.equal(autoCompactLimit(374_765, 37, '2.1.335'), null)
  assert.equal(autoCompactLimit(284_905, 0, '2.1.336'), null)
  assert.equal(autoCompactLimit(null, 57, '2.1.336'), null)
  assert.equal(autoCompactLimit(284_905, 57, null), null)
})
