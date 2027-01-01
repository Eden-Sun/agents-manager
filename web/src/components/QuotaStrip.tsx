import { ForecastSlot, PoolForecastLine, forecastMock, forecastVariant, type PoolInput } from './QuotaForecast'
import type { QuotaForecast } from '../api/types'
import { useDismiss } from '../lib/useDismiss'
import { AGY_DEFAULT_IDENTITY, quotaIdentityLabel } from '../lib/defaultIdentity'
import { fmtDateTime } from '../lib/userTime'
import { CodexResetHint } from './CodexResetHint'
import { QuotaRowFoot } from './QuotaWeekRatio'
import { useCodexReset } from '../store/codexReset'
import { leftFill, leftPct, leftText } from '../lib/quotaLeft'
import { claudeGptPool, type ClaudeGptPool, type PoolTag, type PoolWindow } from '../lib/claudeGptPool'
import { Fragment, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import type { BotKind, Identity, KindQuota, QuotaLimitHit, QuotaMap, QuotaResetCredits, QuotaWindow } from '../api/types'
import { BOT_KINDS, LOCAL_HOST, quotaKey } from '../api/types'
import { identityPrefKey, kindPrefKey } from '../api'
import { identitiesOfHost, identityStatusOfHost, quotaClaimantsOf, toolsOfHost, useStore } from '../store/store'
import { useT } from '../lib/i18n'
import { TurboFableMark } from './TurboMarks'
import { PHONE_LANDSCAPE_QUERY, PHONE_QUERY, useMediaQuery } from '../hooks/useMediaQuery'
import './mobileQuota.css'
import { claudePoolWeeklyRemainingOf, isQuotaExhausted, quotaEntryKey, quotaPoolKey, setQuotaExhausted, useExhaustedQuota, weeklyIncreased, weeklyRemainingOf } from '../store/quotaExhausted'
import { applyQuotaOrder, movedQuotaOrder, setQuotaOrder, useQuotaOrder } from '../lib/quotaOrder'
import { DEFAULT_IDENTITY, quotaBaseKey, weeklyOnlyKind } from '../store/quotaLookup'
import { ApiBalanceGroup } from './ApiBalanceGroup'
import { BalanceQuotaChip } from './BalanceQuotaChip'
import { useClaudeBalanceVisible, useGeminiBalanceVisible, useOpenAiBalanceVisible } from './balanceHooks'
import { OpenAiBalanceChip } from './OpenAiBalanceChip'
import { GeminiBalanceChip } from './GeminiBalanceChip'
import { MuseClaudeChip } from './MuseClaudeChip'
import { museChipVisible, useMuseApiSettings } from '../lib/museChip'
import { DEFAULT_ACCOUNT, kindBots } from '../store/identityRows'
import { ConfirmDialog } from './ConfirmDialog'
import { installKindOnHost } from '../lib/onboardingActions'
import { KindIcon } from './KindTag'
import { KIND_LABEL } from './kindMeta'
import { QuotaLoginShell } from './QuotaLoginShell'
import { IdentityCliLogin, QuotaLoginSlash } from './QuotaLoginSlash'
import { UpdateQuotaChip } from './UpdateQuotaChip'
import { agyOwnQuotaError, agyQuotaErrorText, gaugePlaceholderKey } from '../lib/agyQuotaError'
import { claudeExpiryState, formatExpiryTime } from '../lib/claudeLoginExpiry'
import { useAgyMissing } from './agyInstallState'
import { creditRows, creditUrgent, fmtCreditDate, fmtCreditIn, nearestCreditLeft } from '../lib/resetCredits'
import { fmtLeft, fmtLeftLong, msUntil } from '../lib/quotaReset'
import { timeMark } from '../lib/quotaTimeMark'
import { fiveHourSoonMinutes, scaledFillPct, scaledWindowName, windowScale, type QuotaScaleUnit } from '../lib/quotaScale'
import { CODEX_LOGIN_GUIDE, MUSE_LOGIN_GUIDE, cliLoginCommand, identityEnv, shouldUseIdentityLogin } from '../lib/quotaLogin'
import './quotaLimitHit.css'
import { carriedOverAt, readingOverPeriod, windowUpdatedAt } from '../lib/quotaWindowAge'
import { noFiveHourCap, projectNoFiveHour } from '../lib/quotaNoFiveHour'
import { useQuotaDailyHistory } from '../api/quotaHistory'
import { computeDailyMarks, formatDailySummary, type QuotaHistorySample } from '../lib/quotaDailyMarks'
import { QuotaDailyMarks } from './QuotaDailyMarks'
import { QuotaWorthText } from './QuotaWorthText'
import { quotaBarWorth, type QuotaBarWorth } from '../lib/quotaBarWorth'
import { limitHitMessage, limitHitWhen } from '../lib/limitHitWhen'
import './quotaStrip.css'
import { useUserTimeZone } from '../lib/userTime'

const STRIP_FADE_PX = 10
const EMPTY_EXPIRY: Record<string, number> = {}
const QUERYABLE: readonly BotKind[] = BOT_KINDS.filter((k) => k !== 'muse-claude')

type QuotaEntry = { key: string; fullKey: string; kind: BotKind; identity: string | null }

function scopeToHost(quota: QuotaMap, host: string): QuotaMap {
  const out: QuotaMap = {}
  const prefix = `${host}/`
  for (const [k, v] of Object.entries(quota)) {
    if (host === LOCAL_HOST) {
      if (!k.includes('/')) out[k] = v
    } else if (k.startsWith(prefix)) {
      out[k.slice(prefix.length)] = v
    }
  }
  return out
}

function hostLabel(host: string, t: ReturnType<typeof useT>): string {
  return host === LOCAL_HOST ? t('本機') : host
}

function quotaTitle(host: string, t: ReturnType<typeof useT>): string {
  return host === LOCAL_HOST ? t('本機額度') : t('{host} 的額度', { host })
}

function useEntryQuota(entry: QuotaEntry): KindQuota | null {
  const raw = useStore((s) => s.quota[entry.fullKey] ?? null)
  return useMemo(() => projectNoFiveHour(entry.kind, raw), [entry.kind, raw])
}

function useLoggedOut(entry: QuotaEntry, host: string): boolean {
  return useStore((s) => {
    const name = entry.identity
    if (!name) return toolsOfHost(s, host)[entry.kind]?.logged_in === false
    return identityStatusOfHost(s, host)[name]?.logged_in === false
  })
}

function useLoggedIn(entry: QuotaEntry, host: string): boolean {
  return useStore((s) => {
    const name = entry.identity
    if (!name) return toolsOfHost(s, host)[entry.kind]?.logged_in === true
    return identityStatusOfHost(s, host)[name]?.logged_in === true
  })
}

function useClaudeExpiry(entry: QuotaEntry, host: string, now: number): ReturnType<typeof claudeExpiryState> {
  const expiresAt = useStore((s) => {
    if (entry.kind !== 'claude') return null
    const map = host === LOCAL_HOST ? s.localClaudeLoginExpiresAt : (s.hosts.find((h) => h.name === host)?.claude_login_expires_at ?? EMPTY_EXPIRY)
    return map[entry.identity ?? 'cc0'] ?? null
  })
  return claudeExpiryState(expiresAt, now)
}

function entryLoginExpired(q: KindQuota | null, claudeExpiry: ReturnType<typeof claudeExpiryState>): boolean {
  return q?.error_reason === 'login_expired' || claudeExpiry?.stage === 'expired'
}

function useNoReadingReason(entry: QuotaEntry, host: string): 'missing' | 'unsupported' | null {
  return useStore((s) => {
    if (toolsOfHost(s, host)[entry.kind]?.installed === false) return 'missing'
    return host === LOCAL_HOST && s.platform === 'windows' && (entry.kind === 'claude' || entry.kind === 'agy') ? 'unsupported' : null
  })
}

type Level = 'crit' | 'warn' | 'ok'

function remaining(w: QuotaWindow | null | undefined): number | null {
  if (!w) return null
  return leftPct(w.used_pct)
}

const WIN_BUCKETS = {
  five: ['five_hour', 'gemini'],
  week: ['seven_day', 'gemini_weekly'],
  fable: ['fable'],
  argon: [] as string[],
  cgFive: ['claude_gpt'],
  cgWeek: ['claude_gpt_weekly'],
}

const KNOWN_LIMIT_BUCKETS = new Set([...WIN_BUCKETS.five, ...WIN_BUCKETS.week, ...WIN_BUCKETS.fable, ...WIN_BUCKETS.cgFive, ...WIN_BUCKETS.cgWeek, 'opus', 'sonnet'])

function bucketsForWin(name: string): string[] {
  if (name === '5h') return WIN_BUCKETS.five
  if (name === '7d' || name === '週') return WIN_BUCKETS.week
  if (name === 'F') return WIN_BUCKETS.fable
  return WIN_BUCKETS.argon
}

function poolBuckets(label: string): { five: string[]; week: string[] } {
  return label === 'C' ? { five: WIN_BUCKETS.cgFive, week: WIN_BUCKETS.cgWeek } : { five: WIN_BUCKETS.five, week: WIN_BUCKETS.week }
}

function limitHitFor(q: KindQuota | null | undefined, buckets: string[]): boolean {
  const hit = q?.limit_hit
  if (!hit) return false
  if (!hit.bucket) return true
  return buckets.includes(hit.bucket)
}

function hitUntilFuture(q: KindQuota | null | undefined, now: number): string | null {
  const until = q?.limit_hit?.until
  if (!until) return null
  const at = Date.parse(until)
  return Number.isNaN(at) || at <= now ? null : until
}

function hitZeroWindow(q: KindQuota | null | undefined, buckets: string[], now: number): { until: string | null } | null {
  const hit = q?.limit_hit
  if (!hit?.bucket || !buckets.includes(hit.bucket)) return null
  const until = hitUntilFuture(q, now)
  if (!until && hit.until) return null
  return { until }
}

function poolHitZeroDrawn(q: KindQuota | null | undefined, pool: ClaudeGptPool | null, label: string, now: number): boolean {
  if (!pool) return false
  const pb = poolBuckets(label)
  if (pool.notStarted) return Boolean(hitZeroWindow(q, pb.five, now))
  return Boolean((pool.five && hitZeroWindow(q, pb.five, now)) || (pool.week && hitZeroWindow(q, pb.week, now)))
}

function windowHitZeroDrawn(q: KindQuota | null | undefined, w: QuotaWindow | null | undefined, win: WindowName, now: number): boolean {
  return remaining(w) !== null && Boolean(hitZeroWindow(q, bucketsForWin(win), now))
}

function zeroHitTitle(hz: { until: string | null } | null, effReset: string | null | undefined, message: string | undefined, t: ReturnType<typeof useT>): string | undefined {
  const base = effReset ? t('重置時刻 {time}', { time: fmtTime(effReset) }) : ''
  const msg = hz ? limitHitMessage(message ?? '') : ''
  return [base, msg].filter(Boolean).join('\n') || undefined
}

function blockedNote(hit: QuotaLimitHit | null | undefined, buckets: string[], perModel: boolean, until: string | null, now: number): string | null {
  if (!hit) return null
  const left = msUntil(until, now)
  const when = left !== null && left > 0 ? fmtLeftLong(left) : null
  if (perModel && (hit.bucket === 'opus' || hit.bucket === 'sonnet')) {
    const model = hit.bucket === 'opus' ? 'Opus' : 'Sonnet'
    return when ? `${model} 0% ↻${when}` : `${model} 0%`
  }
  if (!limitHitFor({ limit_hit: hit } as KindQuota, buckets)) return null
  return when ? `0% ↻${when}` : '0%'
}

function limitAccountLevel(q: KindQuota | null | undefined): boolean {
  const hit = q?.limit_hit
  return Boolean(hit && (!hit.bucket || !KNOWN_LIMIT_BUCKETS.has(hit.bucket)))
}

function bucketWinLabel(bucket: string, t: ReturnType<typeof useT>): string | null {
  if (bucket === 'five_hour' || bucket === 'gemini') return t('5 小時')
  if (bucket === 'seven_day' || bucket === 'gemini_weekly') return t('7 天')
  if (bucket === 'opus') return 'Opus'
  if (bucket === 'sonnet') return 'Sonnet'
  if (bucket === 'fable') return 'Fable'
  if (bucket === 'claude_gpt') return t('Claude·GPT 5 小時')
  if (bucket === 'claude_gpt_weekly') return t('Claude·GPT 每週')
  return null
}

function worst(q: KindQuota | null): Level {
  const windows = [q?.five_hour, q?.seven_day, q?.fable].filter((w): w is QuotaWindow => w != null)
  if (windows.some((w) => w.critical)) return 'crit'
  if (windows.some((w) => w.low)) return 'warn'
  return 'ok'
}

function fmtTime(iso: string | null | undefined): string {
  if (!iso) return '—'
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return '—'
  return fmtDateTime(d, { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hour12: false })
}

function staleAge(iso: string, now: number, t: ReturnType<typeof useT>): string {
  const at = Date.parse(iso)
  if (Number.isNaN(at)) return ''
  const minutes = Math.max(0, Math.floor((now - at) / 60_000))
  if (minutes < 1) return t('不到 1 分鐘')
  if (minutes < 60) return t('{n} 分鐘', { n: minutes })
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return minutes % 60 ? t('{hours} 小時{minutes} 分鐘', { hours, minutes: minutes % 60 }) : t('{hours} 小時', { hours })
  const days = Math.floor(hours / 24)
  return hours % 24 ? t('{days} 天{hours} 小時', { days, hours: hours % 24 }) : t('{days} 天', { days })
}

function staleSuffix(q: KindQuota | null, now: number, t: ReturnType<typeof useT>, kind?: BotKind): string {
  if (!q) return ''
  if (!q.stale && !(kind && readingOverPeriod(kind, q.updated_at, now))) return ''
  const age = staleAge(q.updated_at, now, t)
  return age ? t('（上次讀數，{age}前）', { age }) : t('（上次讀數）')
}

function entryLabel(entry: QuotaEntry): string {
  const identity = entry.identity ?? (entry.kind === 'agy' ? AGY_DEFAULT_IDENTITY : null)
  return identity ? `${KIND_LABEL[entry.kind]} · ${identity}` : KIND_LABEL[entry.kind]
}

function label(entry: QuotaEntry, q: KindQuota | null, loggedOut: boolean, loginExpired: boolean, now: number, t: ReturnType<typeof useT>): string {
  const parts = [entryLabel(entry)]
  const five0 = remaining(q?.five_hour)
  const five = five0 !== null && hitZeroWindow(q, WIN_BUCKETS.five, now) ? 0 : five0
  const seven0 = remaining(q?.seven_day)
  const seven = seven0 !== null && hitZeroWindow(q, WIN_BUCKETS.week, now) ? 0 : seven0
  const fable0 = remaining(q?.fable)
  const fable = fable0 !== null && hitZeroWindow(q, WIN_BUCKETS.fable, now) ? 0 : fable0
  const argon = entry.kind === 'agy' ? remaining(q?.argon_weekly) : null
  const cgFive0 = entry.kind === 'agy' ? remaining(q?.claude_gpt_five_hour) : null
  const cgFive = cgFive0 !== null && hitZeroWindow(q, WIN_BUCKETS.cgFive, now) ? 0 : cgFive0
  const cgWeek0 = entry.kind === 'agy' ? remaining(q?.claude_gpt_weekly) : null
  const cgWeek = cgWeek0 !== null && hitZeroWindow(q, WIN_BUCKETS.cgWeek, now) ? 0 : cgWeek0
  if (five === null && seven === null && fable === null && argon === null && cgFive === null && cgWeek === null) parts.push(loggedOut ? t('這台主機偵測不到登入，額度尚未取得') : t('額度尚未取得'))
  if (five !== null) parts.push(t('5 小時剩餘 {pct}%', { pct: leftText(five) }))
  if (seven !== null) {
    parts.push(weeklyOnlyKind(entry.kind) ? t('每週剩餘 {pct}%', { pct: leftText(seven) }) : t('7 天剩餘 {pct}%', { pct: leftText(seven) }))
  }
  if (fable !== null) parts.push(t('Fable 每週剩餘 {pct}%', { pct: leftText(fable) }))
  if (argon !== null) {
    parts.push(t('Argon 每週剩餘 {pct}%', { pct: leftText(argon) }))
    parts.push(t('Gemini 4 Argon 獨立週額度，不扣 Gemini 額度，沒有 5 小時限制'))
  }
  if (cgFive !== null) parts.push(t('Claude·GPT 5 小時剩餘 {pct}%', { pct: leftText(cgFive) }))
  if (cgWeek !== null) parts.push(t('Claude·GPT 每週剩餘 {pct}%', { pct: leftText(cgWeek) }))
  if (q?.limit_hit) {
    if (limitAccountLevel(q)) {
      parts.push(t('受限'))
    } else if (q.limit_hit.bucket) {
      const winLabel = bucketWinLabel(q.limit_hit.bucket, t)
      if (winLabel) {
        if (q.limit_hit.bucket === 'opus' || q.limit_hit.bucket === 'sonnet') {
          parts.push(t('{win} 用完', { win: winLabel }))
          const until = hitUntilFuture(q, now)
          if (until) parts.push(t('{win} {time} 重置', { win: winLabel, time: fmtTime(until) }))
        } else {
          parts.push(t('{win}被擋', { win: winLabel }))
        }
      }
    }
  }
  if (q?.five_hour?.resets_at) parts.push(t('5 小時 {time} 重置', { time: fmtTime(q.five_hour.resets_at) }))
  if (noFiveHourCap(entry.kind, q)) parts.push(t('5 小時無上限'))
  if (q?.seven_day?.resets_at) {
    parts.push(
      weeklyOnlyKind(entry.kind)
        ? t('每週 {time} 重置', { time: fmtTime(q.seven_day.resets_at) })
        : t('7 天 {time} 重置', { time: fmtTime(q.seven_day.resets_at) }),
    )
  }
  if (q?.fable?.resets_at) parts.push(t('Fable {time} 重置', { time: fmtTime(q.fable.resets_at) }))
  if (q?.argon_weekly?.resets_at) parts.push(t('Argon {time} 重置', { time: fmtTime(q.argon_weekly.resets_at) }))
  if (q?.claude_gpt_five_hour?.resets_at) parts.push(t('Claude·GPT 5 小時 {time} 重置', { time: fmtTime(q.claude_gpt_five_hour.resets_at) }))
  if (q?.claude_gpt_weekly?.resets_at) parts.push(t('Claude·GPT 每週 {time} 重置', { time: fmtTime(q.claude_gpt_weekly.resets_at) }))
  for (const [name, w] of [[t('5 小時'), q?.five_hour], [weekLabel(entry.kind) === '週' ? t('每週') : t('7 天'), q?.seven_day], ['Fable', q?.fable], ['Argon', q?.argon_weekly], [t('Claude·GPT 5 小時'), q?.claude_gpt_five_hour], [t('Claude·GPT 每週'), q?.claude_gpt_weekly]] as const) {
    const at = carriedOverAt(w, q?.updated_at)
    if (!at) continue
    const age = staleAge(at, now, t)
    parts.push(age ? t('{name}是沿用 {age}前的讀數', { name, age }) : t('{name}是沿用的讀數', { name }))
  }
  if (loginExpired) parts.push(t('登入過期，需重新登入'))
  const staleNote = staleSuffix(q, now, t, entry.kind)
  if (staleNote) parts.push(staleNote)
  return parts.join(t('，'))
}

function parseQuotaKey(key: string): QuotaEntry | null {
  const i = key.indexOf(':')
  const kind = (i === -1 ? key : key.slice(0, i)) as BotKind
  if (!QUERYABLE.includes(kind)) return null
  const identity = i === -1 ? null : key.slice(i + 1) || null
  if (identity !== null && !identity) return null
  return { key, fullKey: key, kind, identity }
}

function claudeIdentities(identities: Identity[]): Identity[] {
  return identities
    .filter((i) => i.kind === 'claude')
    .slice()
    .sort((a, b) => {
      if (a.name === 'cc0') return -1
      if (b.name === 'cc0') return 1
      return a.name.localeCompare(b.name, undefined, { numeric: true })
    })
}

function entryReactKey(entry: Omit<QuotaEntry, 'fullKey'>): string {
  return entry.identity ? `${entry.kind}:${entry.identity}` : entry.key
}

function collectEntries(quotaAll: QuotaMap, identities: Identity[], host: string): QuotaEntry[] {
  const quota = scopeToHost(quotaAll, host)
  const out: QuotaEntry[] = []
  const seenSlots = new Set<string>()
  const claudeIds = claudeIdentities(identities)

  const push = (entry: Omit<QuotaEntry, 'fullKey'>) => {
    const slot = entryReactKey(entry)
    if (seenSlots.has(slot)) return
    seenSlots.add(slot)
    out.push({ ...entry, fullKey: quotaKey(host, entry.key) })
  }

  if (claudeIds.length > 0) {
    for (const idn of claudeIds) push({ key: quotaBaseKey(quotaAll, host, 'claude', idn.name, claudeIds), kind: 'claude', identity: idn.name })
  } else if (quotaBaseKey(quota, LOCAL_HOST, 'claude', DEFAULT_IDENTITY, []) === 'claude') {
    push({ key: 'claude', kind: 'claude', identity: null })
  }

  for (const key of Object.keys(quota).sort()) {
    const entry = parseQuotaKey(key)
    if (!entry || entry.kind !== 'claude' || !entry.identity) continue
    if (quota[key] == null) continue
    push(entry)
  }

  for (const kind of ['codex', 'grok', 'agy', 'muse'] as const) {
    if (kind in quota) push({ key: kind, kind, identity: null })
  }

  const agyIds = identities.filter((i) => i.kind === 'agy')
  for (const idn of agyIds) push({ key: quotaBaseKey(quotaAll, host, 'agy', idn.name, agyIds), kind: 'agy', identity: idn.name })

  for (const key of Object.keys(quota).sort()) {
    const entry = parseQuotaKey(key)
    if (!entry || !entry.identity || entry.kind === 'claude' || entry.kind === 'agy') continue
    if (quota[key] == null) continue
    push(entry)
  }

  return out
}

function RiskDot({ level }: { level: Level }) {
  return <span className={`quota-risk ${level}`} aria-hidden="true" />
}

type WindowName = '5h' | '7d' | '週' | 'F' | 'Ar' | 'C' | 'G'

function useMinuteNow(): number {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 60_000)
    return () => clearInterval(id)
  }, [])
  return now
}

