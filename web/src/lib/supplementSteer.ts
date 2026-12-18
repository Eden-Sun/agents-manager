import { isClaudeHarness, type BotKind } from '../api/types'
import { cmpVersion } from './releaseTriage'

export const STEER_MIN_CLAUDE_VERSION = '2.1.281'

export function supplementSendsNow(steerable: boolean, attachmentCount: number): boolean {
  return steerable && attachmentCount > 0
}

export function phoneSteerVisible(inFlight: boolean, hasText: boolean, hasAttachments: boolean, claude: boolean, steerable: boolean): boolean {
  return inFlight && (hasText || hasAttachments) && (claude || steerable)
}

export function canSteerSupplement(kind: string | null | undefined, sendNowSupported: boolean, claudeVersion: string | null | undefined): boolean {
  if (!sendNowSupported) return false
  if (isClaudeHarness(kind as BotKind)) return cmpVersion(claudeVersion ?? '', STEER_MIN_CLAUDE_VERSION) >= 0
  return kind === 'codex'
}
