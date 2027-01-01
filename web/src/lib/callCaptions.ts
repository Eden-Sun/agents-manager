import type { CallTalk, CallTalkLine } from './callTalk'

export interface LiveCaption {
  seq: number
  who: 'user' | 'claude'
  text: string
  after: string
  at: string
}

const SLACK_MS = 15_000
const PARTIAL_CHARS = 8
const NO_LINES: CallTalkLine[] = []

const squeeze = (s: string) => s.replace(/\s+/gu, '')

function partOf(a: string, b: string): boolean {
  return Math.min(a.length, b.length) >= PARTIAL_CHARS && (a.startsWith(b) || b.startsWith(a))
}

function matchStored(rows: CallTalkLine[], captions: LiveCaption[]): Map<number, LiveCaption> {
  const found = new Map<number, LiveCaption>()
  const done = new Set<number>()
  const said = rows.map((r) => ({ who: r.who, text: squeeze(r.text), at: Date.parse(r.at) }))
  for (const same of [(a: string, b: string) => a === b, partOf]) {
    for (const c of captions) {
      if (done.has(c.seq)) continue
      const text = squeeze(c.text)
      const from = Date.parse(c.after) - SLACK_MS
      const to = Date.parse(c.at) + SLACK_MS
      let best = -1
      said.forEach((r, i) => {
        if (found.has(i) || r.who !== c.who || !(r.at >= from && r.at <= to) || !same(r.text, text)) return
        if (best < 0 || Math.abs(r.at - Date.parse(c.at)) < Math.abs(said[best]!.at - Date.parse(c.at))) best = i
      })
      if (best < 0) continue
      found.set(best, c)
      done.add(c.seq)
    }
  }
  return found
}

export function withLiveCaptions(talk: CallTalk | null, captions: LiveCaption[]): CallTalkLine[] {
  const rows = talk?.lines ?? NO_LINES
  if (captions.length === 0) return rows
  const found = matchStored(rows, captions)
  const confirmed = new Set([...found.values()].map((c) => c.seq))
  const newest = rows.reduce((t, r) => (r.who === 'agm' ? t : Math.max(t, Date.parse(r.at) || 0)), 0)
  const waiting = talk?.open === false ? [] : captions.filter((c) => !confirmed.has(c.seq) && Date.parse(c.at) + SLACK_MS >= newest)
  const out: CallTalkLine[] = []
  const flush = (before: (c: LiveCaption) => boolean) => {
    while (waiting.length > 0 && before(waiting[0]!)) {
      const c = waiting.shift()!
      out.push({ id: `live:${c.seq}`, at: c.at, who: c.who, text: c.text, live: true })
    }
  }
  rows.forEach((row, i) => {
    const mine = found.get(i)
    flush((c) => (mine ? c.seq < mine.seq : Date.parse(c.at) < Date.parse(row.at)))
    out.push(mine ? { ...row, id: `live:${mine.seq}` } : row)
  })
  flush(() => true)
  return out
}
