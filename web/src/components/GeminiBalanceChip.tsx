import { useState } from 'react'
import { putGeminiApiBalanceAnchor } from '../api/geminiApiBalance'
import { reloadGeminiApiBalance, useGeminiApiBalance } from '../hooks/useGeminiApiBalance'
import { useT } from '../lib/i18n'
import { useStore } from '../store/store'
import { Modal } from './Modal'
import { KindGlyph } from './KindTag'
import { useUserTimeZone } from '../lib/userTime'
import './balanceQuotaChip.css'

export function GeminiBalanceChip({ variant = 'chip' }: { variant?: 'chip' | 'row' } = {}) {
  const t = useT()
  const balance = useGeminiApiBalance()
  const notify = useStore((s) => s.notify)
  const [open, setOpen] = useState(false)
  const [usdText, setUsdText] = useState('')
  const [saving, setSaving] = useState(false)
  const tz = useUserTimeZone()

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
  const warn = exhausted || uncertainCalls > 0 || (configured && usd < 0)
  const cls = variant === 'row' ? `quota-pop-balance${warn ? ' warn' : ''}` : `quota-balance estimate${warn ? ' warn' : ''}`

  const usdVal = Number.parseFloat(usdText)
  const save = async () => {
    if (!Number.isFinite(usdVal) || usdVal < 0 || saving) return
    setSaving(true)
    try {
      await putGeminiApiBalanceAnchor(usdVal)
      await reloadGeminiApiBalance()
      notify('info', t('已用 Gemini 餘額 ${usd} 校正', { usd: usdVal.toFixed(2) }))
      setOpen(false)
      setUsdText('')
    } catch (err) {
      notify('error', err instanceof Error ? err.message : String(err))
    } finally {
      setSaving(false)
    }
  }

  return (
    <>
      <button
        type="button"
        className={cls}
        data-k={variant === 'row' ? 'gemini-balance-row' : 'gemini-balance'}
        title={title}
        aria-label={configured || exhausted ? undefined : t('設定 Gemini 餘額')}
        onClick={() => setOpen(true)}
      >
        <KindGlyph kind="agy" label={t('Gemini API 餘額')} />
        <span className={variant === 'row' ? 'quota-pop-balance-v' : 'quota-balance-v'}>
          {exhausted ? t('Gemini 餘額用完') : configured ? `$${usd.toFixed(1)}` : variant === 'row' ? t('設定 Gemini 餘額') : t('設定')}
        </span>
      </button>
      <Modal open={open} title={t('Gemini API 餘額')} width={420} onClose={() => setOpen(false)}>
        <div className="quota-balance-dialog" data-k="gemini-balance-dialog">
          {exhausted ? (
            <p className="hint warn">
              {t('Gemini 帳戶沒有餘額了，請儲值後再試。')}
              {balance.credit_exhausted_since
                ? ` ${t('偵測到用完的時間：{at}', { at: new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short', timeZone: tz }).format(new Date(balance.credit_exhausted_since)) })}`
                : ''}{' '}
              <a href="https://aistudio.google.com/billing" target="_blank" rel="noreferrer">
                {t('前往 AI Studio 帳單頁儲值')}
              </a>
            </p>
          ) : null}
          {configured ? (
            <p className="hint">{t('目前餘額：{usd}', { usd: `$${usd.toFixed(2)}` })}</p>
          ) : (
            <p className="hint">{t('還沒設定餘額錨點。輸入 Gemini 帳戶目前的可用餘額，之後以本機花費往下扣。')}</p>
          )}
          <p className="hint">{t('Gemini 沒有餘額查詢端點，這裡是依錨點與本機記錄的花費估算；儲值只能靠校正。')}</p>
          {uncertainCalls > 0 ? <p className="hint warn">{t('另有 {count} 次呼叫的花費不明（未知模型，沒有計價），顯示的餘額是高估。', { count: uncertainCalls })}</p> : null}
          <label className="field">
            <span>{t('以 Gemini 目前餘額校正（美元）')}</span>
            <input
              type="number"
              step="0.01"
              min="0"
              autoFocus
              value={usdText}
              placeholder={t('例如 20.00')}
              onChange={(e) => setUsdText(e.target.value)}
              onKeyDown={(e) => { if (e.key === 'Enter') void save() }}
            />
          </label>
          <div className="form-actions">
            <button type="button" className="btn primary" data-k="gemini-anchor-save" disabled={!Number.isFinite(usdVal) || usdVal < 0 || saving} onClick={() => void save()}>
              {t('校正')}
            </button>
          </div>
        </div>
      </Modal>
    </>
  )
}