function StaleWindowMark({ at, name, now }: { at: string; name: string; now: number }) {
  const t = useT()
  const age = staleAge(at, now, t)
  return (
    <sup
      className="quota-window-stale"
      title={
        age
          ? t('{name} 這一格是沿用 {age}前的讀數——這幾次的狀態列沒有帶它，數字不一定是現況', { name, age })
          : t('{name} 這一格是沿用的讀數——這幾次的狀態列沒有帶它，數字不一定是現況', { name })
      }
    >
      {t('舊')}
    </sup>
  )
}

function LimitMark({ text }: { text: string }) {
  const t = useT()
  return (
    <span className="quota-limit-mark" aria-hidden="true" title={t('被擋')}>
      {text}
    </span>
  )
}

function TimeMark({ at }: { at: number | null }) {
  return at === null ? null : <i className="quota-bar-mark" aria-hidden="true" style={{ left: `${at}%` }} />
}

function soonDesc(min: number, t: ReturnType<typeof useT>): string {
  return t('5h 還有 {m} 分重置', { m: min })
}

function scaleDesc(name: string, pct: number, left: number, unit: QuotaScaleUnit, t: ReturnType<typeof useT>): string {
  return t('{name} 額度，刻度 {days} 天，剩餘 {pct}%，還有 {back} 重置', {
    name,
    days: unit === '3d' ? 3 : 1,
    pct: leftText(pct),
    back: fmtLeft(left),
  })
}

