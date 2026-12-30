export function tokenCountLabel(n: number): string {
  const v = Math.max(0, Math.round(n))
  if (v < 1000) return String(v)
  if (v < 999_500) return `${Math.round(v / 1000)}k`
  return `${(Math.round(v / 100_000) / 10).toFixed(1)}M`
}

export type ContextReading = { tokens: number | null; pct: number | null; size: number | null }

export type ContextFigures = { tokens: number | null; pct: number | null }

export function contextFigures(r: ContextReading): ContextFigures {
  const size = r.size !== null && r.size > 0 ? r.size : null
  const real = r.tokens !== null && r.tokens > 0 ? r.tokens : null
  const tokens = real ?? (r.pct !== null && size !== null ? Math.round((r.pct / 100) * size) : null)
  const pct = r.pct ?? (real !== null && size !== null ? Math.round((real / size) * 1000) / 10 : null)
  return { tokens, pct }
}

export function contextPctLabel(pct: number): string {
  return `${Math.round(pct)}%`
}

export function contextText(f: ContextFigures, opts: { narrow?: boolean } = {}): string | null {
  const main = f.tokens !== null ? tokenCountLabel(f.tokens) : null
  const pct = f.pct !== null ? contextPctLabel(f.pct) : null
  if (main !== null && pct !== null) return opts.narrow ? main : `${main} · ${pct}`
  return main ?? pct
}

export function contextWindowTitle(f: ContextFigures, size: number | null): string | null {
  if (f.tokens === null) return null
  return size !== null && size > 0 ? `${tokenCountLabel(f.tokens)} / ${tokenCountLabel(size)}` : tokenCountLabel(f.tokens)
}
