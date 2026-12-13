import { useEffect, useRef, useState } from 'react'
import { putClaudeApiBalanceAnchor } from '../api/claudeApiBalance'
import { openAiBalanceView, putOpenAiApiBalanceAnchor } from '../api/openaiApiBalance'
import { putGeminiApiBalanceAnchor } from '../api/geminiApiBalance'
import { reloadClaudeApiBalance } from '../hooks/useClaudeApiBalance'
import { reloadOpenAiApiBalance, useOpenAiApiBalance } from '../hooks/useOpenAiApiBalance'
import { reloadGeminiApiBalance, useGeminiApiBalance } from '../hooks/useGeminiApiBalance'
import { useT } from '../lib/i18n'
import { useStore } from '../store/store'
import { useClaudeBalanceView } from './balanceHooks'
import { Modal } from './Modal'
import { KindGlyph } from './KindTag'
import { useUserTimeZone } from '../lib/userTime'
import './balanceQuotaChip.css'

export type ApiBalanceProvider = 'anthropic' | 'openai' | 'gemini'

export function ApiBalancesModal({ open, focusProvider, onClose }: { open: boolean; focusProvider: ApiBalanceProvider; onClose: () => void }) {
  const t = useT()
  const tz = useUserTimeZone()
  const notify = useStore((s) => s.notify)
  const selectBot = useStore((s) => s.selectBot)
  const apiBotId = useStore((s) => s.bots.find((b) => b.kind === 'claude-api')?.id ?? null)
  const { view: claudeView } = useClaudeBalanceView()
  const openaiBalance = useOpenAiApiBalance()
  const geminiBalance = useGeminiApiBalance()
  const [anthropicText, setAnthropicText] = useState('')
  const [openaiText, setOpenaiText] = useState('')
  const [geminiText, setGeminiText] = useState('')
  const [saving, setSaving] = useState<ApiBalanceProvider | null>(null)
  const anthropicInput = useRef<HTMLInputElement>(null)
  const openaiInput = useRef<HTMLInputElement>(null)
  const geminiInput = useRef<HTMLInputElement>(null)

  const claudeVisible = claudeView.usd !== undefined
  const openaiVisible = Boolean(openaiBalance?.enabled)
  const geminiVisible = Boolean(geminiBalance?.enabled)

  useEffect(() => {
    if (!open) return
    const raf = requestAnimationFrame(() => {
      const target = focusProvider === 'openai' ? openaiInput.current : focusProvider === 'gemini' ? geminiInput.current : anthropicInput.current
      ;(target ?? anthropicInput.current ?? openaiInput.current ?? geminiInput.current)?.focus()
    })
    return () => cancelAnimationFrame(raf)
  }, [open, focusProvider])

  const save = async (provider: ApiBalanceProvider, text: string) => {
    const usdVal = Number.parseFloat(text)
    if (!Number.isFinite(usdVal) || usdVal < 0 || saving) return
    setSaving(provider)
    try {
      if (provider === 'anthropic') {
        await putClaudeApiBalanceAnchor(usdVal)
        await reloadClaudeApiBalance()
        notify('info', t('已用 Console 餘額 ${usd} 校正', { usd: usdVal.toFixed(2) }))
        setAnthropicText('')
      } else if (provider === 'openai') {
        await putOpenAiApiBalanceAnchor(usdVal)
        await reloadOpenAiApiBalance()
        notify('info', t('已用 OpenAI 餘額 ${usd} 校正', { usd: usdVal.toFixed(2) }))
        setOpenaiText('')
      } else {
        await putGeminiApiBalanceAnchor(usdVal)
        await reloadGeminiApiBalance()
        notify('info', t('已用 Gemini 餘額 ${usd} 校正', { usd: usdVal.toFixed(2) }))
        setGeminiText('')
      }
      onClose()
    } catch (err) {
      notify('error', err instanceof Error ? err.message : String(err))
    } finally {
      setSaving(null)
    }
  }

  const anthropicUsdVal = Number.parseFloat(anthropicText)
  const openaiUsdVal = Number.parseFloat(openaiText)
  const geminiUsdVal = Number.parseFloat(geminiText)
  const claudeExact = claudeView.source === 'console'
  const claudeStale = claudeVisible && !claudeExact && (claudeView.usd ?? 0) < 0
  const openaiView = openaiVisible && openaiBalance ? openAiBalanceView(openaiBalance, new Date(), tz) : null
  const openaiExact = openaiView?.source === 'console'
  const openaiConfigured = Boolean(openaiBalance?.configured || openaiExact)
  const openaiUncertainCalls = openaiVisible && openaiBalance && !openaiExact ? openaiBalance.uncertain_calls ?? 0 : 0
  const geminiUncertainCalls = geminiVisible && geminiBalance ? geminiBalance.uncertain_calls ?? 0 : 0

  return (
    <Modal open={open} title={t('API 餘額')} width={460} onClose={onClose}>
      <div className="quota-balance-dialog" data-k="api-balances-dialog">
        {claudeVisible ? (
          <section className="api-balances-section" data-k="api-balances-anthropic">
            <div className="api-balances-head">
              <KindGlyph kind="claude" label={t('Claude 餘額')} />
              <span>{t('Anthropic API 餘額')}</span>
              <span className="api-balances-now">{claudeStale ? t('需校正') : `$${(claudeView.usd ?? 0).toFixed(2)}`}</span>
            </div>
            <div className="api-balances-row">
              <input
                ref={anthropicInput}
                type="number"
                step="0.01"
                min="0"
                data-k="api-balances-anthropic-input"
                value={anthropicText}
                placeholder="$"
                onChange={(e) => setAnthropicText(e.target.value)}
                onKeyDown={(e) => { if (e.key === 'Enter') void save('anthropic', anthropicText) }}
              />
              <button type="button" className="btn primary" data-k="api-balances-anthropic-save" disabled={!Number.isFinite(anthropicUsdVal) || anthropicUsdVal < 0 || saving !== null} onClick={() => void save('anthropic', anthropicText)}>
                {t('校正')}
              </button>
              {apiBotId ? (
                <button type="button" className="btn" data-k="goto-api-bot" onClick={() => { onClose(); selectBot(apiBotId) }}>
                  {t('到 claude-api bot')}
                </button>
              ) : null}
            </div>
          </section>
        ) : null}
        {openaiVisible && openaiBalance && openaiView ? (
          <section className="api-balances-section" data-k="api-balances-openai">
            <div className="api-balances-head">
              <KindGlyph kind="codex" label={t('OpenAI API 餘額')} />
              <span>{t('OpenAI API 餘額')}</span>
              <span className="api-balances-now">{openaiBalance.credit_exhausted === true ? t('用完') : openaiConfigured ? `$${(openaiView.usd ?? 0).toFixed(2)}` : t('未設定')}</span>
            </div>
            {openaiBalance.credit_exhausted === true ? (
              <p className="hint warn" data-k="api-balances-openai-exhausted-note">
                <a href="https://platform.openai.com/settings/organization/billing/" target="_blank" rel="noreferrer">
                  {t('前往 OpenAI 帳單頁儲值')}
                </a>
              </p>
            ) : null}
            {openaiUncertainCalls > 0 ? <p className="hint warn" data-k="api-balances-openai-uncertain-note">{t('另有 {count} 筆金額不明', { count: openaiUncertainCalls })}</p> : null}
            <div className="api-balances-row">
              <input
                ref={openaiInput}
                type="number"
                step="0.01"
                min="0"
                data-k="api-balances-openai-input"
                value={openaiText}
                placeholder="$"
                onChange={(e) => setOpenaiText(e.target.value)}
                onKeyDown={(e) => { if (e.key === 'Enter') void save('openai', openaiText) }}
              />
              <button type="button" className="btn primary" data-k="api-balances-openai-save" disabled={!Number.isFinite(openaiUsdVal) || openaiUsdVal < 0 || saving !== null} onClick={() => void save('openai', openaiText)}>
                {t('校正')}
              </button>
            </div>
          </section>
        ) : null}
        {geminiVisible && geminiBalance ? (
          <section className="api-balances-section" data-k="api-balances-gemini">
            <div className="api-balances-head">
              <KindGlyph kind="agy" label={t('Gemini API 餘額')} />
              <span>{t('Gemini API 餘額')}</span>
              <span className="api-balances-now">{geminiBalance.credit_exhausted === true ? t('用完') : geminiBalance.configured ? `$${(geminiBalance.remaining_usd ?? 0).toFixed(2)}` : t('未設定')}</span>
            </div>
            {geminiBalance.credit_exhausted === true ? (
              <p className="hint warn" data-k="api-balances-gemini-exhausted-note">
                <a href="https://aistudio.google.com/billing" target="_blank" rel="noreferrer">
                  {t('前往 AI Studio 帳單頁儲值')}
                </a>
              </p>
            ) : null}
            {geminiUncertainCalls > 0 ? <p className="hint warn" data-k="api-balances-gemini-uncertain-note">{t('另有 {count} 次呼叫花費不明', { count: geminiUncertainCalls })}</p> : null}
            <div className="api-balances-row">
              <input
                ref={geminiInput}
                type="number"
                step="0.01"
                min="0"
                data-k="api-balances-gemini-input"
                value={geminiText}
                placeholder="$"
                onChange={(e) => setGeminiText(e.target.value)}
                onKeyDown={(e) => { if (e.key === 'Enter') void save('gemini', geminiText) }}
              />
              <button type="button" className="btn primary" data-k="api-balances-gemini-save" disabled={!Number.isFinite(geminiUsdVal) || geminiUsdVal < 0 || saving !== null} onClick={() => void save('gemini', geminiText)}>
                {t('校正')}
              </button>
            </div>
          </section>
        ) : null}
      </div>
    </Modal>
  )
}