function Bar({
  pct,
  hit = false,
  mark = null,
  factor = 1,
  dailySamples,
  resetsAt,
  now,
  forecast,
}: {
  forecast?: QuotaForecast
  pct: number | null
  hit?: boolean
  mark?: number | null
  factor?: number
  dailySamples?: QuotaHistorySample[]
  resetsAt?: string | null
  now?: number
}) {
  const wrapRef = useRef<HTMLSpanElement>(null)
  const rounded = pct === null ? null : Math.round(pct)
  const lv = rounded === null ? 'nodata' : rounded <= 5 ? 'crit' : rounded <= 30 ? 'warn' : 'ok'
  const effectivePct = pct === null ? null : hit ? 0 : pct
  const fillPct = pct === null ? 0 : leftFill(hit || pct === 0 ? pct : scaledFillPct(pct, factor))
  const hasDaily = Boolean(
    dailySamples?.length &&
      effectivePct !== null &&
      now !== undefined &&
      computeDailyMarks({ samples: dailySamples, currentLeftPct: effectivePct, resetsAt, now, factor }).ticks.length > 0,
  )
  const after =
    forecastVariant() === 'c' && effectivePct !== null && !hit && forecast && forecast.verdict !== 'unknown'
      ? leftFill(scaledFillPct(Math.max(0, effectivePct - (forecast.need_pct ?? effectivePct)), factor))
      : null
  return (
    <span className="quota-bar-row">
      <span ref={wrapRef} className={`quota-bar-wrap${hasDaily ? ' has-daily' : ''}`}>
        <span className={`quota-bar ${lv}${lv === 'crit' && !hit && pct !== 0 ? ' tint' : ''}`}>
          <span className="quota-bar-fill" style={{ width: `${fillPct}%` }} />
          {after !== null && fillPct > after ? <span className="fc-ghost" style={{ left: `${after}%`, width: `${fillPct - after}%` }} /> : null}
        </span>
        {hasDaily && dailySamples && effectivePct !== null && now !== undefined ? (
          <QuotaDailyMarks wrapRef={wrapRef} samples={dailySamples} currentLeftPct={effectivePct} resetsAt={resetsAt} now={now} factor={factor} />
        ) : null}
        <TimeMark at={pct === null || hit || pct === 0 ? null : mark} />
      </span>
      <span className={`quota-bar-pct ${lv}${pct === null ? ' nodata' : ''}`} aria-hidden="true">
        {pct === null ? '—' : leftText(pct)}
      </span>
    </span>
  )
}

type StripRowSpec = {
  label: string
  pct: number | null
  resetsAt: string | null
  blocked: boolean
  staleAt: string | null
  name: string
  title?: string
  text?: string
}

function stripLevel(pct: number | null): 'ok' | 'low' | 'bad' | 'nodata' {
  if (pct === null) return 'nodata'
  const shown = Math.round(pct)
  if (shown <= 5) return 'bad'
  if (shown <= 30) return 'low'
  return 'ok'
}

function usedLeftText(left: number, t: ReturnType<typeof useT>): string {
  const m = Math.ceil(left / 60_000)
  const h = Math.floor(m / 60)
  const d = Math.floor(h / 24)
  if (d > 0) return t('{d}天{h}h', { d, h: h % 24 })
  return fmtLeft(left)
}

function usedLeftShort(left: number, phone: boolean, t: ReturnType<typeof useT>): string {
  const h = Math.floor(Math.ceil(left / 60_000) / 60)
  if (!phone || h < 10) return usedLeftText(left, t)
  return h < 24 ? `${h}h` : t('{d}天', { d: Math.floor(h / 24) })
}

function UsedUp({ resetsAt, now }: { resetsAt: string | null; now: number }) {
  const t = useT()
  const phone = useMediaQuery(PHONE_QUERY)
  const left = msUntil(resetsAt, now)
  if (left === null || left <= 0) {
    return (
      <span className="q-usedup">
        <strong className="q-usedup-zero">0%</strong>
      </span>
    )
  }
  return (
    <span className="q-usedup timed">
      <strong className="q-usedup-zero">0%</strong>
      {' '}
      <span className="q-usedup-time">{`↻${usedLeftShort(left, phone, t)}`}</span>
    </span>
  )
}

function usedUpText(resetsAt: string | null, now: number, t: ReturnType<typeof useT>): string {
  const left = msUntil(resetsAt, now)
  if (left === null || left <= 0) return '0%'
  return `0% ↻${usedLeftText(left, t)}`
}

function StripRow({ spec, now }: { spec: StripRowSpec; now: number }) {
  const t = useT()
  const lv = stripLevel(spec.pct)
  const usedUp = spec.text === undefined && spec.pct !== null && (spec.pct === 0 || spec.blocked)
  const scale = !usedUp && spec.text === undefined && spec.pct !== null ? windowScale(spec.name, spec.resetsAt, now) : null
  const soonMin = !usedUp && spec.text === undefined && spec.pct !== null ? fiveHourSoonMinutes(spec.name, spec.resetsAt, now) : null
  const shownLabel = soonMin !== null ? `${soonMin}m` : scale?.unit && (spec.name === '7d' || spec.name === '週') ? scale.unit : spec.label
  const longUsedUp = usedUp ? usedUpText(spec.resetsAt, now, t) : null
  const rowTitle = longUsedUp ? (spec.title ? `${longUsedUp} · ${spec.title}` : longUsedUp) : spec.title
  return (
    <span className={`q-row ${lv}`} title={rowTitle}>
      <span className={`q-win${soonMin !== null ? ' soon' : ''}`}>
        {shownLabel}
        {spec.staleAt ? <StaleWindowMark at={spec.staleAt} name={spec.name} now={now} /> : null}
      </span>
      {spec.text !== undefined ? (
        <span className="q-usedup"><span>{spec.text}</span></span>
      ) : usedUp ? (
        <UsedUp resetsAt={spec.resetsAt} now={now} />
      ) : spec.pct === null ? (
        <>
          <u className="q-track" />
          <strong className="q-num">—</strong>
        </>
      ) : (
        <>
          <span className="q-bar">
            <u className="q-track">
              <em style={{ width: `${leftFill(scaledFillPct(spec.pct, scale?.factor ?? 1))}%` }} />
            </u>
            <TimeMark at={scale?.mark ?? null} />
          </span>
          <strong className="q-num">
            {leftText(spec.pct)}
            <small>%</small>
          </strong>
        </>
      )}
    </span>
  )
}

type WindowBar = { name: WindowName; pct: number | null; resetsAt: string | null; low: boolean; critical: boolean; staleAt: string | null; tag?: PoolTag; pool?: ClaudeGptPool | null; halves?: WindowBar[] }

function windowBar(name: WindowName, pct: number | null, w: QuotaWindow | null | undefined, updatedAt: string | undefined): WindowBar {
  return {
    name,
    pct,
    resetsAt: w?.resets_at ?? null,
    low: w?.low ?? false,
    critical: w?.critical ?? false,
    staleAt: carriedOverAt(w, updatedAt),
  }
}

function poolBar(name: WindowName, pool: ClaudeGptPool, updatedAt: string | undefined): WindowBar {
  const w = pool.window
  const staleAt = [pool.five?.window, pool.week?.window]
    .map((x) => carriedOverAt(x, updatedAt))
    .filter((x): x is string => x !== null)
    .sort()[0] ?? null
  return {
    name,
    pct: pool.pct,
    resetsAt: w?.resets_at ?? null,
    low: w?.low ?? false,
    critical: w?.critical ?? false,
    staleAt,
    tag: pool.tag ?? undefined,
    pool,
  }
}

function geminiPool(kind: BotKind, q: KindQuota | null): ClaudeGptPool | null {
  if (kind !== 'agy') return null
  if (remaining(q?.five_hour) === null || remaining(q?.seven_day) === null) return null
  return claudeGptPool(q?.five_hour, q?.seven_day)
}

function windowText(name: WindowName, t: ReturnType<typeof useT>): string {
  if (name === '週') return t('週')
  if (name === 'Ar') return t('Ar')
  return name
}

function weekLabel(kind: BotKind): '7d' | '週' {
  return kind === 'grok' ? '週' : '7d'
}

