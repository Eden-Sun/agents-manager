import test from 'node:test'
import assert from 'node:assert/strict'
import { AUTO_COMPACT_LIMIT_TOKENS, COMPACT_HINT_TOKENS, compactHintOf, type CompactHintInput, usedTokensOf } from './compactHint'

const on: CompactHintInput = {
  primary: true,
  kind: 'claude',
  agentStatus: 'idle',
  compacting: false,
  usedTokens: 300_000,
  windowTokens: null,
  dismissed: false,
}

test('the hint appears at 300k tokens for an idle primary bot of each supported kind', () => {
  assert.equal(COMPACT_HINT_TOKENS, 300_000)
  assert.equal(AUTO_COMPACT_LIMIT_TOKENS, 400_000)
  assert.deepEqual(compactHintOf(on), { usedTokens: 300_000, limitTokens: 400_000 })
  assert.deepEqual(compactHintOf({ ...on, kind: 'agy' }), { usedTokens: 300_000, limitTokens: 400_000 })
  assert.deepEqual(compactHintOf({ ...on, kind: 'codex', windowTokens: 1_000_000 }), { usedTokens: 300_000, limitTokens: 1_000_000 })
  assert.equal(compactHintOf({ ...on, usedTokens: 299_999 }), null)
})

test('codex shows no bracket when its own window is unknown', () => {
  assert.deepEqual(compactHintOf({ ...on, kind: 'codex', windowTokens: null }), { usedTokens: 300_000, limitTokens: null })
  assert.deepEqual(compactHintOf({ ...on, kind: 'codex', windowTokens: 0 }), { usedTokens: 300_000, limitTokens: null })
})

test('the hint stays hidden for non-primary, unsupported kinds, working, compacting, dismissed or unknown usage', () => {
  assert.equal(compactHintOf({ ...on, primary: false }), null)
  assert.equal(compactHintOf({ ...on, kind: 'claude-api' }), null)
  assert.equal(compactHintOf({ ...on, kind: 'grok' }), null)
  assert.equal(compactHintOf({ ...on, agentStatus: 'working' }), null)
  assert.equal(compactHintOf({ ...on, compacting: true }), null)
  assert.equal(compactHintOf({ ...on, dismissed: true }), null)
  assert.equal(compactHintOf({ ...on, usedTokens: null }), null)
  assert.deepEqual(compactHintOf({ ...on, agentStatus: 'blocked' }), { usedTokens: 300_000, limitTokens: 400_000 })
})

test('used tokens prefer the run prompt-cache reading and fall back to the status reading', () => {
  assert.equal(usedTokensOf({ context_used_tokens: 310_000 } as never, { context_used_tokens: 200_000 } as never), 310_000)
  assert.equal(usedTokensOf(null, { context_used_tokens: 200_000 } as never), 200_000)
  assert.equal(usedTokensOf({ context_used_tokens: null } as never, null), null)
  assert.equal(usedTokensOf({ context_used_tokens: 0 } as never, null), null)
})
