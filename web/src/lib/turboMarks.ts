import type { TurboSettings } from '../api/turboMode'
import type { Bot } from '../api/types'

export type TurboGlobalMark =
  | { kind: 'on'; switched: number; waiting: number }
  | { kind: 'returning'; waiting: number }

export function turboGlobalMark(settings: Pick<TurboSettings, 'enabled' | 'counts'> | null): TurboGlobalMark | null {
  if (!settings) return null
  const waiting = settings.counts?.waiting ?? 0
  if (settings.enabled) return { kind: 'on', switched: settings.counts?.switched ?? 0, waiting }
  return waiting > 0 ? { kind: 'returning', waiting } : null
}

export function turboSyncKey(bots: readonly Pick<Bot, 'id' | 'turbo'>[], running: (botId: string) => boolean): string {
  return bots.map((b) => `${b.turbo ?? ''}${running(b.id) ? '+' : ''}`).join(',')
}

export function turboAccountBots<B extends Pick<Bot, 'kind' | 'turbo'>>(bots: readonly B[], sameAccount: (bot: B) => boolean): number {
  return bots.filter((b) => b.kind === 'claude' && (b.turbo === 'switched' || b.turbo === 'waiting') && sameAccount(b)).length
}
