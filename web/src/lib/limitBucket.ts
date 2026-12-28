export interface LimitWindowLike {
  used_pct: number
  resets_at: string | null
}

export interface LimitBucketInput {
  bucket: string | null
  until: string | null
  fiveHour: LimitWindowLike | null | undefined
  sevenDay: LimitWindowLike | null | undefined
  kind: string | null | undefined
  nowMs?: number
}

const FIVE_MINUTES_MS = 5 * 60_000
const FULL_USED_PCT = 99.5

function parseMs(v: string | null | undefined): number {
  if (!v) return NaN
  return Date.parse(v)
}

export function resolveBucketlessLimit(input: LimitBucketInput): string | null {
  if (input.bucket) return input.bucket
  if (input.kind === 'agy') return null
  const now = input.nowMs ?? Date.now()
  const windows = [
    { name: 'five_hour', w: input.fiveHour },
    { name: 'seven_day', w: input.sevenDay },
  ] as const
  const untilMs = parseMs(input.until)
  if (Number.isFinite(untilMs)) {
    const near = windows.filter(({ w }) => {
      const r = parseMs(w?.resets_at)
      return Number.isFinite(r) && Math.abs(r - untilMs) <= FIVE_MINUTES_MS
    })
    if (near.length === 1) return near[0].name
  }
  const full = windows.filter(({ w }) => {
    if (!w || w.used_pct < FULL_USED_PCT) return false
    const r = parseMs(w.resets_at)
    return Number.isFinite(r) && r > now
  })
  if (full.length === 1) return full[0].name
  return null
}
