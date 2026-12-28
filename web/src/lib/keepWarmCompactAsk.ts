import type { Run } from '../api/types'
import { cacheState } from './cacheClock'
import { usedTokensOf } from './compactHint'

export const KEEP_WARM_COMPACT_ASK_TOKENS = 150_000

export function keepWarmCompactAskTokens(
  run: Partial<Pick<Run, 'prompt_cache' | 'status' | 'last_api_at' | 'cache_ttl_secs' | 'cache_kept_warm_at' | 'agent_status'>> | null | undefined,
  nowMs: number,
): number | null {
  const used = usedTokensOf(run?.prompt_cache, run?.status)
  if (used === null || used <= KEEP_WARM_COMPACT_ASK_TOKENS) return null
  const cache = cacheState(run?.last_api_at, run?.cache_ttl_secs, nowMs, run?.agent_status === 'working', run?.cache_kept_warm_at)
  return cache !== null && cache.level !== 'cold' ? used : null
}
