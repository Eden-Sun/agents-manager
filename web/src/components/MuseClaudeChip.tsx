import { useEffect, useState } from 'react'
import type { MuseApiSettings } from '../api/museApi'
import { useT } from '../lib/i18n'
import { KindGlyph } from './KindTag'
import { MuseGoPaidChip } from './MuseGoPaidChip'
import { fmtDateTime, fmtTime, sameZonedDay } from '../lib/userTime'
import { museChipVisible } from '../lib/museChip'
import './balanceQuotaChip.css'

function formatSpent(microusd: number): string {
  const usd = microusd / 1_000_000
  if (usd < 0.01) return '$0'
  if (usd < 10) return `$${usd.toFixed(2)}`
  if (usd < 1000) return `$${usd.toFixed(1)}`
  return `$${Math.round(usd)}`
}

export function MuseClaudeChip({ variant = 'chip', settings }: { variant?: 'chip' | 'row'; settings: MuseApiSettings | null }) {
  const t = useT()
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 30_000)
    return () => clearInterval(id)
  }, [])
  if (!museChipVisible(settings, variant)) return null
  const s = settings!
  const spent = s.spent_microusd
  const amount = spent === null ? '—' : formatSpent(spent)
  const stopAt = Date.parse(s.stop_at)
  const stopped = s.auto_stop && !Number.isNaN(stopAt) && stopAt <= now
  const heading = t('Muse (Claude) 已用金額')
  const pricing = t('已用金額依本機 Muse (Claude) bot 的 token 用量與定價估算（未快取輸入 $0.07 / 快取讀取 $0.002 / 輸出 $0.35，每百萬 tokens）')
  const lines = [heading]
  if (s.auto_stop) {
    const when = () => (sameZonedDay(stopAt, now) ? fmtTime(stopAt) : fmtDateTime(stopAt, { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false }))
    const done = variant === 'row' ? t('Muse API bot 已自動停止') : t('Muse API bot 已自動停止，點一下可改成付費')
    lines.push(stopped ? done : t('Muse API bot 會在 {time} 自動停止', { time: when() }))
  } else {
    lines.push(s.count_since ? t('從 {time} 起計', { time: fmtTime(Date.parse(s.count_since)) }) : t('計入全部用量'))
  }
  lines.push(pricing)
  lines.push(s.auto_stop ? t('免費期內實際帳單 $0；估算以 Meta 官方帳單為準') : t('估算值，以 Meta 官方帳單為準'))
  if (spent === null) lines.push(t('目前尚無用量讀數，金額顯示為 —。'))
  const title = lines.join('\n')
  if (stopped && variant === 'chip') return <MuseGoPaidChip amount={amount} title={title} />
  const cls = variant === 'row' ? 'quota-pop-balance' : 'quota-balance estimate muse-chip'
  return (
    <span className={cls} data-k={variant === 'row' ? 'muse-claude-row' : 'muse-claude-balance'} title={title} aria-label={title}>
      <KindGlyph kind="muse-claude" label={heading} />
      {variant === 'row' ? (
        <>
          <span className="quota-pop-balance-k">Muse</span>
          <span className="quota-pop-balance-v">{`${t('已用')} · ${amount}`}</span>
        </>
      ) : (
        <span className="quota-balance-v muse-chip-lines">
          <span>{t('已用')}</span>
          <span>{amount}</span>
        </span>
      )}
    </span>
  )
}
