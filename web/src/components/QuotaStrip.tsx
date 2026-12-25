import { useDismiss } from '../lib/useDismiss'
import { AGY_DEFAULT_IDENTITY, quotaIdentityLabel } from '../lib/defaultIdentity'
import { fmtDateTime } from '../lib/userTime'
import { CodexResetHint } from './CodexResetHint'
import { leftPct } from '../lib/quotaLeft'
import { claudeGptPool, type ClaudeGptPool, type PoolTag, type PoolWindow } from '../lib/claudeGptPool'
import { QUOTA_FIT_START, nextQuotaFit, withFreshNeed } from '../lib/quotaLayout'
import type { QuotaFitState } from '../lib/quotaLayout'
import { measureQuotaAvail, measureQuotaRow } from '../lib/quotaMeasure'
import { Fragment, useEffect, useLayoutEffect, useMemo, useRef, useState, type CSSProperties, type ReactNode } from 'react'
import type { BotKind, Identity, KindQuota, QuotaLimitHit, QuotaMap, QuotaResetCredits, QuotaWindow } from '../api/types'
import { BOT_KINDS, LOCAL_HOST, quotaKey } from '../api/types'
import { identityPrefKey, kindPrefKey } from '../api'
import { identitiesOfHost, identityStatusOfHost, quotaClaimantsOf, toolsOfHost, useStore } from '../store/store'
import { useT } from '../lib/i18n'
import { TurboFableMark } from './TurboMarks'
import { PHONE_QUERY, useMediaQuery } from '../hooks/useMediaQuery'
import './mobileQuota.css'
import { claudePoolWeeklyRemainingOf, isQuotaExhausted, quotaEntryKey, quotaPoolKey, setQuotaExhausted, useExhaustedQuota, weeklyIncreased, weeklyRemainingOf } from '../store/quotaExhausted'
import { applyQuotaOrder, movedQuotaOrder, setQuotaOrder, useQuotaOrder } from '../lib/quotaOrder'
import { quotaBaseKey, weeklyOnlyKind } from '../store/quotaLookup'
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
import { RULE_5H, RULE_WEEKLY, fmtLeft, fmtLeftLong, msUntil, resetBadge } from '../lib/quotaReset'
import { scaledFillPct, scaledWindowName, WEEK_MS, weekScaleLabel, windowScale, type QuotaScaleUnit } from '../lib/quotaScale'
import { CODEX_LOGIN_GUIDE, MUSE_LOGIN_GUIDE, cliLoginCommand, identityEnv, shouldUseIdentityLogin } from '../lib/quotaLogin'
import './quotaLimitHit.css'
import { carriedOverAt, readingOverPeriod, windowUpdatedAt } from '../lib/quotaWindowAge'
import { noFiveHourCap, projectNoFiveHour } from '../lib/quotaNoFiveHour'
import { limitHitMessage, limitHitWhen } from '../lib/limitHitWhen'
import './quotaStrip.css'
import { useUserTimeZone } from '../lib/userTime'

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

function fmtPct(pct: number, hit = false): string {
  return pct === 0 && !hit ? '<1' : String(pct)
}

const WIN_BUCKETS = {
  five: ['five_hour', 'gemini'],
  week: ['seven_day', 'gemini_weekly', 'opus', 'sonnet'],
  fable: ['fable'],
  argon: [] as string[],
  cgFive: ['claude_gpt'],
  cgWeek: ['claude_gpt_weekly'],
}

const KNOWN_LIMIT_BUCKETS = new Set([...WIN_BUCKETS.five, ...WIN_BUCKETS.week, ...WIN_BUCKETS.fable, ...WIN_BUCKETS.cgFive, ...WIN_BUCKETS.cgWeek])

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

function limitBlockedFor(q: KindQuota | null | undefined, buckets: string[]): boolean {
  const b = q?.limit_hit?.bucket
  return Boolean(b && buckets.includes(b))
}

function limitAccountLevel(q: KindQuota | null | undefined): boolean {
  const hit = q?.limit_hit
  return Boolean(hit && (!hit.bucket || !KNOWN_LIMIT_BUCKETS.has(hit.bucket)))
}

function bucketWinLabel(bucket: string, t: ReturnType<typeof useT>): string | null {
  if (bucket === 'five_hour' || bucket === 'gemini') return t('5 小時')
  if (bucket === 'seven_day' || bucket === 'gemini_weekly' || bucket === 'opus' || bucket === 'sonnet') return t('7 天')
  if (bucket === 'fable') return 'Fable'
  if (bucket === 'claude_gpt') return t('Claude·GPT 5 小時')
  if (bucket === 'claude_gpt_weekly') return t('Claude·GPT 每週')
  return null
}

function isUsedUp(pct: number, hit: boolean): boolean {
  return pct === 0 && hit
}

function shownPct(pct: number, low: boolean, critical: boolean, hit: boolean, withUnit: boolean, tight = false): string {
  if (isUsedUp(pct, hit)) return withUnit ? '0%' : '0'
  const glyph = critical ? (tight ? '!' : '! ') : low ? (tight ? '↓' : '↓ ') : ''
  return `${glyph}${fmtPct(pct, hit)}${withUnit ? '%' : ''}`
}

