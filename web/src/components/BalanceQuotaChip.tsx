import { useState } from 'react'
import { useT } from '../lib/i18n'
import { balanceTooltipLines } from './balanceTooltip'
import { useClaudeBalanceView } from './balanceHooks'
import { ApiBalancesModal } from './ApiBalancesModal'
import { KindGlyph } from './KindTag'
import './balanceQuotaChip.css'
import { userTimeZone, zonedParts } from '../lib/userTime'

const hhmm = (iso: string | null | undefined): string => {
  const d = iso ? new Date(iso) : null
  if (!d || Number.isNaN(d.getTime())) return '--:--'
  const z = zonedParts(d, userTimeZone())
  return `${String(z.hour).padStart(2, '0')}:${String(z.minute).padStart(2, '0')}`
}

export function BalanceQuotaChip({ variant = 'chip' }: { variant?: 'chip' | 'row' | 'cell' } = {}) {
  const t = useT()
  const { balance, view } = useClaudeBalanceView()
  const [open, setOpen] = useState(false)
  if (view.usd === undefined) return null
  const exact = view.source === 'console'
  const usd = view.usd
  const stale = !exact && usd < 0
  const text = stale ? t('需校正') : `$${usd.toFixed(1)}`
  const lines = balanceTooltipLines(balance, view, t)
  const stamp = exact ? balance?.console?.fetched_at : balance?.as_of
  const title = [
    stale
      ? t('餘額估算成負數：錨點已過舊（之後有儲值或贈送額度，官方查不到）。點一下用 Console 目前餘額校正')
      : exact
        ? t('Anthropic API 餘額（Console 實際值）')
        : t('Anthropic API 餘額（估算）'),
    ...lines,
    t('更新於 {time}', { time: hhmm(stamp) }),
    t('點一下：用 Console 目前餘額校正，或到 claude-api bot'),
  ]
    .filter(Boolean)
    .join('\n')
  const warn = stale || view.loggedOut || view.expiringSoon || (balance?.uncertain_usd ?? 0) > 0
  const cls = variant === 'row' ? `quota-pop-balance${warn ? ' warn' : ''}` : `quota-balance${exact ? ' exact' : ' estimate'}${warn ? ' warn' : ''}`
  const body =
    variant === 'row' ? (
      <>
        <KindGlyph kind="claude" label={t('Claude 餘額')} />
        <span className="quota-pop-balance-k">Claude</span>
        <span className="quota-pop-balance-v">{text}</span>
      </>
    ) : (
      <>
        <KindGlyph kind="claude" label={t('Claude 餘額')} />
        <span className="quota-balance-v">{text}</span>
      </>
    )
  if (variant === 'cell') {
    return (
      <span className={cls} data-k="quota-balance">
        {body}
      </span>
    )
  }
  return (
    <>
      <button type="button" className={cls} data-k={variant === 'row' ? 'quota-balance-row' : 'quota-balance'} title={title} onClick={() => setOpen(true)}>
        {body}
      </button>
      <ApiBalancesModal open={open} focusProvider="anthropic" onClose={() => setOpen(false)} />
    </>
  )
}