function Gauge({
  entry,
  host,
  focused,
  open,
  onOpen,
  compact = false,
}: {
  entry: QuotaEntry
  host: string
  focused: boolean
  open: boolean
  onOpen: () => void
  compact?: boolean
}) {
  const t = useT()
  const phone = useMediaQuery(PHONE_QUERY)
  const q = useEntryQuota(entry)
  const now = useMinuteNow()
  const claudeExpiry = useClaudeExpiry(entry, host, now)
  const loggedOut = useLoggedOut(entry, host) || entryLoginExpired(q, claudeExpiry)
  const loggedIn = useLoggedIn(entry, host)
  const five = remaining(q?.five_hour)
  const seven = remaining(q?.seven_day)
  const fable = remaining(q?.fable)
  const argon = entry.kind === 'agy' ? remaining(q?.argon_weekly) : null
  const pool = entry.kind === 'agy' ? claudeGptPool(q?.claude_gpt_five_hour, q?.claude_gpt_weekly) : null
  const pairPool = geminiPool(entry.kind, q)
  const noReading = five === null && seven === null && fable === null && argon === null && pool === null
  const reason = useNoReadingReason(entry, host)
  const agyQuotaError = useStore((s) => agyOwnQuotaError(entry, toolsOfHost(s, host)))
  const placeholderKey = gaugePlaceholderKey({ missing: reason === 'missing', loggedOut, loggedIn, unsupported: reason === 'unsupported', quotaError: agyQuotaError })
  const placeholder = placeholderKey === '未安裝' ? t('未安裝')
    : placeholderKey === '未登入' ? t('未登入')
    : placeholderKey === '不支援' ? t('不支援')
    : placeholderKey === '需驗證' ? t('需驗證')
    : placeholderKey === '查詢失敗' ? t('查詢失敗')
    : placeholderKey === '尚無用量資料' ? t('尚無用量資料')
    : t('查詢中…')
  const placeholderTitle = agyQuotaError ? agyQuotaErrorText(agyQuotaError) : undefined
  const exhaustedMap = useExhaustedQuota()
  const cPoolExhausted = entry.kind === 'agy' && isQuotaExhausted(exhaustedMap, quotaPoolKey(quotaEntryKey(host, entry.kind, entry.identity), 'c'))
  const staleAccount = Boolean(q?.stale) || (q ? readingOverPeriod(entry.kind, q.updated_at, now) : false)
  let windows: WindowBar[] = []
  if (!noReading) {
    if (pairPool) {
      windows.push({
        ...poolBar('G', pairPool, q?.updated_at),
        halves: [windowBar('5h', five, q?.five_hour, q?.updated_at), windowBar('7d', seven, q?.seven_day, q?.updated_at)],
      })
    } else {
      if (five !== null) {
        windows.push(windowBar('5h', five, q?.five_hour, q?.updated_at))
      }
      if (seven !== null) {
        windows.push(windowBar(weekLabel(entry.kind), seven, q?.seven_day, q?.updated_at))
      }
    }
    if (fable !== null) {
      windows.push(windowBar('F', fable, q?.fable, q?.updated_at))
    }
    if (argon !== null) {
      windows.push(windowBar('Ar', argon, q?.argon_weekly, q?.updated_at))
    }
    if (pool && !cPoolExhausted) {
      windows.push(poolBar('C', pool, q?.updated_at))
    }
  }
  const poolWinPart = (name: string, pw: PoolWindow | null, hz: ReturnType<typeof hitZeroWindow> = null) => {
    if (!pw) return null
    const effReset = hz ? hz.until ?? pw.window.resets_at : pw.window.resets_at
    const left = msUntil(effReset, now)
    if (left !== null && left > 0 && pw.pct > 0 && !hz) {
      const soonMin = fiveHourSoonMinutes(name, pw.window.resets_at, now)
      if (soonMin !== null) return soonDesc(soonMin, t)
      const sc = windowScale(name, pw.window.resets_at, now)
      if (sc.unit) return scaleDesc(name, pw.pct, left, sc.unit, t)
    }
    const shownPct = hz ? 0 : pw.pct
    return left !== null
      ? t('{win} {pct}%（還有 {back} 重置）', { win: name, pct: leftText(shownPct), back: fmtLeft(left) })
      : `${name} ${leftText(shownPct)}%`
  }
  const poolCardTitle = (pl: ClaudeGptPool, pb: { five: string[]; week: string[] }) =>
    [poolWinPart('5h', pl.five, hitZeroWindow(q, pb.five, now)), poolWinPart('7d', pl.week, hitZeroWindow(q, pb.week, now))].filter((x): x is string => x !== null).join(' · ')
  const uncapped = noFiveHourCap(entry.kind, q)
  const rowTitleFor = (w: WindowBar, blocked: boolean): string | undefined => {
    const left = msUntil(w.resetsAt, now)
    const active = w.pct !== null && w.pct > 0 && !blocked
    const soonMin = active ? fiveHourSoonMinutes(w.name, w.resetsAt, now) : null
    const sc = active ? windowScale(w.name, w.resetsAt, now) : null
    const timePart =
      left !== null
        ? soonMin !== null
          ? soonDesc(soonMin, t)
          : sc?.unit && w.pct !== null
            ? scaleDesc(windowText(w.name, t), w.pct, left, sc.unit, t)
            : t('{name} 還有 {back} 重置', { name: windowText(w.name, t), back: fmtLeft(left) })
        : null
    if (w.name === 'Ar') {
      return timePart
        ? `${t('Gemini 4 Argon 獨立週額度，不扣 Gemini 額度，沒有 5 小時限制')} (${timePart})`
        : t('Gemini 4 Argon 獨立週額度，不扣 Gemini 額度，沒有 5 小時限制')
    }
    return timePart ?? undefined
  }
  const hitUntil = hitUntilFuture(q, now)
  const specFor = (w: WindowBar, buckets: string[]): StripRowSpec => {
    const blocked = limitHitFor(q, buckets)
    return {
      label: windowText(w.name, t),
      pct: w.pct,
      resetsAt: blocked ? hitUntil : w.resetsAt,
      blocked,
      staleAt: w.staleAt,
      name: w.name,
      title: rowTitleFor(w, blocked),
    }
  }
  const primaryRows: StripRowSpec[] = []
  let claudePool: ClaudeGptPool | null = null
  for (const w of windows) {
    if (w.pool && w.name === 'G' && w.halves) {
      primaryRows.push(specFor(w.halves[0] as WindowBar, WIN_BUCKETS.five), specFor(w.halves[1] as WindowBar, WIN_BUCKETS.week))
    } else if (w.pool && w.name === 'C') {
      claudePool = w.pool
    } else {
      primaryRows.push(specFor(w, bucketsForWin(w.name)))
    }
  }
  if (uncapped) {
    primaryRows.unshift({ label: '5h', pct: null, resetsAt: null, blocked: false, staleAt: null, name: '5h', text: t('無上限'), title: t('這個方案沒有 5 小時上限，只看週額度') })
  }
  const primaryCols: StripRowSpec[][] = []
  for (let i = 0; i < primaryRows.length; i += 3) primaryCols.push(primaryRows.slice(i, i + 3))
  const claudeSpecs: StripRowSpec[] = []
  if (claudePool) {
    const pb = poolBuckets('C')
    const mk = (pw: PoolWindow | null, label: string, buckets: string[]): StripRowSpec | null => {
      if (!pw) return null
      const blocked = limitHitFor(q, buckets)
      return {
        label,
        pct: pw.pct,
        resetsAt: blocked ? hitUntil : pw.window.resets_at,
        blocked,
        staleAt: carriedOverAt(pw.window, q?.updated_at),
        name: label,
        title: poolWinPart(label, pw, hitZeroWindow(q, buckets, now)) ?? undefined,
      }
    }
    const f5 = mk(claudePool.five, '5h', pb.five)
    if (f5) claudeSpecs.push(f5)
    const k7 = mk(claudePool.week, '7d', pb.week)
    if (k7) claudeSpecs.push(k7)
  }
  const claudeUsedUp = claudeSpecs.length > 0 && claudeSpecs.every((r) => (r.pct !== null && r.pct === 0) || r.blocked)
  const claudeLaterReset = claudeSpecs.some((r) => r.blocked && !r.resetsAt) ? null : claudeSpecs.reduce<string | null>((best, r) => (r.resetsAt && (!best || r.resetsAt > best) ? r.resetsAt : best), null)
  const title = `${hostLabel(host, t)} · ${label(entry, q, loggedOut, entryLoginExpired(q, claudeExpiry), now, t)}`
  const level = worst(q)
  const exhausted = isQuotaExhausted(exhaustedMap, quotaEntryKey(host, entry.kind, entry.identity))
  const withOff = exhausted ? `${title}${t('（已用盡）')}` : title
  const blocked = q?.limit_hit ?? null
  const poolSep = t('；')
  const poolParts: string[] = []
  if (pairPool) poolParts.push(t('{label}：{detail}', { label: 'G', detail: poolCardTitle(pairPool, poolBuckets('G')) }))
  if (claudePool) poolParts.push(t('{label}：{detail}', { label: 'C', detail: poolCardTitle(claudePool, poolBuckets('C')) }))
  const poolAccessible = poolParts.length ? poolSep + poolParts.join(poolSep) : ''
  const timeLeft = primaryRows
    .filter((r) => !(pairPool && (r.name === '5h' || r.name === '7d')) && timeMark(r.name, r.resetsAt, now) !== null)
    .map((r) => {
      const left = msUntil(r.resetsAt, now) ?? 0
      const active = r.pct !== null && r.pct > 0 && !r.blocked
      const soonMin = active ? fiveHourSoonMinutes(r.name, r.resetsAt, now) : null
      const sc = active ? windowScale(r.name, r.resetsAt, now) : null
      const name = windowText(r.name as WindowName, t)
      return poolSep + (soonMin !== null ? soonDesc(soonMin, t) : sc?.unit && r.pct !== null ? scaleDesc(name, r.pct, left, sc.unit, t) : t('{name} 還有 {back} 重置', { name, back: fmtLeft(left) }))
    })
    .join('')
  const accessibleTitle = `${focused ? t('目前選取的 {title}', { title: withOff }) : withOff}${timeLeft}${poolAccessible}`

  const resetHint = entry.kind === 'codex' ? <CodexResetHint now={now} /> : null
  const ownCountdown = (() => {
    const allRows = [...primaryRows, ...claudeSpecs]
    const usedUpRows = allRows.filter((r) => (r.pct !== null && r.pct === 0) || r.blocked)
    const hasFuture = (r: StripRowSpec) => Boolean(r.resetsAt && (msUntil(r.resetsAt, now) ?? 0) > 0)
    let pickRow: StripRowSpec | null = null
    let usedUpPick = false
    if (usedUpRows.length) {
      if (!usedUpRows.some((r) => r.blocked && !r.resetsAt)) {
        const fut = usedUpRows.filter(hasFuture)
        if (fut.length) {
          pickRow = fut.reduce((best, r) => (!best || r.resetsAt! > best.resetsAt! ? r : best), null as StripRowSpec | null)
          usedUpPick = true
        }
      }
    } else {
      const fut = allRows.filter(hasFuture)
      if (fut.length) pickRow = fut.reduce((best, r) => (!best || r.resetsAt! < best.resetsAt! ? r : best), null as StripRowSpec | null)
    }
    if (!pickRow?.resetsAt) return null
    const left = msUntil(pickRow.resetsAt, now) ?? 0
    const label = windowText(pickRow.name as WindowName, t)
    return {
      text: usedLeftShort(left, phone, t),
      label,
      usedUp: usedUpPick,
      full: usedUpPick ? `${label} ${usedUpText(pickRow.resetsAt, now, t)}` : `${label} ↻${usedLeftText(left, t)}`,
    }
  })()
  const resetInfo = useCodexReset((s) => s.info)
  const showMiniBadge = Boolean(resetInfo?.upcoming && now - Date.parse(resetInfo.checked_at) <= 70 * 60_000)
  const miniResetHint = entry.kind === 'codex' && showMiniBadge ? <CodexResetHint now={now} short /> : null
  if (exhausted) {
    const wk = weeklyRemainingOf(q)
    const miniTitleBase = wk !== null
      ? t('{name} 已用盡 · 每週剩餘 {pct}% · 7d 額度增加後自動展開', { name: title, pct: leftText(wk) })
      : t('{name} 已用盡 · 7d 額度增加後自動展開', { name: title })
    const miniTitle = ownCountdown ? `${miniTitleBase} · ${ownCountdown.full}` : miniTitleBase
    return (
      <span className={`quota-hp exhausted-mini ${entry.kind}`} title={miniTitle} data-focused={focused || undefined}>
        <button type="button" className="quota-mini-open" aria-expanded={open} aria-label={miniTitle} onClick={onOpen}>
          <span className="quota-head">
            <span className="quota-kind">
              <span aria-hidden="true" className="quota-kind-icon">
                <KindIcon kind={entry.kind} />
              </span>
            </span>
            <span className="quota-identity" aria-hidden="true">
              {quotaIdentityLabel(entry.kind, entry.identity, compact)}
            </span>
          </span>
        </button>
        {ownCountdown || miniResetHint ? (
          <span className="q-mini-rows">
            {ownCountdown ? (
              <>
                <span className="q-win">{ownCountdown.label}</span>
                <span className="q-usedup timed">
                  {ownCountdown.usedUp ? <><strong className="q-usedup-zero">0%</strong>{' '}</> : null}
                  <span className="q-usedup-time">{`↻${ownCountdown.text}`}</span>
                </span>
              </>
            ) : null}
            {miniResetHint ? <span className="q-mini-badge">{miniResetHint}</span> : null}
          </span>
        ) : null}
      </span>
    )
  }
  return (
    <span
      className={`quota-hp ${entry.kind} ${level}${focused ? ' focused' : ''}${q?.stale ? ' stale' : ''}${noReading ? ' no-reading' : ''}`}
      title={blocked ? `${accessibleTitle}\n\n${blockedLine(blocked, t)}` : accessibleTitle}
      aria-current={focused ? 'true' : undefined}
      onClick={(e) => {
        if ((e.target as HTMLElement).closest('input, button, a')) return
        onOpen()
      }}
    >
      <span className="quota-head">
        <span className="quota-kind">
          {entry.kind === 'codex' ? <CreditBadge credits={q?.reset_credits} now={now} /> : null}
          <span aria-hidden="true" className="quota-kind-icon">
            <KindIcon kind={entry.kind} />
          </span>
          {claudeExpiry ? (
            <span
              className={`quota-expiry-badge ${claudeExpiry.stage}`}
              title={
                claudeExpiry.stage === 'expired'
                  ? t('Claude 登入已過期')
                  : t('Claude 登入將於 {time} 到期', { time: formatExpiryTime(claudeExpiry.expiresAtMs) })
              }
              aria-label={claudeExpiry.stage === 'expired' ? t('登入已過期') : t('登入即將到期')}
            >
              !
            </span>
          ) : null}
        </span>
        <span className="q-namewrap">
          <span className={`quota-identity${loggedOut ? ' logged-out' : ''}`} aria-hidden="true">
            {quotaIdentityLabel(entry.kind, entry.identity, compact)}
          </span>
          {staleAccount ? <i className="q-stale-dot" title={staleSuffix(q, now, t, entry.kind)} aria-hidden="true" /> : null}
        </span>
        {entry.kind === 'claude' && fable !== null ? <TurboFableMark host={host} entryKey={entry.fullKey} /> : null}
      </span>
      <span className="q-cell-stack">
        <button
          type="button"
          className="quota-bars-open"
          aria-expanded={open}
          aria-haspopup="dialog"
          aria-label={accessibleTitle}
          onClick={onOpen}
        >
          {noReading ? (
            <span className="quota-placeholder" title={placeholderTitle}>{placeholder}</span>
          ) : (
            <span className="q-cell-body">
              {primaryCols.map((col, ci) => (
                <span className="q-rows" key={ci}>
                  {col.map((spec, ri) => (
                    <StripRow key={`${ci}-${ri}`} spec={spec} now={now} />
                  ))}
                </span>
              ))}
              {claudePool ? (
                claudeUsedUp ? (
                  <span className="q-claude-out" title={usedUpText(claudeLaterReset, now, t)}>
                    <span className="q-claude-head">
                      <span>Claude</span>
                    </span>
                    <span className="q-claude-out-time">
                      <UsedUp resetsAt={claudeLaterReset} now={now} />
                    </span>
                  </span>
                ) : (
                  <span className="q-claude">
                    <span className="quota-head q-subhead">
                      <span className="quota-identity" aria-hidden="true">Claude</span>
                    </span>
                    <span className="q-rows">
                      {claudeSpecs.map((spec) => (
                        <StripRow key={spec.label} spec={spec} now={now} />
                      ))}
                    </span>
                  </span>
                )
              ) : null}
            </span>
          )}
        </button>
        {resetHint}
      </span>
    </span>
  )
}

