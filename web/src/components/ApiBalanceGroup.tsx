import { useState } from 'react'
import { BalanceQuotaChip } from './BalanceQuotaChip'
import { useClaudeBalanceView, useClaudeBalanceVisible, useGeminiBalanceVisible, useOpenAiBalanceVisible } from './balanceHooks'
import { OpenAiBalanceChip } from './OpenAiBalanceChip'
import { GeminiBalanceChip } from './GeminiBalanceChip'
import { MuseClaudeChip } from './MuseClaudeChip'
import { formatSpent } from '../lib/museSpent'
import { Modal } from './Modal'
import { museChipVisible, useMuseApiSettings } from '../lib/museChip'
import { useLang, useT } from '../lib/i18n'
import { openAiBalanceView } from '../api/openaiApiBalance'
import { useOpenAiApiBalance } from '../hooks/useOpenAiApiBalance'
import { useGeminiApiBalance } from '../hooks/useGeminiApiBalance'
import { useUserTimeZone } from '../lib/userTime'

export function ApiBalanceGroup() {
  const t = useT()
  const lang = useLang()
  const [open, setOpen] = useState(false)
  const claude = useClaudeBalanceVisible()
  const openai = useOpenAiBalanceVisible()
  const gemini = useGeminiBalanceVisible()
  const museSettings = useMuseApiSettings()
  const muse = museChipVisible(museSettings, 'cell')
  const { view: claudeView } = useClaudeBalanceView()
  const openaiBalance = useOpenAiApiBalance()
  const geminiBalance = useGeminiApiBalance()
  const tz = useUserTimeZone()
  const count = Number(claude) + Number(openai) + Number(gemini) + Number(muse)
  if (count === 0) return null
  const items: string[] = []
  if (claude && claudeView.usd !== undefined) {
    const exact = claudeView.source === 'console'
    items.push(`Claude ${!exact && claudeView.usd < 0 ? t('需校正') : `$${claudeView.usd.toFixed(1)}`}`)
  }
  if (openai && openaiBalance) {
    const view = openAiBalanceView(openaiBalance, new Date(), tz)
    const configured = openaiBalance.configured || view.source === 'console'
    const usd = view.usd ?? 0
    items.push(`OpenAI ${openaiBalance.credit_exhausted === true ? '$0.0' : configured ? `$${usd.toFixed(1)}` : t('設定')}`)
  }
  if (gemini && geminiBalance) {
    items.push(`Gemini ${geminiBalance.credit_exhausted === true ? '$0.0' : geminiBalance.configured ? `$${(geminiBalance.remaining_usd ?? 0).toFixed(1)}` : t('設定')}`)
  }
  let museStopped = false
  if (muse && museSettings) {
    const amount = museSettings.spent_microusd === null ? '—' : formatSpent(museSettings.spent_microusd)
    const stopAt = Date.parse(museSettings.stop_at)
    museStopped = museSettings.auto_stop && !Number.isNaN(stopAt) && stopAt <= Date.now()
    items.push(`Muse ${amount}${museStopped ? ` · ${t('已自動停止')}` : ''}`)
  }
  const label = t('API 餘額：{list}，點一下看明細', { list: items.join(lang === 'en' ? ', ' : '、') })
  return (
    <>
      <button type="button" className="quota-api-group" data-k="quota-api-group" data-count={count} aria-label={label} title={label} onClick={() => setOpen(true)}>
        {claude ? <BalanceQuotaChip variant="cell" /> : null}
        {openai ? <OpenAiBalanceChip variant="cell" /> : null}
        {gemini ? <GeminiBalanceChip variant="cell" /> : null}
        {muse ? <MuseClaudeChip variant="cell" settings={museSettings} /> : null}
      </button>
      <Modal open={open} title={t('API 餘額')} width={340} onClose={() => setOpen(false)}>
        <div className="quota-api-sheet">
          {claude ? <BalanceQuotaChip variant="row" /> : null}
          {openai ? <OpenAiBalanceChip variant="row" /> : null}
          {gemini ? <GeminiBalanceChip variant="row" /> : null}
          {muse ? <MuseClaudeChip variant="row" stoppedAction settings={museSettings} /> : null}
        </div>
      </Modal>
    </>
  )
}
