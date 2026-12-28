import { cacheLevel, cacheState } from './cacheClock'
import { modelMatches } from './modelMatches'
import { solWindowApplies } from './codexContextWindow'
import type { PromptCacheInfo, ResumeCacheInfo } from '../api/types'
import { isClaudeHarness, type BotKind } from '../api/types'
import { t } from './i18n'

export interface CostStatus {
  context_used_pct: number | null
  context_used_tokens: number | null
  context_size: number | null
  prompt_cache?: PromptCacheInfo | null
  context_unknown?: boolean
}

export interface CacheInput {
  kind: string | null | undefined
  promptCache?: PromptCacheInfo | null
  resumeCache?: ResumeCacheInfo | null
  model?: string | null
  status: CostStatus | null | undefined
  lastApiAt: string | null | undefined
  keptWarmAt?: string | null
  ttlSecs: number | null | undefined
  apiLastTokens?: number | null
  fiveHourLeft?: number | null
  sevenDayLeft?: number | null
  fableLeft?: number | null
  nowMs: number
  working: boolean
}

export interface CacheView {
  state: 'hot' | 'cold' | 'api'
  mins: number | null
  working: boolean
  approx: boolean
  rewriteTokens: number | null
  fiveHourPct?: number | null
  fiveHourLeft?: number | null
  costWindow?: '7d'
  notFablePool?: boolean
  coldUsd?: number
  warmUsd?: number
  billed?: boolean
  contextUnknown?: boolean
}

export function tokensK(n: number): string {
  if (n >= 999_500) {
    const m = Math.round(n / 100_000) / 10
    return `${m >= 10 || Number.isInteger(m) ? Math.round(m) : m.toFixed(1)}M`
  }
  if (n >= 1000) return `${Math.round(n / 1000)}K`
  return String(Math.round(n))
}

export function tokensLower(n: number): string {
  return tokensK(n).replace('K', 'k')
}

export function compactTokens(n: number): string {
  if (n >= 999_500) {
    const m = Math.round(n / 100_000) / 10
    return `${m >= 10 || Number.isInteger(m) ? Math.round(m) : m.toFixed(1)}M`
  }
  if (n >= 1000) return `${Math.round(n / 1000)}k`
  return String(n)
}

function pctText(n: number): string {
  const r = Math.round(n * 10) / 10
  return `${Number.isInteger(r) ? r : r.toFixed(1)}%`
}

export function contextTokens(s: CostStatus | null | undefined, pc?: PromptCacheInfo | null): number | null {
  if (pc?.context_used_tokens != null && pc.context_used_tokens > 0) return pc.context_used_tokens
  const size = pc?.context_size ?? s?.context_size ?? null
  if (s && s.context_used_tokens !== null && s.context_used_tokens > 0 && (size === null || s.context_used_tokens <= size)) {
    return s.context_used_tokens
  }
  const pct = pc?.context_used_pct ?? s?.context_used_pct ?? null
  if (pct !== null && size !== null && size > 0) return (pct / 100) * size
  if (s && s.context_used_tokens !== null && s.context_used_tokens > 0) return s.context_used_tokens
  return null
}

export function contextFallback(input: CacheInput): { pct: string; detail: string | null } | null {
  if (!isClaudeHarness(input.kind as BotKind) && input.kind !== 'codex') return null
  if (input.status?.context_used_pct != null) return null
  const pc = input.promptCache ?? input.status?.prompt_cache ?? null
  if (solWindowApplies(input.kind, input.model)) return null
  if (pc?.context_used_pct == null) return null
  const used = contextTokens(input.status, pc)
  const detail = used !== null && pc.context_size ? `${tokensLower(used)}/${tokensLower(pc.context_size)}` : null
  return { pct: pctText(pc.context_used_pct), detail }
}

