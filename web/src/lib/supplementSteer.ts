import { isClaudeHarness, type BotKind } from '../api/types'
import { cmpVersion } from './releaseTriage'

export const STEER_MIN_CLAUDE_VERSION = '2.1.281'

export function canSteerSupplement(kind: string | null | undefined, sendNowSupported: boolean, claudeVersion: string | null | undefined): boolean {
  if (!sendNowSupported) return false
  if (isClaudeHarness(kind as BotKind)) return cmpVersion(claudeVersion ?? '', STEER_MIN_CLAUDE_VERSION) >= 0
  return kind === 'codex'
}
