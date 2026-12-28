import { useState } from 'react'
import { useGeminiApiBalance } from '../hooks/useGeminiApiBalance'
import { useT } from '../lib/i18n'
import { ApiBalancesModal } from './ApiBalancesModal'
import { KindGlyph } from './KindTag'
import './balanceQuotaChip.css'

export function GeminiBalanceChip({ variant = 'chip' }: { variant?: 'chip' | 'row' | 'cell' } = {}) {
  const t = useT()
  const balance = useGeminiApiBalance()
  const [open, setOpen] = useState(false)

  if (!balance || !balance.enabled) return null

  const configured = balance.configured
  const usd = balance.remaining_usd ?? 0
  const uncertainCalls = balance.uncertain_calls ?? 0
  const title = configured
    ? [
        t('Gemini API 餘額（估算）'),
        t('錨點：${usd}（{at}）', { usd: (balance.anchor?.usd ?? 0).toFixed(2), at: balance.anchor?.at ?? '' }),
        t('已確定花費：${spent}', { spent: (balance.spent_usd ?? 0).toFixed(2) }),
        uncertainCalls > 0 ? t('另有 {count} 次呼叫的花費不明（未知模型，沒有計價）', { count: uncertainCalls }) : '',
        t('點一下：用 Gemini 目前餘額校正'),
      ]
        .filter(Boolean)
        .join('\n')
    : t('Gemini API 餘額：尚未設定。點一下輸入目前餘額當錨點')
  const exhausted = balance.credit_exhausted === true
  const fullTitle = exhausted ? [t('Gemini 餘額用完'), title].join('\n') : title
  const warn = exhausted || uncertainCalls > 0 || (configured && usd < 0)
  const cls = variant === 'row' ? `quota-pop-balance${warn ? ' warn' : ''}` : `quota-balance estimate${warn ? ' warn' : ''}`

  if (variant === 'cell') {
    return (
      <span className={cls} data-k="gemini-balance">
        <KindGlyph kind="agy" label={t('Gemini API 餘額')} />
        <span className="quota-balance-v">{exhausted ? '$0.0' : configured ? `$${usd.toFixed(1)}` : t('設定')}</span>
      </span>
    )
  }
  return (
    <>
      <button
        type="button"
        className={cls}
        data-k={variant === 'row' ? 'gemini-balance-row' : 'gemini-balance'}
        title={fullTitle}
        aria-label={configured || exhausted ? undefined : t('設定 Gemini 餘額')}
        onClick={() => setOpen(true)}
      >
        <KindGlyph kind="agy" label={t('Gemini API 餘額')} />
        {variant === 'row' ? <span className="quota-pop-balance-k">Gemini</span> : null}
        <span className={variant === 'row' ? 'quota-pop-balance-v' : 'quota-balance-v'}>
          {exhausted ? (variant === 'row' ? t('Gemini 餘額用完') : '$0.0') : configured ? `$${usd.toFixed(1)}` : variant === 'row' ? t('設定 Gemini 餘額') : t('設定')}
        </span>
      </button>
      <ApiBalancesModal open={open} focusProvider="gemini" onClose={() => setOpen(false)} />
    </>
  )
}