function fromPromptCache(pc: PromptCacheInfo, input: CacheInput, fallbackTokens: number | null): CacheView | undefined {
  const { nowMs, working } = input
  if (pc.warm === null && pc.expires_at === null) return undefined
  const approx = pc.source === 'rollout_estimate'
  if (working) return { state: 'hot', mins: null, working: true, approx, rewriteTokens: null }
  const exp = pc.expires_at !== null ? (pc.expires_at > 1e12 ? pc.expires_at : pc.expires_at * 1000) : null
  const remaining = exp !== null ? Math.round((exp - nowMs) / 1000) : null
  if (pc.warm !== false && (remaining === null || remaining > 0)) {
    return { state: 'hot', mins: remaining === null ? null : Math.max(1, Math.ceil(remaining / 60)), working: false, approx, rewriteTokens: null }
  }
  return { state: 'cold', mins: null, working: false, approx, rewriteTokens: pc.recache_tokens_if_cold ?? fallbackTokens, ...coldCost(pc, input), ...(pc.cold_usd != null ? { coldUsd: pc.cold_usd, warmUsd: pc.warm_usd ?? undefined } : null) }
}

function coldCost(pc: PromptCacheInfo, input: CacheInput): Pick<CacheView, 'fiveHourPct' | 'fiveHourLeft' | 'costWindow' | 'notFablePool'> | null {
  if (pc.cold_five_hour_pct != null) return { fiveHourPct: pc.cold_five_hour_pct, fiveHourLeft: input.fiveHourLeft ?? null }
  if (pc.cold_seven_day_pct == null) return null
  const fable = /fable/i.test(input.model ?? '') && input.fableLeft != null && input.sevenDayLeft != null && input.fableLeft <= input.sevenDayLeft
  return { fiveHourPct: pc.cold_seven_day_pct, fiveHourLeft: fable ? null : (input.sevenDayLeft ?? null), costWindow: '7d', ...(fable ? { notFablePool: true } : null) }
}

export function isMuseApiCache(kind: string | null | undefined, model: string | null | undefined): boolean {
  return kind === 'muse-claude' || modelMatches(model, 'muse-ember-1.1-api')
}

export function cacheView(input: CacheInput): CacheView | null {
  const { kind, status, lastApiAt, ttlSecs, nowMs, working } = input
  if (!isClaudeHarness(kind as BotKind) && kind !== 'claude-api' && kind !== 'codex') return null
  if (isMuseApiCache(kind, input.model)) return { state: 'api', mins: null, working, approx: false, rewriteTokens: null }
  const pc = input.promptCache ?? status?.prompt_cache ?? null
  const tokens = kind === 'claude-api' ? (input.apiLastTokens ?? null) : contextTokens(status, pc)
  const viaPc = pc ? fromPromptCache(pc, input, tokens) : undefined
  if (viaPc !== undefined) return markUnknown(viaPc, status)
  const cs = cacheState(lastApiAt, ttlSecs, nowMs, working, input.keptWarmAt)
  if (!cs) return null
  if (working) return { state: 'hot', mins: null, working: true, approx: false, rewriteTokens: null }
  if (cs.level === 'cold') return markUnknown({ state: 'cold', mins: null, working: false, approx: false, rewriteTokens: tokens }, status)
  return { state: 'hot', mins: Math.max(1, Math.ceil(cs.remainingSecs / 60)), working: false, approx: false, rewriteTokens: null }
}

function markUnknown(v: CacheView, status: CostStatus | null | undefined): CacheView {
  return v.state === 'cold' && v.rewriteTokens === null && status?.context_unknown ? { ...v, contextUnknown: true } : v
}

export function cacheLabel(v: CacheView): string {
  if (v.state === 'api') return t('永快取 · 不過期')
  if (v.state === 'cold') return v.approx ? t('已冷（約）') : t('已冷')
  if (v.mins === null) return t('熱')
  return v.approx
    ? t('熱（約剩 {n} 分）', { n: v.mins })
    : t('熱（剩 {n} 分）', { n: v.mins })
}

export function wholePct(pct: number): string {
  return pct < 1 ? '<1%' : `${Math.round(pct)}%`
}

function fiveHourShort(v: CacheView): number | null {
  if (v.fiveHourPct == null || v.fiveHourLeft == null) return null
  const left = Math.max(0, Math.floor(v.fiveHourLeft))
  return Math.max(1, Math.round(v.fiveHourPct)) > left ? left : null
}

function costWindow(v: CacheView): string {
  return v.costWindow ?? '5h'
}

function costPct(v: CacheView): string {
  const pct = v.fiveHourPct!
  if (v.approx || pct >= 1) return wholePct(pct)
  return pct < 0.1 ? '<0.1%' : `${pct.toFixed(1)}%`
}

