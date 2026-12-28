import { DAY_MS, HOUR_MS, WEEK_MS, scaledFillPct } from './quotaScale'

export interface QuotaHistorySample {
  at: number
  leftPct: number
}

export interface DailyTick {
  day: number
  leftPct: number
  posPct: number
}

export interface DailyGap {
  day: number
  label: string
  delta: number
  deltaText: string
  leftPct: number
  rightPct: number
  startPosPct: number
  endPosPct: number
  centerPct: number
  showLabel: boolean
  showDelta: boolean
}

export interface DailyMarksLayout {
  ticks: DailyTick[]
  gaps: DailyGap[]
}

const MAX_SINGLE_GAP_MS = 3 * HOUR_MS
const MAX_BRACKET_GAP_MS = 6 * HOUR_MS
const LABEL_CHAR_PX = 5.2
const DELTA_CHAR_PX = 4.9
const LABEL_PAD_PX = 2
const MIN_GAP_MARGIN_PX = 2

const clampPct = (v: number) => Math.min(100, Math.max(0, v))

function sampleAt(sorted: QuotaHistorySample[], targetMs: number): number | null {
  let before: QuotaHistorySample | null = null
  let after: QuotaHistorySample | null = null
  for (const s of sorted) {
    if (s.at <= targetMs) before = s
    if (s.at >= targetMs) {
      after = s
      break
    }
  }
  if (before && after) {
    if (before.at === after.at) return clampPct(before.leftPct)
    if (after.at - before.at <= MAX_BRACKET_GAP_MS && before.leftPct >= after.leftPct - 1) {
      const ratio = (targetMs - before.at) / (after.at - before.at)
      return clampPct(before.leftPct + (after.leftPct - before.leftPct) * ratio)
    }
  }
  const dBefore = before ? targetMs - before.at : Number.POSITIVE_INFINITY
  const dAfter = after ? after.at - targetMs : Number.POSITIVE_INFINITY
  const closest = dBefore <= dAfter ? before : after
  const dist = Math.min(dBefore, dAfter)
  if (closest && dist <= MAX_SINGLE_GAP_MS) return clampPct(closest.leftPct)
  return null
}

function fitsInterval(placed: [number, number][], x0: number, x1: number, barWidthPx: number): boolean {
  if (x0 < -4 || x1 > barWidthPx + 4) return false
  for (const [p0, p1] of placed) {
    if (x0 < p1 + MIN_GAP_MARGIN_PX && x1 > p0 - MIN_GAP_MARGIN_PX) return false
  }
  return true
}

export function computeDailyMarks({
  samples,
  currentLeftPct,
  resetsAt,
  now,
  factor = 1,
  barWidthPx = 148,
  windowMs = WEEK_MS,
  compact = false,
}: {
  samples: QuotaHistorySample[]
  currentLeftPct: number
  resetsAt: string | null | undefined
  now: number
  factor?: number
  barWidthPx?: number
  windowMs?: number
  compact?: boolean
}): DailyMarksLayout {
  if (!samples.length || !Number.isFinite(currentLeftPct)) return { ticks: [], gaps: [] }
  const endMs = resetsAt ? Date.parse(resetsAt) : Number.NaN
  if (!Number.isFinite(endMs)) return { ticks: [], gaps: [] }
  const windowStartMs = endMs - windowMs
  if (now - windowStartMs < DAY_MS) return { ticks: [], gaps: [] }

  const sorted = samples
    .filter((s) => Number.isFinite(s.at) && Number.isFinite(s.leftPct) && s.at >= windowStartMs && s.at <= now)
    .sort((a, b) => a.at - b.at)
  if (!sorted.length) return { ticks: [], gaps: [] }

  const curLeft = clampPct(currentLeftPct)
  const curPos = scaledFillPct(curLeft, factor)
  const boundaries: ({ day: number; leftPct: number; posPct: number } | null)[] = [
    { day: 0, leftPct: curLeft, posPct: curPos },
  ]

  let maxK = 0
  for (let k = 1; k <= 7; k++) {
    const targetMs = now - k * DAY_MS
    if (targetMs <= windowStartMs) break
    maxK = k
    const leftPct = sampleAt(sorted, targetMs)
    if (leftPct === null) {
      boundaries.push(null)
    } else {
      boundaries.push({ day: k, leftPct, posPct: scaledFillPct(leftPct, factor) })
    }
  }

  if (maxK === 0) return { ticks: [], gaps: [] }

  const ticks: DailyTick[] = []
  for (let k = 1; k <= maxK; k++) {
    const b = boundaries[k]
    if (!b) continue
    if (b.leftPct * factor >= 100) continue
    if (b.posPct <= curPos || b.posPct >= 100) continue
    ticks.push({ day: k, leftPct: b.leftPct, posPct: b.posPct })
  }

  const rawGaps: DailyGap[] = []
  const pushGap = (day: number, leftPct: number, rightPct: number, startPosPct: number, endPosPct: number) => {
    const delta = Math.round(rightPct - leftPct)
    if (delta <= 0 || endPosPct <= startPosPct) return
    rawGaps.push({
      day,
      label: `d${day}`,
      delta,
      deltaText: `\u2212${delta}`,
      leftPct,
      rightPct,
      startPosPct,
      endPosPct,
      centerPct: (startPosPct + endPosPct) / 2,
      showLabel: false,
      showDelta: false,
    })
  }

  for (let k = 0; k < maxK; k++) {
    const leftB = boundaries[k]
    const rightB = boundaries[k + 1]
    if (!leftB || !rightB) continue
    if (leftB.leftPct * factor >= 100) continue
    const endPos = Math.min(100, rightB.posPct)
    pushGap(k, leftB.leftPct, rightB.leftPct, leftB.posPct, endPos)
  }

  const lastB = boundaries[maxK]
  if (lastB && factor === 1 && lastB.leftPct < 100) {
    pushGap(maxK, lastB.leftPct, 100, lastB.posPct, 100)
  }

  const placedTop: [number, number][] = []
  for (const g of rawGaps) {
    const cx = (g.centerPct / 100) * barWidthPx
    const w = g.label.length * LABEL_CHAR_PX + LABEL_PAD_PX
    const x0 = cx - w / 2
    const x1 = cx + w / 2
    if (fitsInterval(placedTop, x0, x1, barWidthPx)) {
      g.showLabel = true
      placedTop.push([x0, x1])
    }
  }

  const dropAllDeltas = compact && rawGaps.length > 3
  const placedBot: [number, number][] = []
  if (!dropAllDeltas) {
    for (const g of rawGaps) {
      if (!g.showLabel) continue
      const cx = (g.centerPct / 100) * barWidthPx
      const w = g.deltaText.length * DELTA_CHAR_PX + LABEL_PAD_PX
      const x0 = cx - w / 2
      const x1 = cx + w / 2
      if (fitsInterval(placedBot, x0, x1, barWidthPx)) {
        g.showDelta = true
        placedBot.push([x0, x1])
      }
    }
  }

  return { ticks, gaps: rawGaps }
}

export function formatDailySummary(gaps: DailyGap[]): string {
  return gaps.map((g) => `${g.label} ${g.deltaText}`).join(' · ')
}
