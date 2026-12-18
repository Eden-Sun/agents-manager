import test from 'node:test'
import assert from 'node:assert/strict'
import { resumeCacheChip, resumeCacheWarning } from './resumeCache'
import { toResumeCache } from '../api/normalize'

test('the resume estimate is read from the daemon field and worded with tokens and dollars', () => {
  const rc = toResumeCache({ likely_expired: true, estimated_cache_write_usd: 0.6565, context_tokens: 82060, session_id: 's' })
  assert.deepEqual(rc, { likely_expired: true, estimated_cache_write_usd: 0.6565, context_tokens: 82060 })
  assert.match(resumeCacheWarning(rc, false) ?? '', /82K.*\$0\.66/)
  assert.match(resumeCacheChip(rc, false) ?? '', /\$0\.66/)
})

test('no warning while warm, working, or without an estimate', () => {
  assert.equal(resumeCacheWarning(toResumeCache({ likely_expired: false, estimated_cache_write_usd: 1 }), false), null)
  assert.equal(resumeCacheWarning(toResumeCache({ likely_expired: true, estimated_cache_write_usd: 1 }), true), null)
  assert.equal(resumeCacheWarning(toResumeCache({ likely_expired: true }), false), null)
  assert.equal(toResumeCache(null), null)
  assert.equal(toResumeCache({ estimated_cache_write_usd: 1 }), null)
})