function ExhaustedToggle({ on, label: name, onToggle, cPool = false }: { on: boolean; label: string; onToggle: () => void; cPool?: boolean }) {
  const t = useT()
  return (
    <label className="quota-disable">
      <input
        type="checkbox"
        aria-label={
          on
            ? t('解除 {name} 的已用盡', { name })
            : cPool
              ? t('標記 {name} 已用盡（C 池從額度列隱藏，7d 增加後自動重新顯示）', { name })
              : t('標記 {name} 已用盡（7d 增加後自動展開）', { name })
        }
        checked={on}
        onChange={onToggle}
      />
      <span className="quota-disable-note">
        {on ? (cPool ? t('C 已用盡') : t('已用盡')) : cPool ? t('標記 C 已用盡') : t('標記已用盡')}
      </span>
    </label>
  )
}

const INSTALL_COMMANDS: Partial<Record<BotKind, string>> = {
  claude: 'curl -fsSL https://claude.ai/install.sh | bash',
  codex: 'npm i -g @openai/codex（沒有 npm 時 brew install codex）',
  grok: 'curl -fsSL https://x.ai/cli/install.sh | bash',
  muse: 'curl -fsSL https://dev.meta.ai/install.sh | bash',
}

function InstallKindButton({ host, kind }: { host: string; kind: BotKind }) {
  const t = useT()
  const connected = useStore((s) => (host === 'local' ? s.connected : s.hosts.find((h) => h.name === host)?.connected === true))
  const busy = useStore((s) => Boolean(s.busy[`install:${host}:${kind}`]))
  const [confirm, setConfirm] = useState(false)
  const label = t('安裝 {kind}', { kind: KIND_LABEL[kind] })
  return (
    <>
      <button
        type="button"
        className="mini-btn"
        disabled={!connected || busy}
        title={connected ? label : t('{host} 未連線，無法安裝', { host: hostLabel(host, t) })}
        onClick={() => setConfirm(true)}
      >
        {busy ? t('安裝中…') : label}
      </button>
      <ConfirmDialog
        open={confirm}
        title={t('在 {host} 安裝 {kind}？', { host: hostLabel(host, t), kind: KIND_LABEL[kind] })}
        body={t.x('將在 {host} 執行官方安裝指令：{command}。裝好會自動重新偵測，接著就能直接在網頁登入，不用開終端打字。', {
          host: hostLabel(host, t),
          command: <code>{INSTALL_COMMANDS[kind]}</code>,
        })}
        confirmLabel={label}
        onCancel={() => setConfirm(false)}
        onConfirm={() => {
          setConfirm(false)
          void installKindOnHost(host, kind, { openShell: false })
        }}
      />
    </>
  )
}

function SkipKindButton({ host, kind }: { host: string; kind: BotKind }) {
  const t = useT()
  const setKindDisabled = useStore((s) => s.setKindDisabled)
  const bots = useStore((s) => s.bots)
  const projects = useStore((s) => s.projects)
  const [confirm, setConfirm] = useState(false)
  const affected = kindBots(bots, projects, host, kind).length
  const label = t('這台不檢查 {kind}', { kind: KIND_LABEL[kind] })
  return (
    <>
      <button type="button" className="mini-btn" onClick={() => setConfirm(true)}>
        {label}
      </button>
      <ConfirmDialog
        open={confirm}
        title={label}
        body={t.x('停用後 {host} 的 {kind} 不會再被挑中、派工或啟動。目前 {host} 有 {n} 顆 {kind} Bot：已經在跑的不受影響，之後重新啟動才會停住。', {
          host: hostLabel(host, t),
          kind: <code>{kind}</code>,
          n: affected,
        })}
        confirmLabel={label}
        danger
        onCancel={() => setConfirm(false)}
        onConfirm={() => {
          setConfirm(false)
          void setKindDisabled(host, kind, true)
        }}
      />
    </>
  )
}

function PopLogin({ entry, host }: { entry: QuotaEntry; host: string }) {
  const t = useT()
  return entry.kind === 'codex' || entry.kind === 'muse' ? (
    <DeviceShellLogin kind={entry.kind} host={host} identity={entry.identity} />
  ) : (
    <QuotaLoginSlash kind={entry.kind} host={host} hostLabel={hostLabel(host, t)} identity={entry.identity} />
  )
}

function DeviceShellLogin({ kind, host, identity }: { kind: 'codex' | 'muse'; host: string; identity: string | null }) {
  const t = useT()
  const command = useStore((s) => cliLoginCommand(kind, identityEnv(s, host, kind, identity)))
  if (shouldUseIdentityLogin(identity)) {
    return <IdentityCliLogin kind={kind} host={host} hostLabel={hostLabel(host, t)} identity={identity} />
  }
  const guide = kind === 'muse' ? t.tr(MUSE_LOGIN_GUIDE) : t.tr(CODEX_LOGIN_GUIDE)
  return <QuotaLoginShell host={host} hostLabel={hostLabel(host, t)} kind={kind} command={command} guide={guide} />
}

function blockedLine(hit: QuotaLimitHit, t: ReturnType<typeof useT>): string {
  const when = limitHitWhen(hit.until)
  const back = when
    ? t('{when} 才會恢復', { when })
    : t('恢復時間 CLI 沒寫，要等它下一回合跑得動')
  return t('⛔ CLI 說這個帳號現在被擋住：{back}\n{message}', { back, message: limitHitMessage(hit.message) })
}

function PopLimitHit({ hit }: { hit: QuotaLimitHit | null | undefined }) {
  const t = useT()
  useUserTimeZone()
  if (!hit) return null
  const when = limitHitWhen(hit.until)
  return (
    <div className="quota-pop-line limit-hit">
      <span className="quota-win">
        <span className="quota-ico" aria-hidden="true">
          ⛔
        </span>
        {t('被擋')}
      </span>
      <span className="quota-limit-hit" title={limitHitMessage(hit.message)}>
        {when ? t('{when} 恢復', { when }) : t('等下一回合跑得動')}
        <span className="quota-limit-hit-why">{t('CLI 回報額度上限，量表是速率視窗，看不到這件事')}</span>
      </span>
    </div>
  )
}

function CreditBadge({ credits, now }: { credits: QuotaResetCredits | null | undefined; now: number }) {
  const t = useT()
  if (!credits || credits.available <= 0) return null
  const left = nearestCreditLeft(credits, now)
  const title =
    left === null
      ? t('{n} 張重置券可用', { n: credits.available })
      : t('{n} 張重置券可用，最近一張 {in}到期（{time}）', { n: credits.available, in: fmtCreditIn(left), time: fmtCreditDate(new Date(now + left).toISOString()) })
  return (
    <span className={`quota-credit-badge${creditUrgent(left) ? ' urgent' : ''}`} title={title} aria-label={title}>
      <svg className="quota-credit-icon" viewBox="0 0 12 12" aria-hidden="true" focusable="false">
        <path d="M1 3h10v2a1 1 0 0 0 0 2v2H1V7a1 1 0 0 0 0-2z" fill="none" stroke="currentColor" strokeWidth="1.1" strokeLinejoin="round" />
        <path d="M7.5 3.4v5.2" stroke="currentColor" strokeWidth="0.9" strokeDasharray="1 1" />
      </svg>
      {credits.available}
    </span>
  )
}

function PopResetCredits({ credits, now }: { credits: QuotaResetCredits | null | undefined; now: number }) {
  const t = useT()
  if (!credits || credits.available <= 0) return null
  const left = msUntil(credits.expires_at, now)
  const titleText = credits.title ?? t('額度重置券')
  const tip = left === null
    ? t('{title}・在 codex 裡用 /status → Reset usage', { title: titleText })
    : t('{title}・{left}後過期・在 codex 裡用 /status → Reset usage', { title: titleText, left: fmtLeft(left) })
  const rows = creditRows(credits, now)
  return (
    <>
      <div className="quota-pop-line reset-credits">
        <span className="quota-win">
          <span className="quota-ico" aria-hidden="true">
            ⟳
          </span>
          {t('重置券')}
        </span>
        <span className="quota-reset-credit" title={tip}>
          {t.x('{n} 張可用', {
            n: <strong>{credits.available}</strong>,
          })}
          {rows.length === 0 && credits.title ? <span className="quota-reset-title">{credits.title}</span> : null}
        </span>
      </div>
      {}
      {rows.map((r) => (
        <div key={r.id || r.expiresAt || r.title} className={`quota-pop-line reset-credit-row${creditUrgent(r.left) ? ' urgent' : ''}`}>
          <span className="quota-reset-title">{r.title ?? titleText}</span>
          <span className="quota-credit-when" title={t('到期時刻 {time}', { time: fmtCreditDate(r.expiresAt) })}>
            {r.expiresAt ? fmtCreditDate(r.expiresAt) : '—'}
            {r.left !== null ? <span className="quota-credit-in">{fmtCreditIn(r.left)}</span> : null}
          </span>
        </div>
      ))}
    </>
  )
}

