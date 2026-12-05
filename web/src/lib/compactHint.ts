import type { AgentStatus } from '../api/types'
import { claudePctIsLegacy } from './claudeContext'

export const COMPACT_HINT_TOKENS = 300_000

const DISMISS_PREFIX = 'am.compactHint.dismissed:'

export interface CompactHintInput {
  primary: boolean
  kind: string | null
  agentStatus: AgentStatus | null
  compacting: boolean
  usedTokens: number | null
  limitTokens: number | null
  dismissed: boolean
}

export interface CompactHint {
  usedTokens: number
  limitTokens: number | null
}

export function compactHintOf(input: CompactHintInput): CompactHint | null {
  if (!input.primary || input.kind !== 'claude') return null
  if (input.agentStatus === 'working' || input.compacting || input.dismissed) return null
  if (input.usedTokens === null || input.usedTokens < COMPACT_HINT_TOKENS) return null
  return { usedTokens: input.usedTokens, limitTokens: input.limitTokens }
}

export function autoCompactLimit(totalInputTokens: number | null, usedPct: number | null, version: string | null): number | null {
  if (totalInputTokens === null || totalInputTokens <= 0) return null
  if (usedPct === null || usedPct <= 0 || usedPct > 100) return null
  if (claudePctIsLegacy(version)) return null
  return Math.round(totalInputTokens / (usedPct / 100))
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
