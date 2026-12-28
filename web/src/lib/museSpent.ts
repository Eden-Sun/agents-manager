export function formatSpent(microusd: number): string {
  const usd = microusd / 1_000_000
  if (usd < 0.01) return '$0'
  if (usd < 10) return `$${usd.toFixed(2)}`
  if (usd < 1000) return `$${usd.toFixed(1)}`
  return `$${Math.round(usd)}`
}
