import { useEffect, useRef, useState } from 'react'
import { putClaudeApiBalanceAnchor } from '../api/claudeApiBalance'
import { openAiBalanceView, putOpenAiApiBalanceAnchor } from '../api/openaiApiBalance'
import { putGeminiApiBalanceAnchor } from '../api/geminiApiBalance'
import { reloadClaudeApiBalance } from '../hooks/useClaudeApiBalance'
import { reloadOpenAiApiBalance, useOpenAiApiBalance } from '../hooks/useOpenAiApiBalance'
import { reloadGeminiApiBalance, useGeminiApiBalance } from '../hooks/useGeminiApiBalance'
import { useT } from '../lib/i18n'
import { useStore } from '../store/store'
import { anchorAge, balanceTooltipLines, openAiConsoleTooltipLines } from './balanceTooltip'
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
  const { balance: claudeBalance, view: claudeView } = useClaudeBalanceView()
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
  const claudeStale = claudeVisible && claudeView.source !== 'console' && (claudeView.usd ?? 0) < 0
  const claudeLines = claudeVisible ? balanceTooltipLines(claudeBalance, claudeView, t) : []
  const openaiView = openaiVisible && openaiBalance ? openAiBalanceView(openaiBalance, new Date(), tz) : null
  const openaiExact = openaiView?.source === 'console'
  const openaiUncertain = openaiVisible && openaiBalance && !openaiExact ? openaiBalance.uncertain_usd ?? 0 : 0
  const openaiUncertainCalls = openaiVisible && openaiBalance && !openaiExact ? openaiBalance.uncertain_calls ?? 0 : 0
  const openaiLines = openaiVisible && openaiBalance && openaiView ? openAiConsoleTooltipLines(openaiBalance, openaiView, t) : []
  const geminiUncertainCalls = geminiVisible && geminiBalance ? geminiBalance.uncertain_calls ?? 0 : 0
  const exhaustedAt = (since: string | undefined) => (since ? new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short', timeZone: tz }).format(new Date(since)) : '')

  return (
    <Modal open={open} title={t('API 餘額')} width={460} onClose={onClose}>
      <div className="quota-balance-dialog" data-k="api-balances-dialog">
        {claudeVisible ? (
          <section className="api-balances-section" data-k="api-balances-anthropic">
            <div className="api-balances-head">
              <KindGlyph kind="claude" label={t('Claude 餘額')} />
              <span>{t('Anthropic API 餘額')}</span>
            </div>
            {claudeStale ? (
              <p className="hint warn" data-k="api-balances-anthropic-stale-note">
                {t('估算出來是負的（{usd}）：從錨點以來官方記到的花費已經超過錨點金額，表示期間有儲值或贈送額度。請用 Console 目前餘額校正。', { usd: `$${(claudeView.usd ?? 0).toFixed(2)}` })}
              </p>
            ) : null}
            {claudeLines.map((l) => (
              <p key={l} className="hint">{l}</p>
            ))}
            <label className="field">
              <span>{t('以 Console 目前餘額校正（美元）')}</span>
              <input
                ref={anthropicInput}
                type="number"
                step="0.01"
                min="0"
                data-k="api-balances-anthropic-input"
                value={anthropicText}
                placeholder={t('例如 65.67')}
                onChange={(e) => setAnthropicText(e.target.value)}
                onKeyDown={(e) => { if (e.key === 'Enter') void save('anthropic', anthropicText) }}
              />
            </label>
            <p className="hint" data-k="api-balances-anthropic-anchor-age">
              {claudeBalance?.anchor ? t('距上次校正：{age}', { age: anchorAge(claudeBalance.anchor.at, new Date(), t) }) : t('還沒校正過')}
            </p>
            <div className="form-actions">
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
            </div>
            {openaiBalance.credit_exhausted === true ? (
              <p className="hint warn" data-k="api-balances-openai-exhausted-note">
                {t('OpenAI 帳戶沒有餘額了，請儲值後再試。')}
                {openaiBalance.credit_exhausted_since
                  ? ` ${t('偵測到用完的時間：{at}', { at: exhaustedAt(openaiBalance.credit_exhausted_since) })}`
                  : ''}{' '}
                <a href="https://platform.openai.com/settings/organization/billing/" target="_blank" rel="noreferrer">
                  {t('前往 OpenAI 帳單頁儲值')}
                </a>
              </p>
            ) : null}
            {openaiLines.map((l) => (
              <p key={l} className={`hint${openaiView.loggedOut ? ' warn' : ''}`}>{l}</p>
            ))}
            {openaiBalance.configured || openaiExact ? (
              <p className="hint">{t('目前餘額：{usd}', { usd: `$${(openaiView.usd ?? 0).toFixed(2)}` })}</p>
            ) : (
              <p className="hint">{t('還沒設定餘額錨點。輸入 OpenAI 帳戶目前的可用餘額，之後以本機花費往下扣。')}</p>
            )}
            {openaiUncertainCalls > 0 ? <p className="hint warn">{t('另有 {count} 筆金額不明的呼叫（未計入估算），顯示的餘額是高估。', { count: openaiUncertainCalls })}</p> : null}
            {openaiUncertain > 0 ? <p className="hint warn">{t('另有結果不明的請求最多 ${unk}（以預留上限計）', { unk: openaiUncertain.toFixed(2) })}</p> : null}
            {openaiExact ? null : <p className="hint">{t('OpenAI 沒有餘額查詢端點，儲值與贈送額度只能靠校正。')}</p>}
            <label className="field">
              <span>{t('以 OpenAI 目前餘額校正（美元）')}</span>
              <input
                ref={openaiInput}
                type="number"
                step="0.01"
                min="0"
                data-k="api-balances-openai-input"
                value={openaiText}
                placeholder={t('例如 20.00')}
                onChange={(e) => setOpenaiText(e.target.value)}
                onKeyDown={(e) => { if (e.key === 'Enter') void save('openai', openaiText) }}
              />
            </label>
            <div className="form-actions">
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
            </div>
            {geminiBalance.credit_exhausted === true ? (
              <p className="hint warn" data-k="api-balances-gemini-exhausted-note">
                {t('Gemini 帳戶沒有餘額了，請儲值後再試。')}
                {geminiBalance.credit_exhausted_since
                  ? ` ${t('偵測到用完的時間：{at}', { at: exhaustedAt(geminiBalance.credit_exhausted_since) })}`
                  : ''}{' '}
                <a href="https://aistudio.google.com/billing" target="_blank" rel="noreferrer">
                  {t('前往 AI Studio 帳單頁儲值')}
                </a>
              </p>
            ) : null}
            {geminiBalance.configured ? (
              <p className="hint">{t('目前餘額：{usd}', { usd: `$${(geminiBalance.remaining_usd ?? 0).toFixed(2)}` })}</p>
            ) : (
              <p className="hint">{t('還沒設定餘額錨點。輸入 Gemini 帳戶目前的可用餘額，之後以本機花費往下扣。')}</p>
            )}
            <p className="hint">{t('Gemini 沒有餘額查詢端點，這裡是依錨點與本機記錄的花費估算；儲值只能靠校正。')}</p>
            {geminiUncertainCalls > 0 ? <p className="hint warn">{t('另有 {count} 次呼叫的花費不明（未知模型，沒有計價），顯示的餘額是高估。', { count: geminiUncertainCalls })}</p> : null}
            <label className="field">
              <span>{t('以 Gemini 目前餘額校正（美元）')}</span>
              <input
                ref={geminiInput}
                type="number"
                step="0.01"
                min="0"
                data-k="api-balances-gemini-input"
                value={geminiText}
                placeholder={t('例如 20.00')}
                onChange={(e) => setGeminiText(e.target.value)}
                onKeyDown={(e) => { if (e.key === 'Enter') void save('gemini', geminiText) }}
              />
            </label>
            <div className="form-actions">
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
