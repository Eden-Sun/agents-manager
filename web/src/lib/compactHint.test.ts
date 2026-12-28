import test from 'node:test'
import assert from 'node:assert/strict'
import { AUTO_COMPACT_LIMIT_TOKENS, autoCompactLimit, COMPACT_HINT_TOKENS, compactHintOf, compactHintThreshold, type CompactHintInput, tokenAmountLabel, usedTokensOf } from './compactHint'

const on: CompactHintInput = {
  primary: true,
  kind: 'claude',
  agentStatus: 'idle',
  compacting: false,
  usedTokens: 300_000,
  windowTokens: null,
  derivedLimitTokens: null,
  dismissed: false,
}

test('claude hint waits for the ready summary: 400k limit at 331k no hint, 332k hint', () => {
  assert.equal(COMPACT_HINT_TOKENS, 300_000)
  assert.equal(AUTO_COMPACT_LIMIT_TOKENS, 400_000)
  assert.equal(compactHintThreshold('claude', 400_000), 332_000)
  assert.equal(compactHintOf({ ...on, usedTokens: 331_999 }), null)
  assert.deepEqual(compactHintOf({ ...on, usedTokens: 332_000 }), { usedTokens: 332_000, limitTokens: 400_000, limitKind: 'auto' })
})

test('claude threshold scales with the auto-compact limit (500k limit)', () => {
  assert.equal(compactHintThreshold('claude', 500_000), 420_283)
  assert.equal(compactHintOf({ ...on, usedTokens: 420_282, derivedLimitTokens: 500_000 }), null)
  assert.deepEqual(compactHintOf({ ...on, usedTokens: 420_283, derivedLimitTokens: 500_000 }), { usedTokens: 420_283, limitTokens: 500_000, limitKind: 'auto' })
})

test('codex and agy keep the flat 300k threshold', () => {
  assert.equal(compactHintThreshold('codex', 1_000_000), 300_000)
  assert.equal(compactHintThreshold('agy', 400_000), 300_000)
  assert.deepEqual(compactHintOf({ ...on, kind: 'agy' }), { usedTokens: 300_000, limitTokens: 400_000, limitKind: 'auto' })
  assert.deepEqual(compactHintOf({ ...on, kind: 'codex', windowTokens: 1_000_000 }), { usedTokens: 300_000, limitTokens: 1_000_000, limitKind: 'window' })
  assert.equal(compactHintOf({ ...on, kind: 'agy', usedTokens: 299_999 }), null)
  assert.equal(compactHintOf({ ...on, kind: 'codex', windowTokens: 1_000_000, usedTokens: 299_999 }), null)
})

test('claude uses the statusLine-derived auto-compact point when there is one, and 400K otherwise', () => {
  assert.deepEqual(compactHintOf({ ...on, usedTokens: 430_877, derivedLimitTokens: 512_000 }), { usedTokens: 430_877, limitTokens: 512_000, limitKind: 'auto' })
  assert.equal(compactHintOf({ ...on, usedTokens: 430_876, derivedLimitTokens: 512_000 }), null)
  assert.deepEqual(compactHintOf({ ...on, usedTokens: 332_000, derivedLimitTokens: null }), { usedTokens: 332_000, limitTokens: 400_000, limitKind: 'auto' })
  assert.deepEqual(compactHintOf({ ...on, kind: 'agy', derivedLimitTokens: 512_000 }), { usedTokens: 300_000, limitTokens: 400_000, limitKind: 'auto' })
})

test('codex shows no limit when its own window is unknown', () => {
  assert.deepEqual(compactHintOf({ ...on, kind: 'codex', windowTokens: null }), { usedTokens: 300_000, limitTokens: null, limitKind: null })
  assert.deepEqual(compactHintOf({ ...on, kind: 'codex', windowTokens: 0 }), { usedTokens: 300_000, limitTokens: null, limitKind: null })
})

test('the hint stays hidden for non-primary, unsupported kinds, working, compacting, dismissed or unknown usage', () => {
  assert.equal(compactHintOf({ ...on, primary: false }), null)
  assert.equal(compactHintOf({ ...on, kind: 'claude-api' }), null)
  assert.equal(compactHintOf({ ...on, kind: 'grok' }), null)
  assert.equal(compactHintOf({ ...on, agentStatus: 'working' }), null)
  assert.equal(compactHintOf({ ...on, compacting: true }), null)
  assert.equal(compactHintOf({ ...on, dismissed: true }), null)
  assert.equal(compactHintOf({ ...on, usedTokens: null }), null)
  assert.equal(compactHintOf({ ...on, usedTokens: 332_000, agentStatus: 'blocked' })?.usedTokens, 332_000)
})

test('the derived auto-compact limit is total_input_tokens over used_percentage, only on versions where that percentage uses it', () => {
  assert.equal(autoCompactLimit(284_905, 57, '2.1.336'), 499_833)
  assert.equal(autoCompactLimit(320_000, 62.5, '2.1.340'), 512_000)
  assert.equal(autoCompactLimit(374_765, 37, '2.1.335'), null)
  assert.equal(autoCompactLimit(284_905, 0, '2.1.336'), null)
  assert.equal(autoCompactLimit(null, 57, '2.1.336'), null)
  assert.equal(autoCompactLimit(284_905, 57, null), null)
})

test('used tokens prefer the run prompt-cache reading and fall back to the status reading', () => {
  assert.equal(usedTokensOf({ context_used_tokens: 310_000 } as never, { context_used_tokens: 200_000 } as never), 310_000)
  assert.equal(usedTokensOf(null, { context_used_tokens: 200_000 } as never), 200_000)
  assert.equal(usedTokensOf({ context_used_tokens: null } as never, null), null)
  assert.equal(usedTokensOf({ context_used_tokens: 0 } as never, null), null)
})

test('amounts always read in k across all languages', () => {
  assert.equal(tokenAmountLabel(400_000, 'zh-TW'), '400k')
  assert.equal(tokenAmountLabel(512_000, 'zh-TW'), '512k')
  assert.equal(tokenAmountLabel(310_000, 'en'), '310k')
  assert.equal(tokenAmountLabel(512_000, 'en'), '512k')
  assert.equal(tokenAmountLabel(1_000_000, 'en'), '1000k')
})
