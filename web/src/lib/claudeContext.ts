export const CLAUDE_COMPACT_WINDOW_SINCE = [2, 1, 336] as const

const num = (x: unknown): number | null => (typeof x === 'number' && Number.isFinite(x) ? x : null)

export function claudePctIsLegacy(version: string | null | undefined): boolean {
  const tok = (version ?? '').trim().split(/\s+/)[0]?.replace(/^v/, '') ?? ''
  const parts = tok.split('.').map((p) => (/^\d+$/.test(p) ? Number(p) : Number.NaN))
  if (parts.length === 0 || parts.some(Number.isNaN)) return true
  for (let i = 0; i < CLAUDE_COMPACT_WINDOW_SINCE.length; i++) {
    const a = parts[i] ?? 0
    const b = CLAUDE_COMPACT_WINDOW_SINCE[i]
    if (a !== b) return a < b
  }
  return false
}

export function pctOf(tokens: number, size: number): number {
  return Math.round((tokens / size) * 1000) / 10
}

export function claudeContextReading(
  ctx: Record<string, unknown>,
  version: string,
): { pct: number | null; tokens: number | null } {
  const usage = ctx.current_usage && typeof ctx.current_usage === 'object' ? (ctx.current_usage as Record<string, unknown>) : null
  const usageSum = usage
    ? ['input_tokens', 'cache_creation_input_tokens', 'cache_read_input_tokens'].reduce((n, k) => n + (num(usage[k]) ?? 0), 0)
    : 0
  const total = num(ctx.total_input_tokens)
  const tokens = usageSum > 0 ? usageSum : total !== null && total > 0 ? total : null
  const size = num(ctx.context_window_size)
  const byWindow = tokens !== null && size !== null && size > 0 ? pctOf(tokens, size) : null
  const raw = num(ctx.used_percentage)
  const pct = byWindow !== null && byWindow <= 100 ? byWindow : claudePctIsLegacy(version) ? raw : null
  return { pct, tokens }
}
