export function leftPct(usedPct: number): number {
  const left = Math.max(0, 100 - usedPct)
  return left < 10 ? Math.round(left * 10) / 10 : Math.round(left)
}

export function leftText(pct: number): string {
  return pct > 0 && Math.round(pct) === 0 ? '<1' : String(Math.round(pct))
}

export function leftFill(pct: number): number {
  return pct <= 0 ? 0 : Math.min(100, Math.max(Math.round(pct), 3))
}
