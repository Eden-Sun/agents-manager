import { useEffect, useState } from 'react'
import { fetchMuseApiSettings, type MuseApiSettings } from '../api/museApi'
import { useT } from '../lib/i18n'
import { KindGlyph } from './KindTag'
import { fmtTime } from '../lib/userTime'
import './balanceQuotaChip.css'

let cached: MuseApiSettings | null | undefined
let inflight: Promise<MuseApiSettings | null> | null = null

function loadSettings(): Promise<MuseApiSettings | null> {
  if (cached !== undefined) return Promise.resolve(cached)
  inflight ??= fetchMuseApiSettings()
    .then((s) => {
      cached = s
      return s
    })
    .catch(() => {
      cached = null
      return null
    })
    .finally(() => {
      inflight = null
    })
  return inflight
}

export function useMuseApiSettings(): MuseApiSettings | null {
  const [settings, setSettings] = useState<MuseApiSettings | null>(cached ?? null)
  useEffect(() => {
    let alive = true
    void loadSettings().then((s) => {
      if (alive) setSettings(s)
    })
    return () => {
      alive = false
    }
  }, [])
  return settings
}

export function museChipVisible(settings: MuseApiSettings | null): boolean {
  if (!settings?.enabled || !settings.auto_stop) return false
  const at = Date.parse(settings.stop_at)
  return !Number.isNaN(at)
}

function countdownText(leftMs: number, t: ReturnType<typeof useT>): string {
  if (leftMs <= 0) return t('已到期')
  const mins = Math.floor(leftMs / 60_000)
  const d = Math.floor(mins / 1440)
  const h = Math.floor((mins % 1440) / 60)
  const m = mins % 60
  if (d > 0) return t('{d}d {h}h', { d, h })
  if (h > 0) return t('{h}h {m}m', { h, m })
  return t('{m}m', { m })
}

export function MuseClaudeChip({ variant = 'chip', settings }: { variant?: 'chip' | 'row'; settings: MuseApiSettings | null }) {
  const t = useT()
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 30_000)
    return () => clearInterval(id)
  }, [])
  if (!museChipVisible(settings)) return null
  const stopAt = Date.parse(settings!.stop_at)
  const left = stopAt - now
  const text = `${countdownText(left, t)} · $0`
  const title = [
    t('Muse (Claude) 免費期倒數'),
    left > 0
      ? t('{time} 到期自動停止全部 Muse API bot', { time: fmtTime(settings!.stop_at) })
      : t('已到期：Muse API bot 已自動停止'),
    t('免費期內不計費：已用金額 $0（實際以 Meta 官方帳單為準）'),
  ].join('\n')
  const cls = variant === 'row' ? 'quota-pop-balance' : 'quota-balance estimate'
  return (
    <span className={cls} data-k={variant === 'row' ? 'muse-claude-row' : 'muse-claude-balance'} title={title} aria-label={title}>
      <KindGlyph kind="muse-claude" label={t('Muse (Claude) 免費期倒數')} />
      <span className={variant === 'row' ? 'quota-pop-balance-v' : 'quota-balance-v'}>{text}</span>
    </span>
  )
}
