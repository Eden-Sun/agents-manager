import { useEffect, useState } from 'react'
import type { MuseApiSettings } from '../api/museApi'
import { useT } from '../lib/i18n'
import { KindGlyph } from './KindTag'
import { MuseGoPaidChip } from './MuseGoPaidChip'
import { fmtTime } from '../lib/userTime'
import { museChipVisible } from '../lib/museChip'
import './balanceQuotaChip.css'

function formatSpent(microusd: number): string {
  const usd = microusd / 1_000_000
  if (usd < 0.01) return '$0'
  if (usd < 10) return `$${usd.toFixed(2)}`
  if (usd < 1000) return `$${usd.toFixed(1)}`
  return `$${Math.round(usd)}`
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
  const spent = settings!.spent_microusd
  const amount = spent === null ? '$0' : formatSpent(spent)
  const pricing = t('已用金額依本機 Muse (Claude) bot 的 token 用量與定價估算（未快取輸入 $0.07 / 快取讀取 $0.002 / 輸出 $0.35，每百萬 tokens）')
  const cls = variant === 'row' ? 'quota-pop-balance' : 'quota-balance estimate muse-chip'
  if (!settings!.auto_stop) {
    const since = settings!.count_since
    const title = [
      t('Muse (Claude) 付費計數'),
      since ? t('從 {time} 起計', { time: fmtTime(Date.parse(since)) }) : t('計入全部用量'),
      pricing,
      t('估算值，以 Meta 官方帳單為準'),
    ].join('\n')
    return (
      <span className={cls} data-k={variant === 'row' ? 'muse-claude-row' : 'muse-claude-balance'} title={title} aria-label={title}>
        <KindGlyph kind="muse-claude" label={t('Muse (Claude) 付費計數')} />
        {variant === 'row' ? (
          <span className="quota-pop-balance-v">{`${t('付費')} · ${amount}`}</span>
        ) : (
          <span className="quota-balance-v muse-chip-lines">
            <span>{t('付費')}</span>
            <span>{amount}</span>
          </span>
        )}
      </span>
    )
  }
  const stopAt = Date.parse(settings!.stop_at)
  const left = stopAt - now
  if (left <= 0 && variant === 'chip') return <MuseGoPaidChip />
  const countdown = countdownText(left, t)
  const text = `${countdown} · ${amount}`
  const title = [
    t('Muse (Claude) 免費期倒數'),
    left > 0
      ? t('{time} 到期自動停止全部 Muse API bot', { time: fmtTime(stopAt) })
      : t('已到期：Muse API bot 已自動停止'),
    pricing,
    t('免費期內實際帳單 $0；估算以 Meta 官方帳單為準'),
  ].join('\n')
  return (
    <span className={cls} data-k={variant === 'row' ? 'muse-claude-row' : 'muse-claude-balance'} title={title} aria-label={title}>
      <KindGlyph kind="muse-claude" label={t('Muse (Claude) 免費期倒數')} />
      {variant === 'row' ? (
        <span className="quota-pop-balance-v">{text}</span>
      ) : (
        <span className="quota-balance-v muse-chip-lines">
          <span>{countdown}</span>
          <span>{amount}</span>
        </span>
      )}
    </span>
  )
}
