import { BalanceQuotaChip } from './BalanceQuotaChip'
import { useClaudeBalanceVisible, useGeminiBalanceVisible, useOpenAiBalanceVisible } from './balanceHooks'
import { OpenAiBalanceChip } from './OpenAiBalanceChip'
import { GeminiBalanceChip } from './GeminiBalanceChip'
import { MuseClaudeChip } from './MuseClaudeChip'
import { museChipVisible, useMuseApiSettings } from '../lib/museChip'

export function ApiBalanceGroup() {
  const claude = useClaudeBalanceVisible()
  const openai = useOpenAiBalanceVisible()
  const gemini = useGeminiBalanceVisible()
  const museSettings = useMuseApiSettings()
  const muse = museChipVisible(museSettings)
  const count = Number(claude) + Number(openai) + Number(gemini) + Number(muse)
  if (count === 0) return null
  return (
    <div className="quota-api-group" data-k="quota-api-group" data-count={count}>
      {claude ? <BalanceQuotaChip /> : null}
      {openai ? <OpenAiBalanceChip /> : null}
      {gemini ? <GeminiBalanceChip /> : null}
      {muse ? <MuseClaudeChip settings={museSettings} /> : null}
    </div>
  )
}
