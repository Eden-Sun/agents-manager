import type { Bot, Project, Run } from '../api/types'
import { isClaudeHarness } from '../api/types'
import { cacheState } from './cacheClock'

const KEEP_WARM_REQUEST_PREFIXES = ['keep-warm:', 'keepalive:']

export function isKeepWarmRequestId(clientRequestId: string | null | undefined): boolean {
  return Boolean(clientRequestId) && KEEP_WARM_REQUEST_PREFIXES.some((p) => clientRequestId!.startsWith(p))
}

export function keepWarmRoundsSupported(kind: Bot['kind'] | null | undefined): boolean {
  return kind === 'claude' || kind === 'codex'
}

export function keepWarmRoundsPatch(v: unknown): Partial<Bot> {
  if (!v || typeof v !== 'object') return {}
  const raw = v as Record<string, unknown>
  const num = (x: unknown): number | null => (typeof x === 'number' && Number.isFinite(x) ? x : null)
  const out: Partial<Bot> = {}
  if ('keep_warm_rounds_max' in raw) out.keep_warm_rounds_max = num(raw.keep_warm_rounds_max)
  if ('keep_warm_rounds_left' in raw) out.keep_warm_rounds_left = num(raw.keep_warm_rounds_left)
  return out
}

export function workModeKeepsWarm(
  bot: Pick<Bot, 'kind' | 'role' | 'runtime_override'>,
  project?: Pick<Project, 'work_mode' | 'role_policy'>,
): boolean {
  if ((bot.runtime_override?.keep_warm ?? project?.role_policy?.advisor?.keep_warm) === false) return false
  return bot.role === 'advisor' && (bot.kind === 'claude' || bot.kind === 'codex') && project?.work_mode === true
}

export function keepWarmSkippable(
  bot: Pick<Bot, 'primary' | 'kind' | 'role' | 'runtime_override' | 'keep_warm_rounds_max'> | undefined,
  project?: Pick<Project, 'work_mode' | 'role_policy'>,
  run?: Partial<Pick<Run, 'state'>> | null,
): boolean {
  if (!bot) return false
  if (bot.primary) return isClaudeHarness(bot.kind) || bot.kind === 'codex'
  if (bot.keep_warm_rounds_max != null) return keepWarmRoundsSupported(bot.kind) && run?.state === 'running'
  return workModeKeepsWarm(bot, project) && run?.state === 'running'
}

export function keepWarmReplied(
  run: Partial<Pick<Run, 'keep_warm_replied_at' | 'last_api_at' | 'cache_ttl_secs' | 'cache_kept_warm_at' | 'agent_status'>> | null | undefined,
  nowMs: number = Date.now(),
): boolean {
  if (!run?.keep_warm_replied_at) return false
  const cache = cacheState(
    run.last_api_at ?? run.keep_warm_replied_at,
    run.cache_ttl_secs,
    nowMs,
    run.agent_status === 'working',
    run.cache_kept_warm_at ?? run.keep_warm_replied_at,
  )
  return Boolean(cache && cache.level !== 'cold')
}