function poolLine(name: string, win: QuotaWindow | null | undefined, t: ReturnType<typeof useT>): string | null {
  const pct = remaining(win)
  if (pct === null || !win) return null
  return win.resets_at
    ? t('{name} 剩餘 {pct}%，{time} 重置', { name, pct: leftText(pct), time: fmtTime(win.resets_at) })
    : t('{name} 剩餘 {pct}%，尚未開始', { name, pct: leftText(pct) })
}

function pairTitle(five: QuotaWindow | null | undefined, seven: QuotaWindow | null | undefined, t: ReturnType<typeof useT>): string {
  const head = t('G＝Gemini 的 5 小時與 7 天額度')
  return [head, poolLine('5h', five, t), poolLine('7d', seven, t)].filter((x): x is string => x !== null).join('\n')
}

function PopPool({
  icon,
  label,
  pool,
  now,
  limitHit,
  title,
  updatedAt,
  parentAgeText,
  exhausted = false,
  dailySamples,
}: {
  icon: string
  label: string
  pool: ClaudeGptPool
  now: number
  limitHit: KindQuota['limit_hit'] | undefined
  title: string
  updatedAt?: string | null
  parentAgeText?: string
  exhausted?: boolean
  dailySamples?: QuotaHistorySample[]
}) {
  const t = useT()
  const qLike = { limit_hit: limitHit } as KindQuota
  const pb = poolBuckets(label)
  if (pool.notStarted) {
    const hzFive = hitZeroWindow(qLike, pb.five, now)
    return (
      <div className={`quota-pop-line quota-pool-line${exhausted ? ' pool-exhausted' : ''}`} title={title}>
        <span className="quota-win">
          <span className="quota-ico" aria-hidden="true">
            {icon}
          </span>
          {label}
        </span>
        <Bar pct={hzFive ? 0 : pool.pct} hit={limitHitFor(qLike, pb.five)} />
        <span className="quota-reset" title={zeroHitTitle(hzFive, null, limitHit?.message, t)}>
          <span className="quota-ico" aria-hidden="true">
            ↻
          </span>
          {t('尚未開始')}
        </span>
      </div>
    )
  }
  const rows: { tag: PoolTag; p: PoolWindow }[] = []
  if (pool.five) rows.push({ tag: '5h', p: pool.five })
  if (pool.week) rows.push({ tag: '7d', p: pool.week })
  return (
    <div className={`quota-pool-group${exhausted ? ' pool-exhausted' : ''}`} title={title}>
      {rows.map(({ tag, p }, i) => {
        const w = p.window
        const ageAt = windowUpdatedAt(w, updatedAt)
        const ageText = ageAt ? staleAge(ageAt, now, t) : ''
        const buckets = tag === '5h' ? pb.five : pb.week
        const hz = hitZeroWindow(qLike, buckets, now)
        const effReset = hz ? hz.until ?? w.resets_at : w.resets_at
        const left = msUntil(effReset, now)
        const notStarted = w.used_pct === 0 && !w.resets_at && !hz?.until
        const hit = limitHitFor(qLike, buckets)
        const note = hz ? null : blockedNote(limitHit, buckets, false, hitUntilFuture(qLike, now), now)
        const scale = p.pct === 0 || hit ? null : windowScale(tag, w.resets_at, now, false)
        const shownTag = scaledWindowName(tag, scale?.unit ?? null)
        const scaleTitle = scale?.unit && left !== null && left > 0 ? scaleDesc(tag, p.pct, left, scale.unit, t) : undefined
        const rowSamples = tag === '7d' ? dailySamples : undefined
        const dailySummary = rowSamples?.length
          ? formatDailySummary(computeDailyMarks({ samples: rowSamples, currentLeftPct: hz || hit ? 0 : p.pct, resetsAt: effReset, now, factor: scale?.factor ?? 1 }).gaps)
          : ''
        const rowTitle = [scaleTitle, dailySummary].filter(Boolean).join(' · ') || undefined
        return (
          <div key={tag} className="quota-pop-line quota-pool-win" title={rowTitle} aria-label={rowTitle}>
            <span className="quota-win">
              <span className="quota-ico" aria-hidden="true">
                {i === 0 ? icon : ''}
              </span>
              <span className={i === 0 ? 'quota-pool-lead' : 'quota-pool-lead ghost'} aria-hidden={i > 0 || undefined}>
                {label}
              </span>
              <span className="quota-pool-tag">{shownTag}</span>
            </span>
            <Bar
              pct={hz ? 0 : p.pct}
              hit={hit}
              mark={scale?.mark ?? null}
              factor={scale?.factor ?? 1}
              dailySamples={rowSamples}
              resetsAt={effReset}
              now={now}
            />
            <span className="quota-reset" title={zeroHitTitle(hz, effReset, limitHit?.message, t)}>
              <span className="quota-ico" aria-hidden="true">
                ↻
              </span>
              {notStarted ? t('尚未開始') : left === null ? '—' : fmtLeftLong(left)}
            </span>
            {ageText && ageText !== parentAgeText ? <span className="quota-window-age">{t('{age}前更新', { age: ageText })}</span> : null}
            {note ? <span className="quota-blocked-note">{note}</span> : null}
          </div>
        )
      })}
    </div>
  )
}

function PopWindow({
  icon,
  name,
  win,
  w,
  now,
  limitHit,
  updatedAt,
  parentAgeText,
  extra,
  dailySamples,
  worth,
  fc,
}: {
  fc?: PoolInput
  icon: string
  name: string
  extra?: ReactNode
  win: WindowName
  w: QuotaWindow | null | undefined
  now: number
  limitHit: KindQuota['limit_hit'] | undefined
  updatedAt?: string | null
  parentAgeText?: string
  dailySamples?: QuotaHistorySample[]
  worth?: QuotaBarWorth | null
}) {
  const qLike = { limit_hit: limitHit } as KindQuota
  const t = useT()
  const pct = remaining(w)
  if (pct === null) return null
  const ageAt = windowUpdatedAt(w, updatedAt)
  const ageText = ageAt ? staleAge(ageAt, now, t) : ''
  const buckets = bucketsForWin(win)
  const hz = hitZeroWindow(qLike, buckets, now)
  const effReset = hz ? hz.until ?? w?.resets_at : w?.resets_at
  const left = msUntil(effReset, now)
  const hit = limitHitFor(qLike, buckets)
  const note = hz ? null : blockedNote(limitHit, buckets, win === '7d' || win === '週', hitUntilFuture(qLike, now), now)
  const scale = pct === 0 || hit ? null : windowScale(win, w?.resets_at, now, false)
  const shownName = scaledWindowName(name, scale?.unit ?? null)
  const scaleTitle = scale?.unit && left !== null && left > 0 ? scaleDesc(name, pct, left, scale.unit, t) : undefined
  const dailySummary = dailySamples?.length
    ? formatDailySummary(computeDailyMarks({ samples: dailySamples, currentLeftPct: hz || hit ? 0 : pct, resetsAt: effReset, now, factor: scale?.factor ?? 1 }).gaps)
    : ''
  const rowTitle = [scaleTitle, dailySummary].filter(Boolean).join(' · ') || undefined
  return (
    <div className="quota-pop-line" title={rowTitle} aria-label={rowTitle}>
      <span className="quota-win">
        <span className="quota-ico" aria-hidden="true">
          {icon}
        </span>
        {shownName}
        {extra}
      </span>
      <Bar
        pct={hz ? 0 : pct}
        hit={hit}
        mark={scale?.mark ?? null}
        factor={scale?.factor ?? 1}
        dailySamples={dailySamples}
        resetsAt={effReset}
        now={now}
        forecast={w?.forecast}
      />
      {}
      <span className="quota-reset" title={zeroHitTitle(hz, effReset, limitHit?.message, t)}>
        <span className="quota-ico" aria-hidden="true">
          ↻
        </span>
        {left === null ? '—' : fmtLeftLong(left)}
      </span>
      <QuotaWorthText worth={worth} />
      {fc ? <ForecastSlot {...fc} win={win === '5h' ? 'five_hour' : win === 'F' ? 'fable' : 'seven_day'} /> : null}
      {ageText && ageText !== parentAgeText ? <span className="quota-window-age">{t('{age}前更新', { age: ageText })}</span> : null}
      {note ? <span className="quota-blocked-note">{note}</span> : null}
    </div>
  )
}

