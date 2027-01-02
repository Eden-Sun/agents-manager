import type { Bot } from '../api/types'

const ON = '--chrome'
const OFF = '--no-chrome'

export function chromeOn(args: readonly string[]): boolean {
  return args.filter((a) => a === ON || a === OFF).at(-1) === ON
}

export function withChrome(args: readonly string[], on: boolean): string[] {
  return on ? [ON, ...args.filter((a) => a !== ON && a !== OFF)] : args.filter((a) => a !== ON)
}

export function chromeAllowed(bot: Pick<Bot, 'kind' | 'managed_by' | 'share_profile'>): boolean {
  return bot.kind === 'claude' && bot.managed_by === 'user' && bot.share_profile === null
}