export function usdText(n: number): string {
  return n < 0.01 ? '<$0.01' : `$${n.toFixed(2)}`
}

function withUsd(text: string, v: CacheView): string {
  if (v.coldUsd == null) return text
  const full = t('{text}，冷啟動約 {cost} 等值', { text, cost: usdText(v.coldUsd) })
  return v.warmUsd == null ? full : t('{text}（熱的時候約 {cost}）', { text: full, cost: usdText(v.warmUsd) })
}

function chipUsd(text: string, v: CacheView): string {
  return v.coldUsd == null ? text : t('{text} · 等值 {cost}', { text, cost: usdText(v.coldUsd) })
}

function withFiveHour(text: string, v: CacheView): string {
  if (v.fiveHourPct == null) return text
  const window = costWindow(v)
  const base = t('{text}，約耗 {window} {pct}', { text, window, pct: costPct(v) })
  const full = v.approx ? base : t('{text}（不含壓縮）', { text: base })
  const cost = v.notFablePool ? t('{text}（非 Fable 池）', { text: full }) : full
  const left = fiveHourShort(v)
  return left === null ? cost : t('{text}；{window} 只剩 {left}%，不夠', { text: cost, window, left })
}

function chipFiveHour(text: string, v: CacheView): string {
  if (v.fiveHourPct == null) return text
  const left = fiveHourShort(v)
  const window = costWindow(v)
  return left === null ? `${text} · ${window} ${costPct(v)}` : t('快取冷 · {window} 只剩 {left}%，不夠', { window, left })
}

export function coldChipText(v: CacheView | null): string | null {
  if (!v || v.working || v.state !== 'cold' || v.rewriteTokens === null) return null
  return chipUsd(chipFiveHour(t('快取冷 · 重寫 {tokens}', { tokens: tokensK(v.rewriteTokens) }), v), v)
}

export function coldChipShort(v: CacheView | null): string | null {
  if (!v || v.working) return null
  if (v.state === 'hot' && v.mins !== null && v.mins <= 2) return t('快取將過期')
  if (v.state !== 'cold') return null
  if (v.rewriteTokens === null) return t('快取冷')
  if (v.coldUsd == null || fiveHourShort(v) !== null) return chipFiveHour(t('快取冷 · {tokens}', { tokens: tokensK(v.rewriteTokens) }), v)
  const size = v.fiveHourPct == null ? tokensK(v.rewriteTokens) : `${costWindow(v)} ${costPct(v)}`
  return chipUsd(t('冷快取 · {size}', { size }), v)
}

export function coldPlaceholder(v: CacheView | null, phone: boolean): string | null {
  if (!v || v.working || v.state !== 'cold') return null
  const cost = v.coldUsd == null ? null : usdText(v.coldUsd)
  if (v.fiveHourPct == null) {
    if (cost === null) return null
    if (v.billed) return phone ? t('快取冷，送出約 {cost}', { cost }) : t('快取已冷，送出約 {cost}', { cost })
    return phone ? t('快取冷，送出約 {cost} 等值', { cost }) : t('快取已冷，送出約 {cost} 等值', { cost })
  }
  const base = pctPlaceholder(v, phone)
  if (cost === null) return base
  if (!phone) return t('{text}（等值 {cost}）', { text: base, cost })
  return fiveHourShort(v) !== null ? base : t('冷 {window} {pct} 等值{cost}', { window: costWindow(v), pct: costPct(v), cost })
}

function pctPlaceholder(v: CacheView, phone: boolean): string {
  const pct = costPct(v)
  const window = costWindow(v)
  const left = fiveHourShort(v)
  if (left === null) return phone ? t('快取冷，送出約耗 {window} {pct}', { window, pct }) : t('快取已冷，送出約耗 {window} {pct}', { window, pct })
  return phone ? t('快取冷 耗 {window} {pct} 剩 {left}%', { window, pct, left }) : t('快取已冷，約耗 {window} {pct}，只剩 {left}%', { window, pct, left })
}