function PopRow({ entry, host, onMove, moveLeftDisabled, moveRightDisabled, pinned }: { entry: QuotaEntry; host: string; onMove: (dir: 1 | -1) => void; moveLeftDisabled: boolean; moveRightDisabled: boolean; pinned: boolean }) {
  const t = useT()
  const q = useEntryQuota(entry)
  const now = useMinuteNow()
  const known = useStore((s) => {
    if (entry.identity && quotaKey(host, `${entry.kind}:${entry.identity}`) in s.quota) return true
    return entry.fullKey in s.quota
  })
  const supported = QUERYABLE.includes(entry.kind)
  const loggedOut = useLoggedOut(entry, host)
  const claudeExpiry = useClaudeExpiry(entry, host, now)
  const loginExpired = entryLoginExpired(q, claudeExpiry)
  const staleNote = loginExpired ? '' : staleSuffix(q, now, t, entry.kind)
  const reason = useNoReadingReason(entry, host)
  const windowsLocal = useStore((s) => host === LOCAL_HOST && s.platform === 'windows')
  const agyMissing = useAgyMissing(host) && entry.kind === 'agy' && !entry.identity && !windowsLocal
  const agyQuotaError = useStore((s) => agyOwnQuotaError(entry, toolsOfHost(s, host)))
  const five = remaining(q?.five_hour)
  const seven = remaining(q?.seven_day)
  const fable = remaining(q?.fable)
  const pool = entry.kind === 'agy' ? claudeGptPool(q?.claude_gpt_five_hour, q?.claude_gpt_weekly) : null
  const pairPool = geminiPool(entry.kind, q)
  const poolInput = (id: 'main' | 'fable'): PoolInput => {
    const fp = q?.forecast?.[id]
    const win = fp?.window
    return {
      pool: fp,
      w: win === 'five_hour' ? q?.five_hour : win === 'fable' ? q?.fable : q?.seven_day,
      name: win === 'five_hour' ? '5h' : win === 'fable' ? 'Fable' : '7d',
    }
  }
  const exhaustedMap = useExhaustedQuota()
  const key = quotaEntryKey(host, entry.kind, entry.identity)
  const exhausted = isQuotaExhausted(exhaustedMap, key)
  const toggle = () => setQuotaExhausted(key, !exhausted, exhausted ? null : weeklyRemainingOf(q))
  const cKey = quotaPoolKey(key, 'c')
  const cExhausted = entry.kind === 'agy' && isQuotaExhausted(exhaustedMap, cKey)
  const cToggle = () => setQuotaExhausted(cKey, !cExhausted, cExhausted ? null : claudePoolWeeklyRemainingOf(q))
  const rowAgeText = q?.updated_at ? staleAge(q.updated_at, now, t) : ''
  const hasReadings =
    supported &&
    !agyMissing &&
    known &&
    (five !== null || seven !== null || fable !== null || (entry.kind === 'agy' && (remaining(q?.argon_weekly) !== null || pool !== null)))
  const dailyHistory = useQuotaDailyHistory(host, entry.kind, entry.identity, entry.fullKey, hasReadings)
  const hitZeroDrawn =
    entry.kind === 'agy'
      ? (pairPool
          ? poolHitZeroDrawn(q, pairPool, 'G', now)
          : windowHitZeroDrawn(q, q?.five_hour, '5h', now) || windowHitZeroDrawn(q, q?.seven_day, '7d', now)) ||
        poolHitZeroDrawn(q, pool, 'C', now)
      : (!noFiveHourCap(entry.kind, q) && windowHitZeroDrawn(q, q?.five_hour, '5h', now)) ||
        windowHitZeroDrawn(q, q?.seven_day, '7d', now) ||
        windowHitZeroDrawn(q, q?.fable, 'F', now)

  return (
    <div className={`quota-pop-row${exhausted ? ' exhausted' : ''}${pinned ? ' pinned' : ''}`}>
      <div className={`quota-pop-head${entry.kind === 'agy' && pool ? ' two-switch' : ''}`}>
        <span className={`quota-kind ${entry.kind}`} aria-hidden="true">
          <KindIcon kind={entry.kind} />
        </span>
        <span className="quota-name">{entryLabel(entry)}</span>
        {limitAccountLevel(q) ? <LimitMark text={t('受限')} /> : null}
        {supported ? <RiskDot level={worst(q)} /> : null}
        {q?.plan ? <span className="quota-plan">{q.plan}</span> : null}
        <span className="quota-move">
          <button type="button" className="mini-btn quota-move-btn" disabled={moveLeftDisabled} aria-label={t('左移 {name}', { name: entryLabel(entry) })} onClick={() => onMove(-1)}>
            ←
          </button>
          <button type="button" className="mini-btn quota-move-btn" disabled={moveRightDisabled} aria-label={t('右移 {name}', { name: entryLabel(entry) })} onClick={() => onMove(1)}>
            →
          </button>
        </span>
        {entry.kind === 'agy' && pool ? <span className="quota-head-break" aria-hidden="true" /> : null}
        <ExhaustedToggle on={exhausted} label={entryLabel(entry)} onToggle={toggle} />
        {entry.kind === 'agy' && pool ? <ExhaustedToggle on={cExhausted} label="C" onToggle={cToggle} cPool /> : null}
      </div>
      {staleNote ? <p className="quota-stale-note">{t('{note}，新的探測回來後會更新', { note: staleNote })}</p> : null}
      {!supported ? (
        <p className="quota-pop-note">{t('CLI 不支援額度查詢')}</p>
      ) : agyMissing ? (
        <>
          <p className="quota-pop-note warn">{t('{host} 尚未安裝 agy，要自動安裝嗎？', { host: hostLabel(host, t) })}</p>
          <QuotaLoginSlash kind="agy" host={host} hostLabel={hostLabel(host, t)} identity={null} />
        </>
      ) : !known || (five === null && seven === null && fable === null && (entry.kind !== 'agy' || (remaining(q?.argon_weekly) === null && pool === null))) ? (
        <>
          <p className={`quota-pop-note${reason !== 'missing' && (loggedOut || loginExpired || (agyQuotaError && reason === null)) ? ' warn' : ''}`}>
            {reason === 'missing'
              ? t('{host} 沒有安裝 {kind}。', { host: hostLabel(host, t), kind: KIND_LABEL[entry.kind] })
              : reason === 'unsupported' && !loggedOut
                ? t('Windows 上還不能查 {kind} 的額度。', { kind: KIND_LABEL[entry.kind] })
                : loginExpired
                ? t('{host} 上這個帳號登入過期，需重新登入。', { host: hostLabel(host, t) })
                : loggedOut
              ? t('{host} 上這個帳號未登入。', { host: hostLabel(host, t) })
              : agyQuotaError
                ? t('已登入，但額度暫時拿不到：{error}（{time} 起；會自動重試）', {
                    error: agyQuotaErrorText(agyQuotaError),
                    time: fmtTime(agyQuotaError.at),
                  })
                : entry.kind === 'agy' || weeklyOnlyKind(entry.kind)
                  ? t('背景查詢中')
                  : t('尚未取得（啟動一個 {kind} bot 後回報）', { kind: KIND_LABEL[entry.kind] })}
          </p>
          {reason === 'missing' ? (
            <span className="quota-pop-actions">
              {entry.kind !== 'agy' ? <InstallKindButton host={host} kind={entry.kind} /> : null}
              <SkipKindButton host={host} kind={entry.kind} />
            </span>
          ) : null}
          {(loggedOut || loginExpired) && reason !== 'missing' ? <PopLogin entry={entry} host={host} /> : null}
        </>
      ) : (
        entry.kind === 'agy' ? (
          <>
            {pairPool ? (
              <PopPool
                icon="⏱"
                label="G"
                pool={pairPool}
                now={now}
                limitHit={q?.limit_hit}
                updatedAt={q?.updated_at}
                parentAgeText={rowAgeText}
                title={pairTitle(q?.five_hour, q?.seven_day, t)}
                dailySamples={dailyHistory.sevenDay}
              />
            ) : (
              <>
                <PopWindow icon="⏱" name="5h" win="5h" w={q?.five_hour} now={now} limitHit={q?.limit_hit} updatedAt={q?.updated_at} parentAgeText={rowAgeText} />
                <PopWindow icon="📅" name="7d" win="7d" w={q?.seven_day} now={now} limitHit={q?.limit_hit} updatedAt={q?.updated_at} parentAgeText={rowAgeText} dailySamples={dailyHistory.sevenDay} />
              </>
            )}
            {q?.argon_weekly ? (
              <>
                <PopWindow icon="✦" name="Ar" win="Ar" w={q.argon_weekly} now={now} limitHit={q?.limit_hit} updatedAt={q?.updated_at} parentAgeText={rowAgeText} />
                <p className="quota-pop-note">{t('Gemini 4 Argon 獨立週額度，不扣 Gemini 額度，沒有 5 小時限制')}</p>
              </>
            ) : null}
            {pool ? (
              <PopPool
                icon="◆"
                label="C"
                pool={pool}
                now={now}
                limitHit={q?.limit_hit}
                updatedAt={q?.updated_at}
                parentAgeText={rowAgeText}
                exhausted={cExhausted}
                dailySamples={dailyHistory.claudeGptWeekly}
                title={[
                  t('C＝Claude 與 GPT 模型的獨立額度池，不扣 Gemini 額度'),
                  poolLine(t('Claude·GPT 5 小時'), q?.claude_gpt_five_hour, t),
                  poolLine(t('Claude·GPT 每週'), q?.claude_gpt_weekly, t),
                ].filter((x): x is string => x !== null).join('\n')}
              />
            ) : null}
            <PopLimitHit hit={hitZeroDrawn ? null : q?.limit_hit} />
          </>
        ) : (
        <>
          {noFiveHourCap(entry.kind, q) ? (
            <div className="quota-pop-line">
              <span className="quota-win">
                <span className="quota-ico" aria-hidden="true">
                  ⏱
                </span>
                5h
              </span>
              <span className="quota-no-cap">{t('無上限')}</span>
              <span className="quota-reset">{t('這個方案沒有 5 小時上限，只看週額度')}</span>
            </div>
          ) : (
            <PopWindow icon="⏱" name="5h" fc={poolInput('main')} worth={quotaBarWorth(entry.kind, q?.plan, 'five_hour', entry.identity)} win="5h" w={q?.five_hour} now={now} limitHit={q?.limit_hit} updatedAt={q?.updated_at} parentAgeText={rowAgeText} />
          )}
          <PopWindow icon="📅" name={weekLabel(entry.kind)} fc={poolInput('main')} worth={quotaBarWorth(entry.kind, q?.plan, 'seven_day', entry.identity)} win="7d" w={q?.seven_day} now={now} limitHit={q?.limit_hit} updatedAt={q?.updated_at} parentAgeText={rowAgeText} dailySamples={dailyHistory.sevenDay} />
          <PoolForecastLine {...poolInput('main')} />
          <PopWindow icon="✦" name="Fable" fc={poolInput('fable')} worth={quotaBarWorth(entry.kind, q?.plan, 'fable', entry.identity)} win="F" w={q?.fable} now={now} limitHit={q?.limit_hit} updatedAt={q?.updated_at} parentAgeText={rowAgeText} dailySamples={dailyHistory.fable} extra={<TurboFableMark host={host} entryKey={entry.fullKey} />} />
          <PoolForecastLine {...poolInput('fable')} />
          <PopLimitHit hit={hitZeroDrawn ? null : q?.limit_hit} />
          <PopResetCredits credits={q?.reset_credits} now={now} />
        </>
        )
      )}
      {hasReadings && rowAgeText ? <QuotaRowFoot quota={q} pools={pool !== null} ageText={t('{age}前更新', { age: rowAgeText })} /> : null}
      {}
      {loggedOut && !loginExpired && supported && !agyMissing && known && (five !== null || seven !== null || fable !== null) ? (
        <>
          <p className="quota-pop-note warn">{t('{host} 上這個帳號未登入，上面是登出前的舊讀數。', { host: hostLabel(host, t) })}</p>
          <PopLogin entry={entry} host={host} />
        </>
      ) : null}
      {loginExpired && supported && !agyMissing && known && (five !== null || seven !== null || fable !== null) ? (
        <>
          <p className="quota-pop-note warn">{t('{host} 上這個帳號登入過期，需重新登入，上面是過期前的舊讀數。', { host: hostLabel(host, t) })}</p>
          <PopLogin entry={entry} host={host} />
        </>
      ) : null}
      {entry.kind === 'codex' ? <CodexResetHint now={now} detail /> : null}
      {entry.kind === 'claude' && !loggedOut && !loginExpired ? <ClaudeExpiryPopNote host={host} identity={entry.identity ?? 'cc0'} now={now} /> : null}
    </div>
  )
}

