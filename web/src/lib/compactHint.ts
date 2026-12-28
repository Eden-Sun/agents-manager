import type { AgentStatus, BotKind, PromptCacheInfo, StatusInfo } from '../api/types'
import { isClaudeHarness } from '../api/types'
import type { Lang } from './i18n/types'
import { claudePctIsLegacy } from './claudeContext'

export const COMPACT_HINT_TOKENS = 300_000
export const AUTO_COMPACT_LIMIT_TOKENS = 400_000

const DISMISS_PREFIX = 'am.compactHint.dismissed:'
const HINT_KINDS: readonly string[] = ['claude', 'muse-claude', 'codex', 'agy']

export type CompactLimitKind = 'auto' | 'window'

export interface CompactHintInput {
  primary: boolean
  kind: string | null
  agentStatus: AgentStatus | null
  compacting: boolean
  usedTokens: number | null
  windowTokens: number | null
  derivedLimitTokens: number | null
  dismissed: boolean
}

export interface CompactHint {
  usedTokens: number
  limitTokens: number | null
  limitKind: CompactLimitKind | null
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

export function autoCompactLimit(totalInputTokens: number | null, usedPct: number | null, version: string | null): number | null {
  if (totalInputTokens === null || totalInputTokens <= 0) return null
  if (usedPct === null || usedPct <= 0 || usedPct > 100) return null
  if (claudePctIsLegacy(version)) return null
  return Math.round(totalInputTokens / (usedPct / 100))
}

export function compactLimitOf(
  kind: string,
  windowTokens: number | null,
  derivedLimitTokens: number | null,
): { limitTokens: number | null; limitKind: CompactLimitKind | null } {
  if (kind === 'codex') {
    return windowTokens !== null && windowTokens > 0 ? { limitTokens: windowTokens, limitKind: 'window' } : { limitTokens: null, limitKind: null }
  }
  if (isClaudeHarness(kind as BotKind) && derivedLimitTokens !== null && derivedLimitTokens > 0) {
    return { limitTokens: derivedLimitTokens, limitKind: 'auto' }
  }
  return { limitTokens: AUTO_COMPACT_LIMIT_TOKENS, limitKind: 'auto' }
}

export function compactHintThreshold(kind: string | null, limitTokens: number | null): number {
  if (kind === null || !isClaudeHarness(kind as BotKind)) return COMPACT_HINT_TOKENS
  const limit = limitTokens ?? AUTO_COMPACT_LIMIT_TOKENS
  const base = limit <= 33_000 || limit === AUTO_COMPACT_LIMIT_TOKENS
    ? 324_000
    : Math.round(((limit - 33_000) * 324_000) / 367_000)
  return base + 8_000
}

export function compactHintOf(input: CompactHintInput): CompactHint | null {
  if (!input.primary || input.kind === null || !HINT_KINDS.includes(input.kind)) return null
  if (input.agentStatus === 'working' || input.compacting || input.dismissed) return null
  if (input.usedTokens === null) return null
  const limit = compactLimitOf(input.kind, input.windowTokens, input.derivedLimitTokens)
  if (input.usedTokens < compactHintThreshold(input.kind, limit.limitTokens)) return null
  return { usedTokens: input.usedTokens, ...limit }
}

export function tokenAmountLabel(tokens: number, _lang?: Lang): string {
  return `${Math.round(tokens / 1000)}k`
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
