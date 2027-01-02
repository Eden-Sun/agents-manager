export const PRICES_AS_OF = '2027-01-02'

export interface ModelPrice {
  in: number
  out: number
}

const FAMILY_PRICES: Record<string, ModelPrice> = {
  haiku: { in: 0.1, out: 0.5 },
  sonnet: { in: 2, out: 10 },
  opus: { in: 4, out: 20 },
  fable: { in: 8, out: 40 },
  flash: { in: 0.75, out: 3.75 },
  hydrogen: { in: 1.5, out: 7.5 },
  helium: { in: 1.5, out: 7.5 },
  neon: { in: 3, out: 15 },
  carbon: { in: 4, out: 20 },
  argon: { in: 4, out: 20 },
  luna: { in: 0.1, out: 0.5 },
  sol: { in: 2, out: 10 },
  astra: { in: 8, out: 40 },
  terra: { in: 1, out: 5 },
}

const PREFIX_FAMILIES: Record<string, readonly string[]> = {
  claude: ['haiku', 'sonnet', 'opus', 'fable'],
  gemini: ['flash', 'hydrogen', 'helium', 'neon', 'carbon', 'argon'],
  gpt: ['luna', 'sol', 'astra', 'terra'],
}

export function modelPrice(id: string | null | undefined): ModelPrice | null {
  if (!id) return null
  const tokens = id.toLowerCase().split(/[-_.\s]+/).filter(Boolean)
  if (tokens.length === 1) return PREFIX_FAMILIES.claude.includes(tokens[0]) ? FAMILY_PRICES[tokens[0]] : null
  if (tokens.includes('orchestrator')) return null
  const families = Object.prototype.hasOwnProperty.call(PREFIX_FAMILIES, tokens[0]) ? PREFIX_FAMILIES[tokens[0]] : null
  const family = families?.find((f) => tokens.slice(1).includes(f))
  return family ? FAMILY_PRICES[family] : null
}

const usd = (n: number) => `$${Number.isInteger(n) ? n : n.toFixed(2)}`

export function formatModelPrice(p: ModelPrice): string {
  return `${usd(p.in)} / ${usd(p.out)}`
}

export function compareModelPrices(a: string, b: string): number {
  const pa = modelPrice(a)
  const pb = modelPrice(b)
  if (!pa || !pb) return pa ? -1 : pb ? 1 : 0
  return pa.out - pb.out || pa.in - pb.in
}

export function sortByPrice<T>(items: readonly T[], idOf: (item: T) => string): T[] {
  return items
    .map((item, i) => ({ item, i }))
    .sort((a, b) => compareModelPrices(idOf(a.item), idOf(b.item)) || a.i - b.i)
    .map((x) => x.item)
}
