import type { BotKind } from '../api/types'

export function loginReplacesLogin(kind: BotKind, loggedIn: boolean | null | undefined): boolean {
  return (kind === 'codex' || kind === 'muse') && loggedIn === true
}
