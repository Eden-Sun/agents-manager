import { create } from 'zustand'
import type { ReplyQuote } from '../api/types'

const KEY = 'am.replyQuotes'

export type ReplyQuoteMap = Record<string, ReplyQuote>

export function parseReplyQuotes(raw: string | null): ReplyQuoteMap {
  if (!raw) return {}
  try {
    const v: unknown = JSON.parse(raw)
    if (!v || typeof v !== 'object' || Array.isArray(v)) return {}
    const out: ReplyQuoteMap = {}
    for (const [botId, q] of Object.entries(v as Record<string, unknown>)) {
      if (q && typeof q === 'object') {
        const r = q as Partial<ReplyQuote>
        if (typeof r.message_id === 'string' && typeof r.quote === 'string' && r.quote.length > 0) {
          out[botId] = { message_id: r.message_id, who: r.who === 'assistant' ? 'assistant' : 'user', when: typeof r.when === 'string' ? r.when : '', quote: r.quote }
        }
      }
    }
    return out
  } catch {
    return {}
  }
}

export function withReplyQuote(map: ReplyQuoteMap, botId: string, quote: ReplyQuote): ReplyQuoteMap {
  return { ...map, [botId]: quote }
}

export function withoutReplyQuote(map: ReplyQuoteMap, botId: string): ReplyQuoteMap {
  if (!(botId in map)) return map
  const next = { ...map }
  delete next[botId]
  return next
}

function load(): ReplyQuoteMap {
  try {
    return parseReplyQuotes(typeof localStorage === 'undefined' ? null : localStorage.getItem(KEY))
  } catch {
    return {}
  }
}

function save(map: ReplyQuoteMap): void {
  try {
    if (typeof localStorage === 'undefined') return
    if (Object.keys(map).length === 0) localStorage.removeItem(KEY)
    else localStorage.setItem(KEY, JSON.stringify(map))
  } catch {
  }
}

interface ReplyQuoteState {
  quotes: ReplyQuoteMap
  setQuote: (botId: string, quote: ReplyQuote) => void
  clearQuote: (botId: string, expected?: ReplyQuote) => void
}

export const useReplyQuotes = create<ReplyQuoteState>((set, get) => ({
  quotes: load(),
  setQuote: (botId, quote) => {
    const next = withReplyQuote(get().quotes, botId, quote)
    save(next)
    set({ quotes: next })
  },
  clearQuote: (botId, expected) => {
    const cur = get().quotes[botId]
    if (!cur) return
    if (expected && (cur.message_id !== expected.message_id || cur.quote !== expected.quote)) return
    const next = withoutReplyQuote(get().quotes, botId)
    save(next)
    set({ quotes: next })
  },
}))

export function replyQuoteFor(botId: string): ReplyQuote | undefined {
  return useReplyQuotes.getState().quotes[botId]
}

export function focusComposer(botId: string): void {
  if (typeof document === 'undefined') return
  document.querySelector<HTMLTextAreaElement>(`textarea[data-draft-key="bot:${CSS.escape(botId)}"]`)?.focus()
}
