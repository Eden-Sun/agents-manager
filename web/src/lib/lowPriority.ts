import type { Bot } from '../api/types'

export type LowPriorityView =
  | { kind: 'hidden' }
  | { kind: 'offer' }
  | { kind: 'active'; until: string | null; waiting: boolean }
  | { kind: 'exhausted' }

export function fiveHourHit(bot: Pick<Bot, 'limit_hit'>): boolean {
  return bot.limit_hit?.bucket === 'five_hour'
}

/** 低優先權只給 claude；7 天撞限不給（低優先權本身就吃週額度）。本週額度用完就只說明，不給按鈕。 */
export function lowPriorityView(bot: Pick<Bot, 'kind' | 'limit_hit' | 'low_priority'>): LowPriorityView {
  if (bot.kind !== 'claude') return { kind: 'hidden' }
  const lp = bot.low_priority
  if (lp?.exhausted) return { kind: 'exhausted' }
  if (lp?.active) return { kind: 'active', until: lp.until, waiting: lp.waiting }
  if (fiveHourHit(bot)) return { kind: 'offer' }
  return { kind: 'hidden' }
}

/** 自動開關的實際值：設定有寫就以設定為準，沒寫照角色預設（執行者開，其他關）。 */
export function autoLowPriority(bot: Pick<Bot, 'auto_low_priority' | 'role'>): boolean {
  return bot.auto_low_priority ?? bot.role === 'executor'
}