function levelOf(w: { low: boolean; critical: boolean } | null | undefined): Level {
  if (!w) return 'ok'
  if (w.critical) return 'crit'
  if (w.low) return 'warn'
  return 'ok'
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

function shortAge(iso: string, now: number): string {
  const at = Date.parse(iso)
  if (Number.isNaN(at)) return ''
  const mins = Math.max(0, Math.floor((now - at) / 60_000))
  if (mins < 1) return '<1m'
  if (mins < 60) return `${mins}m`
  const h = Math.floor(mins / 60)
  const m = mins % 60
  return m ? `${h}h${m}m` : `${h}h`
}

function entryLabel(entry: QuotaEntry): string {
  const identity = entry.identity ?? (entry.kind === 'agy' ? AGY_DEFAULT_IDENTITY : null)
  return identity ? `${KIND_LABEL[entry.kind]} · ${identity}` : KIND_LABEL[entry.kind]
}

function label(entry: QuotaEntry, q: KindQuota | null, loggedOut: boolean, loginExpired: boolean, now: number, t: ReturnType<typeof useT>): string {
  const parts = [entryLabel(entry)]
  const five = remaining(q?.five_hour)
  const seven = remaining(q?.seven_day)
  const fable = remaining(q?.fable)
  const argon = entry.kind === 'agy' ? remaining(q?.argon_weekly) : null
  const cgFive = entry.kind === 'agy' ? remaining(q?.claude_gpt_five_hour) : null
  const cgWeek = entry.kind === 'agy' ? remaining(q?.claude_gpt_weekly) : null
  if (five === null && seven === null && fable === null && argon === null && cgFive === null && cgWeek === null) parts.push(loggedOut ? t('這台主機偵測不到登入，額度尚未取得') : t('額度尚未取得'))
  if (five !== null) parts.push(t('5 小時剩餘 {pct}%', { pct: fmtPct(five, limitHitFor(q, WIN_BUCKETS.five)) }))
  if (seven !== null) {
    parts.push(weeklyOnlyKind(entry.kind) ? t('每週剩餘 {pct}%', { pct: fmtPct(seven, limitHitFor(q, WIN_BUCKETS.week)) }) : t('7 天剩餘 {pct}%', { pct: fmtPct(seven, limitHitFor(q, WIN_BUCKETS.week)) }))
  }
  if (fable !== null) parts.push(t('Fable 每週剩餘 {pct}%', { pct: fmtPct(fable, limitHitFor(q, WIN_BUCKETS.fable)) }))
  if (argon !== null) {
    parts.push(t('Argon 每週剩餘 {pct}%', { pct: fmtPct(argon, limitHitFor(q, WIN_BUCKETS.argon)) }))
    parts.push(t('Gemini 4 Argon 獨立週額度，不扣 Gemini 額度，沒有 5 小時限制'))
  }
  if (cgFive !== null) parts.push(t('Claude·GPT 5 小時剩餘 {pct}%', { pct: fmtPct(cgFive, limitHitFor(q, WIN_BUCKETS.cgFive)) }))
  if (cgWeek !== null) parts.push(t('Claude·GPT 每週剩餘 {pct}%', { pct: fmtPct(cgWeek, limitHitFor(q, WIN_BUCKETS.cgWeek)) }))
  if (q?.limit_hit) {
    if (limitAccountLevel(q)) {
      parts.push(t('受限'))
    } else if (q.limit_hit.bucket) {
      const winLabel = bucketWinLabel(q.limit_hit.bucket, t)
      if (winLabel) parts.push(t('{win}被擋', { win: winLabel }))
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
  } else if ('claude' in quota) {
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

const WINDOW_MS: Record<WindowName, number> = {
  '5h': 5 * 3_600_000,
  '7d': WEEK_MS,
  '週': WEEK_MS,
  F: WEEK_MS,
  Ar: WEEK_MS,
  C: WEEK_MS,
  G: WEEK_MS,
}

function spanKey(w: WindowBar): WindowName {
  return w.pool ? (w.tag ?? '5h') : w.name
}

function resetRule(name: WindowName) {
  return name === '5h' ? RULE_5H : RULE_WEEKLY
}

function soonLabel(name: WindowName, resetsAt: string | null, now: number): string | null {
  if (name !== '5h' || !resetsAt) return null
  const left = new Date(resetsAt).getTime() - now
  if (Number.isNaN(left) || left >= 60 * 60_000) return null
  return left <= 0 ? '0m' : `${Math.max(1, Math.ceil(left / 60_000))}m`
}

function useMinuteNow(): number {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 60_000)
    return () => clearInterval(id)
  }, [])
  return now
}

function StaleWindowMark({ at, name, now }: { at: string; name: WindowName; now: number }) {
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

function Bar({
  pct,
  low,
  critical,
  mark,
  rawMark = mark,
  factor = 1,
  scaleUnit = null,
  markTitle,
  unit,
  hit = false,
  blocked = false,
}: {
  pct: number | null
  low: boolean
  critical: boolean
  mark: number | null
  rawMark?: number | null
  factor?: number
  scaleUnit?: QuotaScaleUnit | null
  markTitle?: string
  hit?: boolean
  blocked?: boolean
  unit?: boolean
}) {
  const t = useT()
  const lv = levelOf({ low, critical })
  const usedUp = pct !== null && isUsedUp(pct, hit)
  const numCls = usedUp ? 'usedup' : lv
  const zoom = pct !== null && pct < 10 && (rawMark === null || rawMark < 10)
  const wrapTitle = scaleUnit && pct !== null
    ? t('剩 {pct}%（條的刻度是 {unit}）', { pct: fmtPct(pct, hit), unit: scaleUnit })
    : undefined
  const bar = zoom ? (
    <span className="quota-bar-wrap zoomed" title={t('剩 {pct}%（條的刻度是 0–10%）', { pct: fmtPct(pct, hit) })}>
      <span className={`quota-bar ${lv}${usedUp ? ' usedup' : ''}`}>
        <span className="quota-bar-fill" style={{ width: `${Math.min(100, pct * 10)}%` }} />
      </span>
    </span>
  ) : (
    <span className="quota-bar-wrap" title={wrapTitle}>
      <span className={`quota-bar ${lv}${pct === null ? ' nodata' : ''}${usedUp ? ' usedup' : ''}`}>
        <span className="quota-bar-fill" style={{ width: pct === null || usedUp ? '0%' : `${scaledFillPct(pct, factor)}%` }} />
      </span>
      {mark !== null ? <span className="quota-bar-mark" style={{ left: `${mark}%` }} title={markTitle} /> : null}
    </span>
  )
  return (
    <span className="quota-bar-row">
      {bar}
      {}
      <span className="quota-bar-num">
        <span className={`quota-bar-pct ${numCls}${pct === null ? ' nodata' : ''}${unit || zoom ? ' has-unit' : ''}`} aria-hidden="true">
          {pct === null ? '—' : shownPct(pct, low, critical, hit, Boolean(unit || zoom))}
        </span>
        <span className="quota-limit-slot">{blocked ? <LimitMark text={t('限')} /> : null}</span>
      </span>
    </span>
  )
}

function poolHalf(p: PoolWindow | null, edge: 'five' | 'week', now: number, t: ReturnType<typeof useT>, hit = false) {
  const scale = p ? windowScale(WINDOW_MS[edge === 'five' ? '5h' : '7d'], p.window.resets_at, now) : null
  const mark = scale?.mark ?? null
  const left = edge === 'week' && p ? msUntil(p.window.resets_at, now) : null
  const usedUp = p !== null && isUsedUp(p.pct, hit)
  return (
    <span
      className={`quota-pool-half ${edge} ${p ? levelOf(p) : 'nodata'}${usedUp ? ' usedup' : ''}${mark !== null ? ' marked' : ''}`}
      style={mark !== null ? ({ '--mark': `${mark}%` } as CSSProperties) : undefined}
      title={left !== null ? t('每週還有 {back} 重置', { back: fmtLeft(left) }) : undefined}
    >
      <span className="quota-pool-fill" style={{ width: `${p && !usedUp ? scaledFillPct(p.pct, scale?.factor ?? 1) : 0}%` }} />
      {mark !== null ? <span className="quota-pool-stem" /> : null}
    </span>
  )
}

function PoolRail({ pool, now, sm = false, hitFive = false, hitWeek = false }: { pool: ClaudeGptPool; now: number; sm?: boolean; hitFive?: boolean; hitWeek?: boolean }) {
  const t = useT()
  return (
    <span className={`quota-pool-rail${sm ? ' sm' : ''}`} aria-hidden="true">
      {poolHalf(pool.five, 'five', now, t, hitFive)}
      {poolHalf(pool.week, 'week', now, t, hitWeek)}
    </span>
  )
}

function PoolNums({ pool, hitFive, hitWeek, blockedFive = false, blockedWeek = false, now }: { pool: ClaudeGptPool; hitFive: boolean; hitWeek: boolean; blockedFive?: boolean; blockedWeek?: boolean; now: number }) {
  const t = useT()
  if (pool.notStarted) return <span className="quota-pool-nums"><span className="quota-pool-num ok">{fmtPct(pool.pct, hitFive)}</span></span>
  const part = (p: PoolWindow | null, hitWin: boolean, blockedWin: boolean) =>
    p ? (
      <span className="quota-pool-numrow">
        <span className={`quota-pool-num ${isUsedUp(p.pct, hitWin) ? 'usedup' : levelOf(p)}`}>
          {shownPct(p.pct, p.low, p.critical, hitWin, false)}
        </span>
        <span className="quota-limit-slot">{blockedWin ? <LimitMark text={t('限')} /> : null}</span>
      </span>
    ) : (
      <span className="quota-pool-num nodata">—</span>
    )
  return (
    <span className="quota-pool-nums stacked">
      {part(pool.five, hitFive, blockedFive)}
      <span className="quota-pool-week">
        {pool.week ? <span className="quota-pool-scale">{weekScaleLabel(pool.week.window.resets_at, now)}</span> : null}
        {part(pool.week, hitWeek, blockedWeek)}
      </span>
    </span>
  )
}

function PoolBar({ pool, now, hitFive, hitWeek, blockedFive = false, blockedWeek = false, sm = false }: { pool: ClaudeGptPool; now: number; hitFive: boolean; hitWeek: boolean; blockedFive?: boolean; blockedWeek?: boolean; sm?: boolean }) {
  return (
    <span className="quota-bar-row quota-pool-bar">
      <PoolRail pool={pool} now={now} sm={sm} hitFive={hitFive} hitWeek={hitWeek} />
      <PoolNums pool={pool} hitFive={hitFive} hitWeek={hitWeek} blockedFive={blockedFive} blockedWeek={blockedWeek} now={now} />
    </span>
  )
}

const SHARED_RESET_MS = 60_000
function resetLineOf(rows: { name: WindowName; back: string; resetsAt: string }[], t: ReturnType<typeof useT>): { text: string; title: string } | null {
  if (rows.length === 0) return null
  const groups: { name: WindowName; back: string; at: number }[] = []
  for (const r of rows) {
    const at = new Date(r.resetsAt).getTime()
    if (!groups.some((g) => Math.abs(g.at - at) <= SHARED_RESET_MS)) groups.push({ name: r.name, back: r.back, at })
  }
  const title = rows.map((r) => t('{name} 還有 {back} 重置', { name: r.name, back: r.back })).join(t('；'))
  if (groups.length === 1) return { text: `└\u00a0${groups[0]!.back}`, title }
  return { text: `└${groups.map((g) => `${g.name}\u00a0${g.back}`).join('·')}`, title }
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

function moreUrgent(w: WindowBar, best: WindowBar): boolean {
  const rank = (x: WindowBar) => (x.critical ? 2 : x.low ? 1 : 0)
  if (rank(w) !== rank(best)) return rank(w) > rank(best)
  return (w.pct ?? 100) < (best.pct ?? 100)
}

function windowText(name: WindowName, t: ReturnType<typeof useT>): string {
  if (name === '週') return t('週')
  if (name === 'Ar') return t('Ar')
  return name
}

function weekLabel(kind: BotKind): '7d' | '週' {
  return kind === 'grok' ? '週' : '7d'
}

function headPctOf(w: WindowBar | undefined, now: number, hit: boolean, t: ReturnType<typeof useT>) {
  if (!w) return null
  const back = resetBadge(w.pct, w.resetsAt, now, resetRule(spanKey(w)))
  if (!back) return null
  const text = w.pct === null ? t('無資料') : `${fmtPct(w.pct, hit)}%`
  return { win: w, text, title: w.pct !== null && (w.pct > 0 || !hit) ? t('剩 {pct}%，還有 {back} 重置', { pct: fmtPct(w.pct, hit), back }) : t('用完了，還有 {back} 重置', { back }) }
}

function Gauge({
  entry,
  host,
  compact,
  focused,
  open,
  onOpen,
}: {
  entry: QuotaEntry
  host: string
  compact: boolean
  focused: boolean
  open: boolean
  onOpen: () => void
}) {
  const t = useT()
  const q = useEntryQuota(entry)
  const now = useMinuteNow()
  const claudeExpiry = useClaudeExpiry(entry, host, now)
  const loggedOut = useLoggedOut(entry, host) || entryLoginExpired(q, claudeExpiry)
  const loggedIn = useLoggedIn(entry, host)
  const five = remaining(q?.five_hour)
  const seven = remaining(q?.seven_day)
  const fable = remaining(q?.fable)
  const topBorder = five !== null
    ? { edge: 'top', label: '5H', window: q?.five_hour, pct: five, fillPct: five, mark: null }
    : entry.kind === 'claude' && fable !== null
      ? { edge: 'top', label: 'F', window: q?.fable, pct: fable, fillPct: fable, mark: null }
      : null
  const sevenScale = windowScale(WINDOW_MS[weekLabel(entry.kind)], q?.seven_day?.resets_at, now)
  const borderWindows = compact ? [
    ...(topBorder ? [topBorder] : []),
    { edge: 'bottom', label: weekLabel(entry.kind).toUpperCase(), window: q?.seven_day, pct: seven, fillPct: seven !== null ? scaledFillPct(seven, sevenScale.factor) : null, mark: sevenScale.mark },
  ].filter((w) => w.pct !== null && Number.isFinite(w.pct)) : []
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
  const ageHint = q && readingOverPeriod(entry.kind, q.updated_at, now) ? shortAge(q.updated_at, now) : ''
  let windows: WindowBar[]
  if (compact && seven !== null) {
    const shown: WindowBar = windowBar(weekLabel(entry.kind), seven, q?.seven_day, q?.updated_at)
    const rivals: WindowBar[] = []
    if (five !== null && (q?.five_hour?.low || q?.five_hour?.critical)) {
      rivals.push(windowBar('5h', five, q?.five_hour, q?.updated_at))
    }
    if (fable !== null && (q?.fable?.low || q?.fable?.critical)) {
      rivals.push(windowBar('F', fable, q?.fable, q?.updated_at))
    }
    if (argon !== null && (q?.argon_weekly?.low || q?.argon_weekly?.critical)) {
      rivals.push(windowBar('Ar', argon, q?.argon_weekly, q?.updated_at))
    }
    if (pool && !cPoolExhausted && !pool.notStarted && (pool.window?.low || pool.window?.critical)) {
      rivals.push(poolBar('C', pool, q?.updated_at))
    }
    windows = [rivals.reduce((best, w) => (moreUrgent(w, best) ? w : best), shown)]
  } else if (compact && seven === null && (five !== null || fable !== null || argon !== null || (pool !== null && !cPoolExhausted))) {
    const cands: WindowBar[] = []
    if (five !== null) cands.push(windowBar('5h', five, q?.five_hour, q?.updated_at))
    if (fable !== null) cands.push(windowBar('F', fable, q?.fable, q?.updated_at))
    if (argon !== null) cands.push(windowBar('Ar', argon, q?.argon_weekly, q?.updated_at))
    if (pool && !cPoolExhausted) cands.push(poolBar('C', pool, q?.updated_at))
    windows = cands.length ? [cands.reduce((best, w) => (moreUrgent(w, best) ? w : best))] : []
  } else if (noReading) {
    windows = []
  } else {
    windows = []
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
  const winRow = (w: WindowBar, countdown: boolean) => {
    const span = WINDOW_MS[spanKey(w)]
    const scale = windowScale(span, w.resetsAt, now)
    const left = msUntil(w.resetsAt, now)
    const soon = countdown ? null : soonLabel(spanKey(w), w.resetsAt, now)
    const displayName = soon ?? (w.name === '7d' && scale.unit ? scale.unit : windowText(w.name, t))
    const rowTitle = w.name === 'Ar'
      ? left !== null
        ? `${t('Gemini 4 Argon 獨立週額度，不扣 Gemini 額度，沒有 5 小時限制')} (${t('{name} 還有 {back} 重置', { name: w.name, back: fmtLeft(left) })})`
        : t('Gemini 4 Argon 獨立週額度，不扣 Gemini 額度，沒有 5 小時限制')
      : soon
        ? t('{name} 還有 {soon} 重置', { name: w.name, soon })
        : undefined
    return (
      <span key={w.name} className={`quota-window${w.pool ? ` quota-pool-card pool-${w.name.toLowerCase()}` : ''}`} title={w.name === 'Ar' ? rowTitle : undefined}>
        <span className={`quota-window-name${soon ? ' soon' : ''}${w.staleAt ? ' carried' : ''}`} title={rowTitle}>
          {displayName}
          {w.staleAt ? <StaleWindowMark at={w.staleAt} name={w.name} now={now} /> : null}
          {w.name === 'F' ? <TurboFableMark host={host} entryKey={entry.fullKey} /> : null}
          {w.pool && w.name === 'G' && entry.kind === 'agy' ? (
            <span className="quota-agy-head">
              <span aria-hidden="true" className="quota-kind-icon">
                <KindIcon kind={entry.kind} />
              </span>
              <span className={`quota-identity${loggedOut ? ' logged-out' : ''}`}>{quotaIdentityLabel(entry.kind, entry.identity)}</span>
            </span>
          ) : null}
          {w.pool && w.name === 'C' && entry.kind === 'agy' ? <PoolExhaustedStripToggle entry={entry} host={host} /> : null}
        </span>
        {w.pool ? (
          <PoolBar
            pool={w.pool}
            now={now}
            hitFive={limitHitFor(q, poolBuckets(w.name).five)}
            hitWeek={limitHitFor(q, poolBuckets(w.name).week)}
            blockedFive={limitBlockedFor(q, poolBuckets(w.name).five)}
            blockedWeek={limitBlockedFor(q, poolBuckets(w.name).week)}
            sm
          />
        ) : (
          <Bar
            pct={w.pct}
            low={w.low}
            critical={w.critical}
            mark={scale.mark}
            rawMark={scale.rawMark}
            factor={scale.factor}
            scaleUnit={scale.unit}
            markTitle={left === null ? undefined : t('{name} 還有 {back} 重置', { name: w.name, back: fmtLeft(left) })}
            unit={countdown}
            hit={limitHitFor(q, bucketsForWin(w.name))}
            blocked={limitBlockedFor(q, bucketsForWin(w.name))}
          />
        )}
      </span>
    )
  }
  const countdownRows = windows.flatMap((owner) =>
    (owner.halves ?? [owner]).flatMap((w) => {
      const back = resetBadge(w.pct, w.resetsAt, now, resetRule(spanKey(w)))
      return back && w.resetsAt ? [{ name: w.name, back, resetsAt: w.resetsAt, win: w, owner }] : []
    }),
  )
  const agyPoolCards = compact && entry.kind === 'agy' && !windows.some((w) => w.name === 'Ar')
    ? [
        pairPool ? { label: 'G', pool: pairPool } : null,
        pool && !cPoolExhausted ? { label: 'C', pool } : null,
      ].filter((c): c is { label: string; pool: ClaudeGptPool } => c !== null)
    : []
  const poolWinPart = (name: string, p: PoolWindow | null, hitWin: boolean) => {
    if (!p) return null
    const left = msUntil(p.window.resets_at, now)
    return left !== null
      ? t('{win} {pct}%（還有 {back} 重置）', { win: name, pct: fmtPct(p.pct, hitWin), back: fmtLeft(left) })
      : `${name} ${fmtPct(p.pct, hitWin)}%`
  }
  const poolCardTitle = (pl: ClaudeGptPool, label: string) =>
    [poolWinPart('5h', pl.five, limitHitFor(q, poolBuckets(label).five)), poolWinPart('7d', pl.week, limitHitFor(q, poolBuckets(label).week))].filter((s): s is string => s !== null).join(' · ')
  const headPct = compact && agyPoolCards.length === 0 ? headPctOf(windows[0], now, windows[0] ? limitHitFor(q, bucketsForWin(windows[0].name)) : false, t) : null
  const resetLine = compact ? null : resetLineOf(countdownRows, t)
  const resetLineLevel = countdownRows.some((r) => r.win.critical) ? 'crit' : countdownRows.some((r) => r.win.low) ? 'warn' : ''
  const uncapped = !compact && noFiveHourCap(entry.kind, q)
  const title = `${hostLabel(host, t)} · ${label(entry, q, loggedOut, entryLoginExpired(q, claudeExpiry), now, t)}`
  const level = worst(q)
  const exhausted = isQuotaExhausted(exhaustedMap, quotaEntryKey(host, entry.kind, entry.identity))
  const withOff = exhausted ? `${title}${t('（已用盡，縮成小符號貼在最右邊）')}` : title
  const blocked = q?.limit_hit ?? null
  const poolSep = t('；')
  const poolAccessible = agyPoolCards.length
    ? poolSep + agyPoolCards.map((c) => t('{label}：{detail}', { label: c.label, detail: poolCardTitle(c.pool, c.label) })).join(poolSep)
    : ''
  const accessibleTitle = `${
    focused
      ? `${t('目前選取的 {title}', { title: withOff })}${borderWindows.map((w) => t('；{edge}邊框：{label} 剩餘 {pct}%', { edge: w.edge === 'top' ? t('上') : t('下'), label: w.label, pct: fmtPct(w.pct!, limitHitFor(q, w.edge === 'top' ? WIN_BUCKETS.five : WIN_BUCKETS.week)) })).join('')}`
      : withOff
  }${poolAccessible}`

  if (exhausted) {
    const wk = weeklyRemainingOf(q)
    const miniTitle = wk !== null
      ? t('{name} 已用盡 · 每週剩餘 {pct}% · 7d 額度增加後自動展開', { name: title, pct: fmtPct(wk, limitHitFor(q, WIN_BUCKETS.week)) })
      : t('{name} 已用盡 · 7d 額度增加後自動展開', { name: title })
    return (
      <span className={`quota-hp exhausted-mini ${entry.kind}`} title={miniTitle}>
        <button type="button" className="quota-mini-open" aria-expanded={open} aria-label={miniTitle} onClick={onOpen}>
          <span aria-hidden="true" className="quota-kind-icon">
            <KindIcon kind={entry.kind} />
          </span>
        </button>
      </span>
    )
  }
  return (
    <span
      className={`quota-hp ${entry.kind}${entry.kind === 'agy' && (windows.some((w) => w.name === 'G' && w.pool) || agyPoolCards.some((c) => c.label === 'G')) ? ' agy-g-head' : ''} ${level}${focused ? ' focused' : ''}${borderWindows.length ? ' quota-framed' : ''}${blocked ? ' quota-blocked' : ''}${q?.stale ? ' stale' : ''}`}
      title={blocked ? `${accessibleTitle}\n\n${blockedLine(blocked, t)}` : accessibleTitle}
      aria-current={focused ? 'true' : undefined}
      onClick={(e) => {
        if ((e.target as HTMLElement).closest('input, button, a')) return
        onOpen()
      }}
    >
      {borderWindows.map((w) => (
        <span
          key={w.edge}
          className={`quota-border-meter ${w.edge}${w.window?.critical ? ' critical' : w.window?.low ? ' warn' : ''}`}
          role="progressbar"
          aria-label={t('{label} 剩餘額度（{edge}邊框）', { label: w.label, edge: w.edge === 'top' ? t('上') : t('下') })}
          aria-valuemin={0}
          aria-valuemax={100}
          aria-valuenow={Math.min(100, Math.max(0, w.pct!))}
        >
          <span className="quota-border-fill" style={{ width: `${Math.min(100, Math.max(0, w.fillPct!))}%` }} />
          {}
          {w.edge === 'bottom' && w.mark !== null ? <span className="quota-border-mark" style={{ left: `${w.mark}%` }} /> : null}
        </span>
      ))}
      <span className="quota-head">
        <span className="quota-kind">
          {entry.kind === 'codex' ? <CreditBadge credits={q?.reset_credits} now={now} /> : null}
          <span aria-hidden="true" className="quota-kind-icon">
            <KindIcon kind={entry.kind} />
          </span>
          {ageHint ? (
            <sup className="quota-age-hint" title={staleSuffix(q, now, t, entry.kind)}>
              {ageHint}
            </sup>
          ) : null}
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
        {compact && !entry.identity && entry.kind !== 'agy' ? null : (
          <span className={`quota-identity${loggedOut ? ' logged-out' : ''}`} aria-hidden="true">
            {quotaIdentityLabel(entry.kind, entry.identity)}
          </span>
        )}
        {limitAccountLevel(q) ? <LimitMark text={t('受限')} /> : null}
        {q?.stale ? (
          <sup className="quota-window-stale" title={staleSuffix(q, now, t, entry.kind)}>
            {t('舊')}
          </sup>
        ) : null}
        {headPct ? (
          <span className={`quota-compact-pct quota-head-pct ${levelOf(headPct.win)}`} title={headPct.title}>
            {headPct.text}
          </span>
        ) : null}
        {entry.kind === 'codex' ? <CodexResetHint now={now} compact={compact} /> : null}
        {}
        <StripExhaustedToggle entry={entry} host={host} />
      </span>
      <button
        type="button"
        className="quota-bars-open"
        aria-expanded={open}
        aria-haspopup="dialog"
        aria-label={accessibleTitle}
        onClick={onOpen}
      >
      {compact ? (
        <span className="quota-compact">
          {noReading ? (
            <span className="quota-compact-win nodata">
              <span className="quota-compact-pct quota-placeholder" title={placeholderTitle}>{placeholder}</span>
            </span>
          ) : null}
          {agyPoolCards.length ? (
            <span className="quota-mobile-pools">
              {agyPoolCards.map(({ label: poolLabel, pool: pl }) => {
                const weekP = pl.week
                const fiveP = pl.five
                const bigP = weekP ?? fiveP
                const bigLevel = levelOf(bigP)
                const pb = poolBuckets(poolLabel)
                const hitFive = limitHitFor(q, pb.five)
                const hitWeek = limitHitFor(q, pb.week)
                const blockedFive = limitBlockedFor(q, pb.five)
                const blockedWeek = limitBlockedFor(q, pb.week)
                const bigHit = weekP ? hitWeek : hitFive
                const bigBlocked = weekP ? blockedWeek : blockedFive
                const bigUsedUp = bigP !== null && isUsedUp(bigP.pct, bigHit)
                const fiveUsedUp = fiveP !== null && isUsedUp(fiveP.pct, hitFive)
                const showFive = weekP !== null && fiveP !== null && (fiveP.low || fiveP.critical)
                const barScale = bigP ? windowScale(WINDOW_MS[weekP ? '7d' : '5h'], bigP.window.resets_at, now) : null
                const barMark = barScale?.mark ?? null
                const barLeft = bigP ? msUntil(bigP.window.resets_at, now) : null
                return (
                  <span key={poolLabel} className={`quota-mobile-pool pool-${poolLabel.toLowerCase()}`} title={poolCardTitle(pl, poolLabel) || undefined}>
                    <span className="quota-mobile-pool-head">
                      <span className="quota-mobile-pool-name">{poolLabel}</span>
                      {weekP ? (
                        <span
                          className="quota-pool-scale quota-pool-week-scale"
                          role="img"
                          title={t('週窗（7d）的時間刻度：{scale}', { scale: weekScaleLabel(weekP.window.resets_at, now) })}
                          aria-label={t('週窗（7d）的時間刻度：{scale}', { scale: weekScaleLabel(weekP.window.resets_at, now) })}
                        >
                          {weekScaleLabel(weekP.window.resets_at, now)}
                        </span>
                      ) : fiveP ? (
                        <span
                          className="quota-pool-scale quota-pool-week-scale"
                          role="img"
                          title={t('5 小時剩餘 {pct}%', { pct: fmtPct(fiveP.pct, hitFive) })}
                          aria-label={t('5 小時剩餘 {pct}%', { pct: fmtPct(fiveP.pct, hitFive) })}
                        >
                          5h
                        </span>
                      ) : null}
                      {poolLabel === 'G' ? (
                        <span className="quota-agy-head">
                          <span aria-hidden="true" className="quota-kind-icon">
                            <KindIcon kind={entry.kind} />
                          </span>
                          <span className={`quota-identity${loggedOut ? ' logged-out' : ''}`}>{quotaIdentityLabel(entry.kind, entry.identity)}</span>
                          {limitAccountLevel(q) ? <LimitMark text={t('受限')} /> : null}
                        </span>
                      ) : null}
                    </span>
                    <span className="quota-mobile-pool-pctrow">
                      <span className={`quota-mobile-pool-pct mono${bigP ? ` ${bigUsedUp ? 'usedup' : bigLevel}` : ''}`}>
                        {bigP ? shownPct(bigP.pct, bigP.low, bigP.critical, bigHit, true, true) : `${fmtPct(pl.pct, hitFive)}%`}
                      </span>
                      {bigBlocked ? <LimitMark text={t('限')} /> : null}
                      {weekP && blockedFive && !showFive ? <LimitMark text={t('限')} /> : null}
                      {showFive && fiveP ? (
                        <>
                          <span className={`quota-mobile-pool-five mono ${fiveUsedUp ? 'usedup' : levelOf(fiveP)}`}>
                            5h {shownPct(fiveP.pct, fiveP.low, fiveP.critical, hitFive, true, true)}
                          </span>
                          {blockedFive ? <LimitMark text={t('限')} /> : null}
                        </>
                      ) : null}
                    </span>
                    <span
                      className={`quota-mobile-pool-bar ${bigLevel}${bigUsedUp ? ' usedup' : ''}`}
                      title={bigP && barLeft !== null ? t('{name} 還有 {back} 重置', { name: weekP ? '7d' : '5h', back: fmtLeft(barLeft) }) : undefined}
                    >
                      <i style={{ width: `${bigP ? (bigUsedUp ? 0 : scaledFillPct(bigP.pct, barScale?.factor ?? 1)) : pl.pct}%` }} />
                      {barMark !== null ? <span className="quota-mobile-pool-tick" style={{ left: `${barMark}%` }} /> : null}
                    </span>
                  </span>
                )
              })}
            </span>
          ) : (
            windows.map((w) => {
            const back = resetBadge(w.pct, w.resetsAt, now, resetRule(spanKey(w)))
            const soon = back ? null : soonLabel(spanKey(w), w.resetsAt, now)
            const compactScale = windowScale(WINDOW_MS[spanKey(w)], w.resetsAt, now)
            return (
            <span key={w.name} className={`quota-compact-win ${levelOf(w)}`}>
              <span className={`quota-window-name${soon ? ' soon' : ''}${w.staleAt ? ' carried' : ''}`} title={soon ? t('{name} 還有 {soon} 重置', { name: w.name, soon }) : undefined}>
                {soon ?? (w.name === '7d' && compactScale.unit ? compactScale.unit : windowText(w.name, t))}
                {w.staleAt ? <StaleWindowMark at={w.staleAt} name={w.name} now={now} /> : null}
              </span>
              {w.pool ? (
                <PoolBar
                  pool={w.pool}
                  now={now}
                  hitFive={limitHitFor(q, poolBuckets(w.name).five)}
                  hitWeek={limitHitFor(q, poolBuckets(w.name).week)}
                  blockedFive={limitBlockedFor(q, poolBuckets(w.name).five)}
                  blockedWeek={limitBlockedFor(q, poolBuckets(w.name).week)}
                  sm
                />
              ) : back ? (
                <>
                  <span className="quota-reset-at" title={w.pct !== null && (w.pct > 0 || !limitHitFor(q, bucketsForWin(w.name))) ? t('剩 {pct}%，還有 {back} 重置', { pct: fmtPct(w.pct, limitHitFor(q, bucketsForWin(w.name))), back }) : t('用完了，還有 {back} 重置', { back })}>
                    {back}
                  </span>
                  {limitBlockedFor(q, bucketsForWin(w.name)) ? <LimitMark text={t('限')} /> : null}
                </>
              ) : (
                <>
                  <span className={`quota-compact-pct${w.pct !== null && isUsedUp(w.pct, limitHitFor(q, bucketsForWin(w.name))) ? ' usedup' : ''}`}>
                    {w.pct === null ? t('無資料') : shownPct(w.pct, w.low, w.critical, limitHitFor(q, bucketsForWin(w.name)), true, true)}
                  </span>
                  {limitBlockedFor(q, bucketsForWin(w.name)) ? <LimitMark text={t('限')} /> : null}
                </>
              )}
            </span>
            )
            })
          )}
        </span>
      ) : (
      <span className={`quota-bars${windows.length === 1 && !uncapped ? ' single' : ''}`}>
        {uncapped ? (
          <span className="quota-window">
            <span className="quota-window-name">5h</span>
            <span className="quota-bar-row">
              <span className="quota-no-cap" title={t('這個方案沒有 5 小時上限，只看週額度')}>{t('無上限')}</span>
            </span>
          </span>
        ) : null}
        {noReading ? <span className="quota-placeholder" title={placeholderTitle}>{placeholder}</span> : null}
        {windows.map((w) => winRow(w, countdownRows.some((r) => r.owner === w)))}
        {resetLine ? (
          <span className={`quota-reset-line ${resetLineLevel}`} title={resetLine.title}>
            {resetLine.text}
          </span>
        ) : null}
      </span>
      )}
      </button>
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
              : t('標記 {name} 已用盡（縮成小符號貼到最右邊，7d 增加後自動展開）', { name })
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

function StripExhaustedToggle({ entry, host }: { entry: QuotaEntry; host: string }) {
  const t = useT()
  const q = useEntryQuota(entry)
  const exhaustedMap = useExhaustedQuota()
  const key = quotaEntryKey(host, entry.kind, entry.identity)
  const exhausted = isQuotaExhausted(exhaustedMap, key)
  const short = entryLabel(entry)
  const name = `${hostLabel(host, t)} · ${short}`
  return (
    <label
      className={`quota-cell-toggle icon-tip${exhausted ? ' on' : ''}`}
      data-tip={exhausted ? t('{short} 已用盡 · 7d 額度增加後自動展開', { short }) : t('標記 {short} 已用盡 · 縮成小符號貼到最右邊', { short })}
    >
      <input
        type="checkbox"
        aria-label={
          exhausted
            ? t('解除 {name} 的已用盡', { name })
            : t('標記 {name} 已用盡（縮成小符號貼到最右邊，7d 額度增加後自動展開）', { name })
        }
        checked={exhausted}
        onChange={() => setQuotaExhausted(key, !exhausted, exhausted ? null : weeklyRemainingOf(q))}
      />
    </label>
  )
}

function PoolExhaustedStripToggle({ entry, host }: { entry: QuotaEntry; host: string }) {
  const t = useT()
  const q = useEntryQuota(entry)
  const exhaustedMap = useExhaustedQuota()
  const key = quotaPoolKey(quotaEntryKey(host, entry.kind, entry.identity), 'c')
  const exhausted = isQuotaExhausted(exhaustedMap, key)
  const name = `${hostLabel(host, t)} · ${entryLabel(entry)} · C`
  return (
    <label
      className={`quota-cell-toggle quota-pool-toggle icon-tip${exhausted ? ' on' : ''}`}
      data-tip={exhausted ? t('C 已用盡 · 7d 增加後自動重新顯示') : t('標記 C 已用盡（只隱藏 C 池，G 池照常）')}
      onClick={(e) => e.stopPropagation()}
    >
      <input
        type="checkbox"
        aria-label={exhausted ? t('解除 {name} 的已用盡', { name }) : t('標記 {name} 已用盡（C 池從額度列隱藏，7d 增加後自動重新顯示）', { name })}
        checked={exhausted}
        onClick={(e) => e.stopPropagation()}
        onChange={() => setQuotaExhausted(key, !exhausted, exhausted ? null : claudePoolWeeklyRemainingOf(q))}
      />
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

function poolLine(name: string, win: QuotaWindow | null | undefined, hit: boolean, t: ReturnType<typeof useT>): string | null {
  const pct = remaining(win)
  if (pct === null || !win) return null
  return win.resets_at
    ? t('{name} 剩餘 {pct}%，{time} 重置', { name, pct: fmtPct(pct, hit), time: fmtTime(win.resets_at) })
    : t('{name} 剩餘 {pct}%，尚未開始', { name, pct: fmtPct(pct, hit) })
}

function pairTitle(five: QuotaWindow | null | undefined, seven: QuotaWindow | null | undefined, q: KindQuota | null | undefined, t: ReturnType<typeof useT>): string {
  const head = t('G＝Gemini 的 5 小時與 7 天額度')
  return [head, poolLine('5h', five, limitHitFor(q, WIN_BUCKETS.five), t), poolLine('7d', seven, limitHitFor(q, WIN_BUCKETS.week), t)].filter((x): x is string => x !== null).join('\n')
}

function PopPool({
  icon,
  label,
  pool,
  now,
  limitHit,
  title,
  updatedAt,
  exhausted = false,
}: {
  icon: string
  label: string
  pool: ClaudeGptPool
  now: number
  limitHit: KindQuota['limit_hit'] | undefined
  title: string
  updatedAt?: string | null
  exhausted?: boolean
}) {
  const t = useT()
  const qLike = { limit_hit: limitHit } as KindQuota
  const pb = poolBuckets(label)
  if (pool.notStarted) {
    return (
      <div className={`quota-pop-line quota-pool-line${exhausted ? ' pool-exhausted' : ''}`} title={title}>
        <span className="quota-win">
          <span className="quota-ico" aria-hidden="true">
            {icon}
          </span>
          {label}
        </span>
        <PoolRail pool={pool} now={now} />
        <span className="quota-pool-full">{fmtPct(pool.pct, limitHitFor(qLike, pb.five))}%</span>
        <span className="quota-reset">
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
        const scale = windowScale(WINDOW_MS[tag], w.resets_at, now)
        const left = msUntil(w.resets_at, now)
        const notStarted = w.used_pct === 0 && !w.resets_at
        const ageAt = windowUpdatedAt(w, updatedAt)
        const ageText = ageAt ? staleAge(ageAt, now, t) : ''
        return (
          <div key={tag} className="quota-pop-line quota-pool-win">
            <span className="quota-win">
              <span className="quota-ico" aria-hidden="true">
                {i === 0 ? icon : ''}
              </span>
              <span className={i === 0 ? 'quota-pool-lead' : 'quota-pool-lead ghost'} aria-hidden={i > 0 || undefined}>
                {label}
              </span>
              <span className="quota-pool-tag">{scaledWindowName(tag, scale.unit)}</span>
            </span>
            <Bar
              pct={p.pct}
              low={p.low}
              critical={p.critical}
              mark={scale.mark}
              rawMark={scale.rawMark}
              factor={scale.factor}
              scaleUnit={scale.unit}
              markTitle={left === null ? undefined : t('{name} 還有 {back} 重置', { name: tag, back: fmtLeft(left) })}
              hit={limitHitFor(qLike, tag === '5h' ? pb.five : pb.week)}
              blocked={limitBlockedFor(qLike, tag === '5h' ? pb.five : pb.week)}
            />
            <span className="quota-reset" title={w.resets_at ? t('重置時刻 {time}', { time: fmtTime(w.resets_at) }) : undefined}>
              <span className="quota-ico" aria-hidden="true">
                ↻
              </span>
              {notStarted ? t('尚未開始') : left === null ? '—' : fmtLeftLong(left)}
            </span>
            {ageText ? <span className="quota-window-age">{t('{age}前更新', { age: ageText })}</span> : null}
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
  extra,
}: {
  icon: string
  name: string
  extra?: ReactNode
  win: WindowName
  w: QuotaWindow | null | undefined
  now: number
  limitHit: KindQuota['limit_hit'] | undefined
  updatedAt?: string | null
}) {
  const qLike = { limit_hit: limitHit } as KindQuota
  const t = useT()
  const pct = remaining(w)
  if (pct === null) return null
  const left = msUntil(w?.resets_at, now)
  const scale = windowScale(WINDOW_MS[win], w?.resets_at, now)
  const ageAt = windowUpdatedAt(w, updatedAt)
  const ageText = ageAt ? staleAge(ageAt, now, t) : ''
  return (
    <div className="quota-pop-line">
      <span className="quota-win">
        <span className="quota-ico" aria-hidden="true">
          {icon}
        </span>
        {scaledWindowName(name, scale.unit)}
        {extra}
      </span>
      <Bar
        pct={pct}
        low={w?.low ?? false}
        critical={w?.critical ?? false}
        mark={scale.mark}
        rawMark={scale.rawMark}
        factor={scale.factor}
        scaleUnit={scale.unit}
        markTitle={left === null ? undefined : t('{name} 還有 {back} 重置', { name, back: fmtLeft(left) })}
        hit={limitHitFor(qLike, bucketsForWin(win))}
        blocked={limitBlockedFor(qLike, bucketsForWin(win))}
      />
      {}
      <span className="quota-reset" title={w?.resets_at ? t('重置時刻 {time}', { time: fmtTime(w.resets_at) }) : undefined}>
        <span className="quota-ico" aria-hidden="true">
          ↻
        </span>
        {left === null ? '—' : fmtLeftLong(left)}
      </span>
      {ageText ? <span className="quota-window-age">{t('{age}前更新', { age: ageText })}</span> : null}
    </div>
  )
}

function PopRow({ entry, host, onMove, moveUpDisabled, moveDownDisabled, pinned }: { entry: QuotaEntry; host: string; onMove: (dir: 1 | -1) => void; moveUpDisabled: boolean; moveDownDisabled: boolean; pinned: boolean }) {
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
  const exhaustedMap = useExhaustedQuota()
  const key = quotaEntryKey(host, entry.kind, entry.identity)
  const exhausted = isQuotaExhausted(exhaustedMap, key)
  const toggle = () => setQuotaExhausted(key, !exhausted, exhausted ? null : weeklyRemainingOf(q))
  const cKey = quotaPoolKey(key, 'c')
  const cExhausted = entry.kind === 'agy' && isQuotaExhausted(exhaustedMap, cKey)
  const cToggle = () => setQuotaExhausted(cKey, !cExhausted, cExhausted ? null : claudePoolWeeklyRemainingOf(q))

  return (
    <div
      className={`quota-pop-row${exhausted ? ' exhausted' : ''}${pinned ? ' pinned' : ''}`}
      onClick={(e) => {
        if (!e.currentTarget.contains(e.target as Node)) return
        if ((e.target as HTMLElement).closest('input, button, a, select, textarea, label')) return
        if (entry.kind === 'agy' && pool) return
        toggle()
      }}
    >
      <div className={`quota-pop-head${entry.kind === 'agy' && pool ? ' two-switch' : ''}`}>
        <span className={`quota-kind ${entry.kind}`} aria-hidden="true">
          <KindIcon kind={entry.kind} />
        </span>
        <span className="quota-name">{entryLabel(entry)}</span>
        {limitAccountLevel(q) ? <LimitMark text={t('受限')} /> : null}
        {supported ? <RiskDot level={worst(q)} /> : null}
        {q?.plan ? <span className="quota-plan">{q.plan}</span> : null}
        <span className="quota-move">
          <button type="button" className="mini-btn quota-move-btn" disabled={moveUpDisabled} aria-label={t('上移 {name}', { name: entryLabel(entry) })} onClick={() => onMove(-1)}>
            ↑
          </button>
          <button type="button" className="mini-btn quota-move-btn" disabled={moveDownDisabled} aria-label={t('下移 {name}', { name: entryLabel(entry) })} onClick={() => onMove(1)}>
            ↓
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
                title={pairTitle(q?.five_hour, q?.seven_day, q, t)}
              />
            ) : (
              <>
                <PopWindow icon="⏱" name="5h" win="5h" w={q?.five_hour} now={now} limitHit={q?.limit_hit} updatedAt={q?.updated_at} />
                <PopWindow icon="📅" name="7d" win="7d" w={q?.seven_day} now={now} limitHit={q?.limit_hit} updatedAt={q?.updated_at} />
              </>
            )}
            {q?.argon_weekly ? (
              <>
                <PopWindow icon="✦" name="Ar" win="Ar" w={q.argon_weekly} now={now} limitHit={q?.limit_hit} updatedAt={q?.updated_at} />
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
                exhausted={cExhausted}
                title={[
                  t('C＝Claude 與 GPT 模型的獨立額度池，不扣 Gemini 額度'),
                  poolLine(t('Claude·GPT 5 小時'), q?.claude_gpt_five_hour, limitHitFor(q, WIN_BUCKETS.cgFive), t),
                  poolLine(t('Claude·GPT 每週'), q?.claude_gpt_weekly, limitHitFor(q, WIN_BUCKETS.cgWeek), t),
                ].filter((x): x is string => x !== null).join('\n')}
              />
            ) : null}
            <PopLimitHit hit={q?.limit_hit} />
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
            <PopWindow icon="⏱" name="5h" win="5h" w={q?.five_hour} now={now} limitHit={q?.limit_hit} updatedAt={q?.updated_at} />
          )}
          <PopWindow icon="📅" name={weekLabel(entry.kind)} win="7d" w={q?.seven_day} now={now} limitHit={q?.limit_hit} updatedAt={q?.updated_at} />
          <PopWindow icon="✦" name="Fable" win="F" w={q?.fable} now={now} limitHit={q?.limit_hit} updatedAt={q?.updated_at} extra={<TurboFableMark host={host} entryKey={entry.fullKey} />} />
          <PopLimitHit hit={q?.limit_hit} />
          <PopResetCredits credits={q?.reset_credits} now={now} />
        </>
        )
      )}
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
  const [fitState, setFitState] = useState<{ key: string; s: QuotaFitState }>({ key: '', s: QUOTA_FIT_START })
  const [open, setOpen] = useState(false)
  const [only, setOnly] = useState<string | null>(null)
  const [pinned, setPinned] = useState<string | null>(null)
  const claudeBalanceVisible = useClaudeBalanceVisible()
  const museSettings = useMuseApiSettings()
  const museBalanceVisible = museChipVisible(museSettings)
  const openaiBalanceVisible = useOpenAiBalanceVisible()
  const geminiBalanceVisible = useGeminiBalanceVisible()
  const phone = useMediaQuery(PHONE_QUERY)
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

  useEffect(() => {
    if (!phone) return
    wrap.current?.querySelector('.quota-hp.focused')?.scrollIntoView({ inline: 'center', block: 'nearest' })
  }, [phone, focusKind, focusIdentity])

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

  const fitKey = `${host}|${ordered.map(entryReactKey).join(',')}`
  const fit = fitState.key === fitKey ? fitState.s : QUOTA_FIT_START

  const syncFade = (row: HTMLElement | null) => {
    if (!row || !row.classList.contains('collapsed') || row.scrollWidth <= row.clientWidth + 1) {
      row?.removeAttribute('data-fade-left')
      row?.removeAttribute('data-fade-right')
      return
    }
    if (row.scrollLeft > 1) row.setAttribute('data-fade-left', '1')
    else row.removeAttribute('data-fade-left')
    if (row.scrollLeft + row.clientWidth < row.scrollWidth - 1) row.setAttribute('data-fade-right', '1')
    else row.removeAttribute('data-fade-right')
  }

  const drawn = ordered.length > 0
  useLayoutEffect(() => {
    const strip = wrap.current
    const head = strip?.parentElement
    const row = strip?.querySelector<HTMLElement>('.quota-open')
    if (!drawn || phone || !strip || !head || !row) return
    const remeasure = () => {
      const sideEls = [...strip.querySelectorAll<HTMLElement>('[data-k="quota-api-group"], [data-k="muse-claude-balance"]')]
      const groupGap = parseFloat(getComputedStyle(strip).columnGap) || 0
      const sideWidth = sideEls.reduce((sum, el) => {
        const cs = getComputedStyle(el)
        return sum + el.getBoundingClientRect().width + (parseFloat(cs.marginLeft) || 0) + (parseFloat(cs.marginRight) || 0) + groupGap
      }, 0)
      const avail = Math.max(0, measureQuotaAvail(head, strip) - sideWidth)
      const wasCollapsed = row.classList.contains('collapsed')
      row.classList.remove('collapsed')
      let full
      try {
        full = measureQuotaRow(row)
      } finally {
        row.classList.toggle('collapsed', wasCollapsed)
      }
      const next = nextQuotaFit(withFreshNeed(fit, full.width), avail, full.width, false)
      row.classList.toggle('collapsed', next.level === 2)
      const current = next.level === 2 ? measureQuotaRow(row) : full
      row.classList.toggle('collapsed', wasCollapsed)
      row.style.setProperty('--quota-cell-min', `${current.cellMin}px`)
      syncFade(row)
      if (next.level !== fit.level || next.need[0] !== fit.need[0] || next.need[1] !== fit.need[1]) {
        setFitState({ key: fitKey, s: next })
      }
    }
    remeasure()
    const ro = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(remeasure)
    for (const el of [head, ...head.children, ...row.children]) ro?.observe(el)
    for (const el of strip.querySelectorAll<HTMLElement>('[data-k="quota-api-group"], [data-k="muse-claude-balance"]')) ro?.observe(el)
    const fonts = document.fonts
    fonts?.addEventListener('loadingdone', remeasure)
    return () => {
      ro?.disconnect()
      fonts?.removeEventListener('loadingdone', remeasure)
    }
  }, [drawn, phone, fit, fitKey, ordered, claudeBalanceVisible, openaiBalanceVisible, geminiBalanceVisible, museBalanceVisible])

  const pinKey = open ? pinned : null
  const isPinned = (e: QuotaEntry) => pinKey !== null && quotaEntryKey(host, e.kind, e.identity) === pinKey
  const popEntries = pinKey ? [...ordered.filter(isPinned), ...ordered.filter((e) => !isPinned(e))] : ordered

  if (ordered.length === 0 && !claudeBalanceVisible && !openaiBalanceVisible && !geminiBalanceVisible && !museBalanceVisible) return null

  const freshest = popEntries
    .map((e) => quota[e.fullKey]?.updated_at ?? null)
    .filter((x): x is string => Boolean(x))
    .sort()
    .pop()

  const collapsed = !phone && fit.level === 2
  const compact = phone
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
        focused = focusId ? entry.identity === focusId : !entry.identity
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
        <Gauge entry={entry} host={host} compact={compact} focused={focused} open={open} onOpen={onOpen} />
      </Fragment>
    )
  }
  return (
    <div className="quota-strip" ref={wrap} aria-label={quotaTitle(host, t)}>
      {}
      <div
        className={`quota-open${collapsed ? ' collapsed' : ''}`}
        onScroll={(e) => syncFade(e.currentTarget)}
        onWheel={(e) => {
          const el = e.currentTarget
          if (collapsed && el.scrollWidth > el.clientWidth + 1 && e.deltaX === 0 && e.deltaY !== 0) {
            el.scrollLeft += e.deltaY
            syncFade(el)
          }
        }}
      >
        {}
        {phone ? null : <UpdateQuotaChip />}
        {}
        {shownActive.map(renderGauge)}
        {shownExhausted.length > 0 ? (
          <span className={`quota-exhausted-minis${shownExhausted.length > 1 ? ' two-rows' : ''}`}>{shownExhausted.map(renderGauge)}</span>
        ) : null}
      </div>
      {museBalanceVisible ? <MuseClaudeChip settings={museSettings} /> : null}
      <ApiBalanceGroup />
      {open ? (
        <div className="quota-pop" role="dialog" aria-label={t('所有{title}', { title: quotaTitle(host, t) })} style={popTop !== null ? { top: popTop } : undefined}>
          <div className="quota-pop-title">{quotaTitle(host, t)}</div>
          {(only ? popEntries.filter((e) => entryReactKey(e) === only) : popEntries).map((entry) => {
            const idx = ordered.indexOf(entry)
            return (
              <PopRow
                key={entryReactKey(entry)}
                entry={entry}
                host={host}
                pinned={isPinned(entry)}
                moveUpDisabled={idx <= 0}
                moveDownDisabled={idx < 0 || idx >= ordered.length - 1}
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
          {claudeBalanceVisible || openaiBalanceVisible || geminiBalanceVisible || museBalanceVisible ? (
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
