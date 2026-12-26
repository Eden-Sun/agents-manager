import { create } from 'zustand'
import { t } from '../lib/i18n'
import { msUntil } from '../lib/quotaReset'
import { zonedParts } from '../lib/userTime'
import type { Notice } from './store'

export interface CodexResetInfo {
  source: string
  checked_at: string
  last_reset_at: string | null
  upcoming: boolean
  upcoming_window: { target_at: string; kind: 'deadline' | 'estimate' } | null
  latest: { id: string; text: string; url: string; at: string } | null
  notice: { id: string; text: string; url: string; at: string } | null
}
const SOURCE = 'https://codex-reset.com/'
const SEEN = 'am:codex-reset-notices'
const delivered = new Set<string>()
const record = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null
function parseWindow(value: unknown, checked: number): CodexResetInfo['upcoming_window'] {
  if (!record(value) || (value.kind !== 'deadline' && value.kind !== 'estimate')) return null
  const target = value.target_at
  if (typeof target !== 'string' || target.length !== 24) return null
  const left = msUntil(target, checked)
  if (left === null || left > 14 * 86_400_000 || new Date(target).toISOString() !== target) return null
  return { target_at: target, kind: value.kind }
}

export function resetCountdown(window: CodexResetInfo['upcoming_window'], now: number) {
  if (!window) return null
  const left = msUntil(window.target_at, now)
  if (left === null) return null
  if (left <= 0) return { detail: t('預估時間已過，尚未確認'), badge: t('官方即將重置'), badgeShort: t('官方即將') }
  const hours = Math.ceil(left / 3600_000)
  const minutes = Math.ceil(left / 60_000)
  const days = Math.floor(hours / 24)
  const rest = hours % 24
  const [short, duration] = left < 3600_000
    ? [`${minutes}m`, t('{minutes} 分鐘', { minutes })]
    : left < 48 * 3600_000
      ? [`${hours}h`, t('{hours} 小時', { hours })]
      : rest
        ? [`${days}d${rest}h`, t('{days} 天 {hours} 小時', { days, hours: rest })]
        : [`${days}d`, t('{days} 天', { days })]
  const shortest = left < 48 * 3600_000 || !rest ? short : `${window.kind === 'deadline' ? days + 1 : Math.round(hours / 24)}d`
  const { month, day, hour, minute } = zonedParts(Date.parse(window.target_at))
  const pad = (n: number) => String(n).padStart(2, '0')
  const time = `${pad(month)}/${pad(day)} ${pad(hour)}:${pad(minute)}`
  return window.kind === 'deadline'
    ? { detail: t('最晚 {duration}後（{time}）', { duration, time }), badge: t('官方重置 ≤{short}', { short }), badgeShort: t('官方 ≤{short}', { short: shortest }) }
    : { detail: t('約 {duration}後（{time}）', { duration, time }), badge: t('官方重置 約{short}', { short }), badgeShort: t('官方 約{short}', { short: shortest }) }
}

function news(v: unknown): CodexResetInfo['latest'] {
  if (!record(v) || typeof v.id !== 'string' || typeof v.text !== 'string' || typeof v.at !== 'string') return null
  return { id: v.id, text: v.text, at: v.at, url: SOURCE }
}
export const useCodexReset = create<{ info: CodexResetInfo | null }>(() => ({ info: null }))

export function receiveCodexReset(raw: unknown, notify: (kind: 'info', text: string, action?: Notice['action']) => void) {
  if (raw === null) { useCodexReset.setState({ info: null }); return }
  if (!record(raw) || typeof raw.checked_at !== 'string' || !Number.isFinite(Date.parse(raw.checked_at))) return
  const previous = useCodexReset.getState().info
  if (previous && Date.parse(previous.checked_at) > Date.parse(raw.checked_at)) return
  const info: CodexResetInfo = {
    source: SOURCE, checked_at: raw.checked_at, upcoming: raw.upcoming === true,
    last_reset_at: typeof raw.last_reset_at === 'string' && Number.isFinite(Date.parse(raw.last_reset_at)) ? raw.last_reset_at : null,
    upcoming_window: raw.upcoming === true ? parseWindow(raw.upcoming_window, Date.parse(raw.checked_at)) : null,
    latest: news(raw.latest), notice: news(raw.notice),
  }
  useCodexReset.setState({ info })
  if (!info.notice || !Number.isFinite(Date.parse(info.notice.at)) || Date.now() - Date.parse(info.checked_at) > 70 * 60_000 || Date.now() - Date.parse(info.notice.at) > 48 * 60 * 60_000) return
  let seen: string[] = []
  try { const parsed: unknown = JSON.parse(localStorage.getItem(SEEN) ?? '[]'); if (Array.isArray(parsed)) seen = parsed.filter((x): x is string => typeof x === 'string') } catch {  }
  if (seen.includes(info.notice.id) || delivered.has(info.notice.id)) return
  delivered.add(info.notice.id)
  if (delivered.size > 100) delivered.delete(delivered.values().next().value!)
  try { localStorage.setItem(SEEN, JSON.stringify([...seen.slice(-99), info.notice.id])) } catch {  }
  const reset = info.notice.id.startsWith('reset:')
  const upcoming = info.notice.id.startsWith('upcoming:')
  const text = reset ? t('Codex 額度已重置') : upcoming ? t('Codex 額度即將重置') : t('Codex：{text}', { text: info.notice.text })
  const countdown = upcoming ? resetCountdown(info.upcoming_window, Date.now()) : null
  notify('info', countdown ? `${text} · ${countdown.detail}` : text, {
    label: t('查看來源'),
    run: () => { window.open(SOURCE, '_blank', 'noopener,noreferrer') },
    clampText: !reset && !upcoming,
  })
}
