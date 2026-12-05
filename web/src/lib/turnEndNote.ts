import type { Message } from '../api/types'

export type TurnEnd = 'withdrawn' | 'interrupted'

const INTERRUPT_PREFIX = 'interrupted by user'
const WITHDRAWN_PREFIXES = ['已撤回', '使用者取消了這一則', '使用者撤回了這一則']

export function turnEndOf(content: string): TurnEnd | null {
  const text = content.trimStart()
  if (text.startsWith(INTERRUPT_PREFIX)) return 'interrupted'
  if (WITHDRAWN_PREFIXES.some((p) => text.startsWith(p))) return 'withdrawn'
  return null
}

export function interruptSuffix(content: string): string | null {
  const text = content.trimStart()
  if (!text.startsWith(INTERRUPT_PREFIX)) return null
  return text.slice(INTERRUPT_PREFIX.length).trim()
}

export function turnEnds(list: readonly Message[]): Map<string, TurnEnd> {
  const out = new Map<string, TurnEnd>()
  for (const m of list) {
    if (m.role !== 'system' || !m.turn_id) continue
    const end = turnEndOf(m.content)
    if (end) out.set(m.turn_id, end)
  }
  return out
}

export function phoneAskTurn(list: readonly Message[], latestCompletedTurnId: string | null): string | null {
  if (!latestCompletedTurnId) return null
  for (let i = list.length - 1; i >= 0; i--) {
    const m = list[i]
    if (m.role !== 'user' || m.relay_from) continue
    return m.turn_id === latestCompletedTurnId ? latestCompletedTurnId : null
  }
  return null
}

export function lastAskOf(list: readonly Message[], turnId: string): Message | null {
  let newest: Message | null = null
  for (let i = list.length - 1; i >= 0; i--) {
    const m = list[i]
    if (m.role !== 'user' || m.relay_from) continue
    if (m.turn_id === turnId) return m
    if (!newest) newest = m
  }
  return newest
}

export function withdrawnNote(text: string, awaitedStart: boolean): string {
  const flat = text.split(/\s+/).filter(Boolean).join(' ')
  const chars = Array.from(flat)
  const quote = chars.slice(0, 20).join('') + (chars.length > 20 ? '…' : '')
  const head = quote ? `已撤回「${quote}」` : '已撤回這一則'
  return awaitedStart ? `${head}：bot 還沒起來，這則還沒送出，已放回輸入框。` : `${head}：還沒送出，已放回輸入框。`
}
