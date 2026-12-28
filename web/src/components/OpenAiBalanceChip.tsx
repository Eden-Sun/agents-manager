import { useState } from 'react'
import { openAiBalanceView } from '../api/openaiApiBalance'
import { useOpenAiApiBalance } from '../hooks/useOpenAiApiBalance'
import { useT } from '../lib/i18n'
import { ApiBalancesModal } from './ApiBalancesModal'
import { KindGlyph } from './KindTag'
import { openAiConsoleTooltipLines } from './balanceTooltip'
import { useUserTimeZone } from '../lib/userTime'
import './balanceQuotaChip.css'

export function OpenAiBalanceChip({ variant = 'chip' }: { variant?: 'chip' | 'row' | 'cell' } = {}) {
  const t = useT()
  const balance = useOpenAiApiBalance()
  const [open, setOpen] = useState(false)
  const tz = useUserTimeZone()

  if (!balance || !balance.enabled) return null

  const view = openAiBalanceView(balance, new Date(), tz)
  const exact = view.source === 'console'
  const configured = balance.configured || exact
  const usd = view.usd ?? 0
  const uncertain = exact ? 0 : balance.uncertain_usd ?? 0
  const uncertainCalls = exact ? 0 : balance.uncertain_calls ?? 0
  const consoleLines = openAiConsoleTooltipLines(balance, view, t)
  const title = exact
    ? [t('OpenAI API 餘額（Console 實際值）'), ...consoleLines, t('點一下：用 OpenAI 目前餘額校正')].join('\n')
    : configured
      ? [
          ...consoleLines,
          t('OpenAI API 餘額（估算）'),
          t('錨點：${usd}（{at}）', { usd: (balance.anchor?.usd ?? 0).toFixed(2), at: balance.anchor?.at ?? '' }),
          t('已確定花費：${spent}', { spent: (balance.spent_usd ?? 0).toFixed(2) }),
          uncertain > 0 ? t('另有結果不明的請求最多 ${unk}（以預留上限計）', { unk: uncertain.toFixed(2) }) : '',
          uncertainCalls > 0 ? t('另有 {count} 筆金額不明的呼叫（未計入估算）', { count: uncertainCalls }) : '',
          t('點一下：用 OpenAI 目前餘額校正'),
        ]
          .filter(Boolean)
          .join('\n')
      : [...consoleLines, t('OpenAI API 餘額：尚未設定。點一下輸入目前餘額當錨點')].join('\n')
  const exhausted = balance.credit_exhausted === true
  const fullTitle = exhausted ? [t('OpenAI 餘額用完'), title].join('\n') : title
  const warn = exhausted || view.loggedOut || view.expiringSoon || (configured && (usd < 0 || uncertain > 0 || uncertainCalls > 0))
  const cls = variant === 'row' ? `quota-pop-balance${warn ? ' warn' : ''}` : `quota-balance${exact ? ' exact' : ' estimate'}${warn ? ' warn' : ''}`

  if (variant === 'cell') {
    return (
      <span className={cls} data-k="openai-balance">
        <KindGlyph kind="codex" label={t('OpenAI API 餘額')} />
        <span className="quota-balance-v">{exhausted ? '$0.0' : configured ? `$${usd.toFixed(1)}` : t('設定')}</span>
      </span>
    )
  }
  return (
    <>
      <button
        type="button"
        className={cls}
        data-k={variant === 'row' ? 'openai-balance-row' : 'openai-balance'}
        title={fullTitle}
        aria-label={configured || exhausted ? undefined : t('設定 OpenAI 餘額')}
        onClick={() => setOpen(true)}
      >
        <KindGlyph kind="codex" label={t('OpenAI API 餘額')} />
        {variant === 'row' ? <span className="quota-pop-balance-k">OpenAI</span> : null}
        <span className={variant === 'row' ? 'quota-pop-balance-v' : 'quota-balance-v'}>
          {exhausted ? (variant === 'row' ? t('OpenAI 餘額用完') : '$0.0') : configured ? `$${usd.toFixed(1)}` : variant === 'row' ? t('設定 OpenAI 餘額') : t('設定')}
        </span>
      </button>
      <ApiBalancesModal open={open} focusProvider="openai" onClose={() => setOpen(false)} />
    </>
  )
}