export function coldWarning(v: CacheView | null): string | null {
  if (!v || v.working) return null
  if (v.state === 'hot' && v.mins !== null && v.mins <= 2) {
    return t('快取快過期，繼續工作就送出／可先壓縮')
  }
  if (v.state !== 'cold') return null
  return v.rewriteTokens !== null
    ? withUsd(withFiveHour(t('快取已過期，送出這則會重寫約 {tokens}', { tokens: tokensK(v.rewriteTokens) }), v), v)
    : v.contextUnknown
      ? t('快取已過期；剛壓縮或接回過，context 大小下一回合才知道')
      : t('快取已過期，送出這則會重寫整段 context')
}

const API_WRITE_USD_PER_M: Record<string, { m5: number; h1: number }> = {
  'claude-opus-5-6': { m5: 5, h1: 8 },
  'claude-opus-5-5': { m5: 5, h1: 8 },
  'claude-fable-5-2': { m5: 10, h1: 16 },
}

export function apiRewriteUsd(tokens: number, model: string | null | undefined, ttlSecs: number | null | undefined, fast: boolean): number | null {
  const rate = model ? API_WRITE_USD_PER_M[model] : undefined
  return rate ? (tokens / 1_000_000) * (ttlSecs === 3600 ? rate.h1 : rate.m5) * (fast ? 2 : 1) : null
}

export function clockText(secs: number): string {
  const s = Math.max(0, Math.floor(secs))
  const p = (n: number) => String(n).padStart(2, '0')
  const h = Math.floor(s / 3600)
  return h > 0 ? `${h}:${p(Math.floor((s % 3600) / 60))}:${p(s % 60)}` : `${Math.floor(s / 60)}:${p(s % 60)}`
}

export interface ApiCacheInfo { last_request_at: string | null; ttl_secs: number | null; expires_at: string | null; working: boolean }

export function apiCacheChip(cache: ApiCacheInfo, nowMs: number, ctxTokens: number | null, model: string | null | undefined, fast: boolean): { label: string; level: 'fresh' | 'warn' | 'low' | 'cold' | 'hot' | 'api'; title: string } | null {
  if (cache.working) return { label: t('熱'), level: 'hot', title: t('回合進行中，快取是熱的{when}', { when: '' }) }
  if (!cache.last_request_at || !cache.ttl_secs || !cache.expires_at) return null
  const view = cacheView({ kind: 'claude-api', status: null, lastApiAt: cache.last_request_at, ttlSecs: cache.ttl_secs, nowMs, working: false, apiLastTokens: ctxTokens })
  const remaining = Math.ceil((Date.parse(cache.expires_at) - nowMs) / 1000)
  if (!view || view.state === 'cold' || !(remaining > 0)) {
    const usd = ctxTokens !== null ? apiRewriteUsd(ctxTokens, model, cache.ttl_secs, fast) : null
    return {
      label: usd === null ? t('已冷') : t('已冷（重寫約 ${cost}）', { cost: usd.toFixed(2) }),
      level: 'cold',
      title: apiColdWarning(view ?? { state: 'cold', mins: null, working: false, approx: false, rewriteTokens: ctxTokens }, model, cache.ttl_secs, fast, ctxTokens) ?? t('快取已冷'),
    }
  }
  return { label: t('剩 {time}', { time: clockText(remaining) }), level: cacheLevel(remaining), title: t('快取 {ttl} 保留，倒數至最近一次請求完成後 {ttl}', { ttl: cache.ttl_secs === 3600 ? '1h' : '5m' }) }
}

export function apiColdWarning(v: CacheView | null, model: string | null | undefined, ttlSecs: number | null | undefined, fast: boolean, lastTokens?: number | null): string | null {
  if (!v || v.working) return null
  const cold = v.state === 'cold'
  const expiring = v.state === 'hot' && v.mins !== null && v.mins <= 2
  if (!cold && !expiring) return null
  const rate = model ? API_WRITE_USD_PER_M[model] : undefined
  const tokens = v.rewriteTokens ?? lastTokens ?? null
  const lead = cold ? t('快取已冷') : t('快取快過期，繼續工作就送出／可先壓縮')
  if (tokens === null) return t('{lead}：下一則會重寫整段 context', { lead })
  if (!rate) return t('{lead}：下一則約重寫 {tokens} token', { lead, tokens: tokensK(tokens) })
  const usd = apiRewriteUsd(tokens, model, ttlSecs, fast)!
  return t('{lead}：下一則約重寫 {tokens} token（約 ${cost}）', { lead, tokens: tokensK(tokens), cost: usd.toFixed(2) })
}
