import type { AgentStatus, PromptCacheInfo, StatusInfo } from '../api/types'

export const COMPACT_HINT_TOKENS = 300_000
export const AUTO_COMPACT_LIMIT_TOKENS = 400_000

const DISMISS_PREFIX = 'am.compactHint.dismissed:'
const HINT_KINDS: readonly string[] = ['claude', 'codex', 'agy']

export interface CompactHintInput {
  primary: boolean
  kind: string | null
  agentStatus: AgentStatus | null
  compacting: boolean
  usedTokens: number | null
  windowTokens: number | null
  dismissed: boolean
}

export interface CompactHint {
  usedTokens: number
  limitTokens: number | null
}

export function usedTokensOf(
  promptCache: Pick<PromptCacheInfo, 'context_used_tokens'> | null | undefined,
  status: Pick<StatusInfo, 'context_used_tokens'> | null | undefined,
): number | null {
  const fromCache = promptCache?.context_used_tokens ?? null
  if (fromCache !== null && fromCache > 0) return fromCache
  const fromStatus = status?.context_used_tokens ?? null
  return fromStatus !== null && fromStatus > 0 ? fromStatus : null
}

export function autoCompactLimitOf(kind: string, windowTokens: number | null): number | null {
  if (kind === 'codex') return windowTokens !== null && windowTokens > 0 ? windowTokens : null
  return AUTO_COMPACT_LIMIT_TOKENS
}

export function compactHintOf(input: CompactHintInput): CompactHint | null {
  if (!input.primary || input.kind === null || !HINT_KINDS.includes(input.kind)) return null
  if (input.agentStatus === 'working' || input.compacting || input.dismissed) return null
  if (input.usedTokens === null || input.usedTokens < COMPACT_HINT_TOKENS) return null
  return { usedTokens: input.usedTokens, limitTokens: autoCompactLimitOf(input.kind, input.windowTokens) }
}

export function readCompactHintDismissed(botId: string): boolean {
  try {
    return globalThis.sessionStorage?.getItem(DISMISS_PREFIX + botId) === '1'
  } catch {
    return false
  }
}

export function writeCompactHintDismissed(botId: string, on: boolean): void {
  try {
    if (on) globalThis.sessionStorage?.setItem(DISMISS_PREFIX + botId, '1')
    else globalThis.sessionStorage?.removeItem(DISMISS_PREFIX + botId)
  } catch {
    return
  }
}
