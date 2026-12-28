import type { Bot, BotKind, Run } from '../api/types'
import { isClaudeHarness } from '../api/types'
import { cacheState } from './cacheClock'
import { compactHintThreshold, compactLimitOf, usedTokensOf } from './compactHint'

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

export interface WorkModeCompactTarget {
  botId: string
  name: string
  kind: BotKind
  usedTokens: number
  belowThreshold: boolean
}

export function workModeOffCompactTargets(
  projectId: string,
  bots: Bot[],
  runs: Record<string, Run | null | undefined>,
  nowMs: number,
): WorkModeCompactTarget[] {
  const out: WorkModeCompactTarget[] = []
  for (const b of bots) {
    if (b.project_id !== projectId || b.role !== 'advisor' || b.managed_by === 'child') continue
    if (!isClaudeHarness(b.kind) && b.kind !== 'codex') continue
    const run = runs[b.id]
    if (run?.state !== 'running') continue
    const used = keepWarmCompactAskTokens(run, nowMs)
    if (used === null) continue
    const limit = compactLimitOf(b.kind, run.prompt_cache?.context_size ?? null, run.status?.context_limit_tokens ?? null).limitTokens
    out.push({ botId: b.id, name: b.name, kind: b.kind, usedTokens: used, belowThreshold: used < compactHintThreshold(b.kind, limit) })
  }
  return out
}
