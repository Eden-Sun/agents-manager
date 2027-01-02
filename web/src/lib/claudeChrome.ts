import type { Bot } from '../api/types'

const ON = '--chrome'
const OFF = '--no-chrome'

const isFlag = (a: string) => a === ON || a === OFF || a.startsWith(`${ON}=`) || a.startsWith(`${OFF}=`)

export function chromeOn(args: readonly string[]): boolean {
  return args.filter(isFlag).at(-1) === ON
}

export function withoutChrome(args: readonly string[]): string[] {
  return args.filter((a) => !isFlag(a))
}

export function withChrome(args: readonly string[], on: boolean): string[] {
  return on ? [ON, ...withoutChrome(args)] : args.filter((a) => a !== ON)
}

export function chromeAllowed(bot: Pick<Bot, 'kind' | 'managed_by' | 'share_profile'>): boolean {
  return bot.kind === 'claude' && bot.managed_by === 'user' && bot.share_profile === null
}