function ClaudeExpiryPopNote({ host, identity, now }: { host: string; identity: string; now: number }) {
  const t = useT()
  const expiryMap = useStore((s) =>
    host === LOCAL_HOST ? s.localClaudeLoginExpiresAt : (s.hosts.find((h) => h.name === host)?.claude_login_expires_at ?? EMPTY_EXPIRY),
  )
  const loginIdentity = useStore((s) => s.loginIdentity)
  const st = claudeExpiryState(expiryMap[identity], now)
  if (!st) return null
  return (
    <>
      <p className={`quota-pop-note ${st.stage === 'expired' ? 'error' : 'warn'}`}>
        {st.stage === 'expired'
          ? t('{host} 上這個帳號的 Claude 登入已過期。', { host: hostLabel(host, t) })
          : t('{host} 上這個帳號的 Claude 登入將於 {time} 到期。', {
              host: hostLabel(host, t),
              time: formatExpiryTime(st.expiresAtMs),
            })}
      </p>
      <button type="button" className="quota-login-btn" onClick={() => void loginIdentity(host, identity)}>
        {t('重新登入')}
      </button>
    </>
  )
}
export function QuotaStrip({
  focusKind,
  focusIdentity,
  host = LOCAL_HOST,
}: {
  focusKind?: BotKind | null
  focusIdentity?: string | null
  host?: string
}) {
  const t = useT()
  const quota = useStore((s) => s.quota)
  const configured = useStore((s) => s.identities)
  const idStatus = useStore((s) => identityStatusOfHost(s, host))
  const identities = useMemo(() => identitiesOfHost(configured, idStatus, host ?? 'local'), [configured, idStatus, host])
  const [open, setOpen] = useState(false)
  const [only, setOnly] = useState<string | null>(null)
  const [pinned, setPinned] = useState<string | null>(null)
  const claudeBalanceVisible = useClaudeBalanceVisible()
  const museSettings = useMuseApiSettings()
  const museBalanceVisible = museChipVisible(museSettings, 'chip')
  const museRowVisible = museChipVisible(museSettings, 'row')
  const openaiBalanceVisible = useOpenAiBalanceVisible()
  const geminiBalanceVisible = useGeminiBalanceVisible()
  const phone = useMediaQuery(PHONE_QUERY)
  const landscapePhone = useMediaQuery(PHONE_LANDSCAPE_QUERY)
  const compactPhone = phone || landscapePhone
  const [popTop, setPopTop] = useState<number | null>(null)
  const measure = () => {
    const r = wrap.current?.getBoundingClientRect()
    setPopTop(phone && r ? Math.round(r.bottom + 6) : null)
  }
  const wrap = useRef<HTMLDivElement>(null)
  const shellPane = useStore((s) => s.shellView?.paneId ?? null)
  const [seenShellPane, setSeenShellPane] = useState(shellPane)
  if (seenShellPane !== shellPane) {
    setSeenShellPane(shellPane)
    if (shellPane && open && phone) setOpen(false)
  }

  useDismiss(open, wrap, () => setOpen(false))


  const disabledIdentities = useStore((s) => s.disabledIdentities)
  const disabledKinds = useStore((s) => s.disabledKinds)
  const quotaOrder = useQuotaOrder()
  const exhaustedMap = useExhaustedQuota()
  const ordered = useMemo(() => {
    const live = quotaClaimantsOf(configured, idStatus, disabledIdentities, host)
    const base = collectEntries(quota, live, host).filter(
      (e) => !disabledIdentities.includes(identityPrefKey(host, e.kind, e.identity || DEFAULT_ACCOUNT)),
    ).filter((e) => !disabledKinds.includes(kindPrefKey(host, e.kind)))
    return applyQuotaOrder(base, quotaOrder, (e) => quotaEntryKey(host, e.kind, e.identity))
  }, [quota, configured, idStatus, host, disabledIdentities, disabledKinds, quotaOrder])

  const [fadeL, setFadeL] = useState(false)
  const [fadeR, setFadeR] = useState(false)
  const updFade = (el: HTMLElement) => {
    setFadeL(el.scrollLeft > 1)
    setFadeR(el.scrollLeft < el.scrollWidth - el.clientWidth - 1)
  }
  useEffect(() => {
    const el = wrap.current?.querySelector<HTMLElement>('.quota-open')
    if (el) updFade(el)
    const onResize = () => {
      const e2 = wrap.current?.querySelector<HTMLElement>('.quota-open')
      if (e2) updFade(e2)
    }
    window.addEventListener('resize', onResize)
    return () => window.removeEventListener('resize', onResize)
  }, [ordered, phone])
  const desktopExhausted = compactPhone ? null : exhaustedMap
  useEffect(() => {
    const run = () => {
      const openEl = wrap.current?.querySelector<HTMLElement>('.quota-open')
      const cell = wrap.current?.querySelector<HTMLElement>(compactPhone ? '.quota-hp.focused' : '.quota-hp:is(.focused, [data-focused])')
      if (!openEl || !cell) return
      const cr = cell.getBoundingClientRect()
      const orr = openEl.getBoundingClientRect()
      const edge = compactPhone ? 0 : STRIP_FADE_PX
      const tooWide = !compactPhone && cr.width > orr.width - 2 * edge
      if (tooWide || cr.left < orr.left + edge) openEl.scrollLeft -= orr.left + edge - cr.left
      else if (cr.right > orr.right - edge) openEl.scrollLeft += cr.right - orr.right + edge
      updFade(openEl)
    }
    run()
    window.addEventListener('resize', run)
    const strip = wrap.current?.querySelector<HTMLElement>('.quota-open')
    if (compactPhone || !strip) return () => window.removeEventListener('resize', run)
    let follow = true
    const release = () => {
      follow = false
    }
    strip.addEventListener('wheel', release, { passive: true })
    strip.addEventListener('touchmove', release, { passive: true })
    strip.addEventListener('focusin', release)
    const size = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(() => {
      updFade(strip)
      if (follow) run()
    })
    size?.observe(strip)
    const watchChildren = () => {
      for (const child of strip.children) size?.observe(child)
    }
    watchChildren()
    const children = typeof MutationObserver === 'undefined' ? null : new MutationObserver(() => {
      watchChildren()
      updFade(strip)
      if (follow) run()
    })
    children?.observe(strip, { childList: true })
    return () => {
      window.removeEventListener('resize', run)
      strip.removeEventListener('wheel', release)
      strip.removeEventListener('touchmove', release)
      strip.removeEventListener('focusin', release)
      size?.disconnect()
      children?.disconnect()
    }
  }, [focusKind, focusIdentity, ordered.length, compactPhone, desktopExhausted])

  useEffect(() => {
    for (const e of ordered) {
      const key = quotaEntryKey(host, e.kind, e.identity)
      if (key in exhaustedMap) {
        const baseline = exhaustedMap[key] ?? null
        const weekly = weeklyRemainingOf(quota[e.fullKey])
        if (baseline === null && weekly !== null) setQuotaExhausted(key, true, weekly)
        else if (weeklyIncreased(baseline, weekly)) setQuotaExhausted(key, false, null)
      }
      if (e.kind === 'agy') {
        const cKey = quotaPoolKey(key, 'c')
        if (cKey in exhaustedMap) {
          const cBaseline = exhaustedMap[cKey] ?? null
          const cWeekly = claudePoolWeeklyRemainingOf(quota[e.fullKey])
          if (cBaseline === null && cWeekly !== null) setQuotaExhausted(cKey, true, cWeekly)
          else if (weeklyIncreased(cBaseline, cWeekly)) setQuotaExhausted(cKey, false, null)
        }
      }
    }
  }, [ordered, exhaustedMap, quota, host])

  const pinKey = open ? pinned : null
  const isPinned = (e: QuotaEntry) => pinKey !== null && quotaEntryKey(host, e.kind, e.identity) === pinKey
  const popEntries = pinKey ? [...ordered.filter(isPinned), ...ordered.filter((e) => !isPinned(e))] : ordered

  if (ordered.length === 0 && !claudeBalanceVisible && !openaiBalanceVisible && !geminiBalanceVisible && !museBalanceVisible) return null

  const freshest = popEntries
    .map((e) => quota[e.fullKey]?.updated_at ?? null)
    .filter((x): x is string => Boolean(x))
    .sort()
    .pop()

  const shownActive = ordered.filter((e) => !isQuotaExhausted(exhaustedMap, quotaEntryKey(host, e.kind, e.identity)))
  const shownExhausted = ordered.filter((e) => isQuotaExhausted(exhaustedMap, quotaEntryKey(host, e.kind, e.identity)))
  const shown = [...shownActive, ...shownExhausted]
  const renderGauge = (entry: QuotaEntry) => {
    let focused = false
    if (focusKind && entry.kind === focusKind) {
      if (entry.kind !== 'claude') {
        const target = quotaBaseKey(quota, host, entry.kind, focusIdentity?.trim() || null, identities)
        focused = shown.some((e) => e.kind === entry.kind && e.key === target) ? entry.key === target : !entry.identity
      } else {
        const focusId =
          focusIdentity && focusIdentity.trim()
            ? focusIdentity.trim()
            : claudeIdentities(identities).some((i) => i.name === 'cc0')
              ? 'cc0'
              : null
        focused = entry.identity ? entry.identity === (focusId ?? DEFAULT_IDENTITY) : !focusId || quotaBaseKey(quota, host, 'claude', focusId, identities) === 'claude'
      }
    }
    const onOpen = () => {
      const k = entryReactKey(entry)
      if (open && (!phone || only === k)) {
        setOpen(false)
        setOnly(null)
      } else {
        setOnly(phone ? k : null)
        setPinned(quotaEntryKey(host, entry.kind, entry.identity))
        measure()
        setOpen(true)
      }
    }
    return (
      <Fragment key={entryReactKey(entry)}>
        <Gauge entry={entry} host={host} focused={focused} open={open} onOpen={onOpen} compact={compactPhone} />
      </Fragment>
    )
  }
  return (
    <div className="quota-strip" ref={wrap} aria-label={quotaTitle(host, t)}>
      {}
      <div
        className="quota-open"
        data-desktop={!compactPhone || undefined}
        data-fade-left={fadeL || undefined}
        data-fade-right={fadeR || undefined}
        onScroll={(e) => updFade(e.currentTarget)}
        onWheel={(e) => {
          const el = e.currentTarget
          if (el.scrollWidth > el.clientWidth + 1 && e.deltaX === 0 && e.deltaY !== 0) {
            el.scrollLeft += e.deltaY
          }
        }}
      >
        {}
        {phone ? null : <UpdateQuotaChip />}
        {}
        {shown.map(renderGauge)}
      </div>
      <ApiBalanceGroup />
      {open ? (
        <div className="quota-pop" role="dialog" aria-label={t('所有{title}', { title: quotaTitle(host, t) })} style={popTop !== null ? { top: popTop } : undefined}>
          <div className="quota-pop-title">{quotaTitle(host, t)}</div>
          {(only ? popEntries.filter((e) => entryReactKey(e) === only) : popEntries).filter((e) => !forecastMock || quota[e.fullKey]?.forecast).map((entry) => {
            const idx = ordered.indexOf(entry)
            return (
              <PopRow
                key={entryReactKey(entry)}
                entry={entry}
                host={host}
                pinned={isPinned(entry)}
                moveLeftDisabled={idx <= 0}
                moveRightDisabled={idx < 0 || idx >= ordered.length - 1}
                onMove={(dir) => setQuotaOrder(movedQuotaOrder(ordered, quotaOrder, (e) => quotaEntryKey(host, e.kind, e.identity), quotaEntryKey(host, entry.kind, entry.identity), dir))}
              />
            )
          })}
          {only && popEntries.length > 1 ? (
            <button type="button" className="mini-btn quota-pop-all" onClick={() => setOnly(null)}>
              {t('看全部（{count}）', { count: popEntries.length })}
            </button>
          ) : null}
          {}
          {claudeBalanceVisible || openaiBalanceVisible || geminiBalanceVisible || museRowVisible ? (
            <div className="quota-pop-api" data-k="quota-pop-api">
              <div className="quota-pop-api-title">{t('API 餘額')}</div>
              <BalanceQuotaChip variant="row" />
              <OpenAiBalanceChip variant="row" />
              <GeminiBalanceChip variant="row" />
              <MuseClaudeChip variant="row" settings={museSettings} />
            </div>
          ) : null}
          {freshest ? <p className="quota-pop-foot">{t('更新於 {time} · ↻ 是距離重置還有多久', { time: fmtTime(freshest) })}</p> : null}
        </div>
      ) : null}
    </div>
  )
}
