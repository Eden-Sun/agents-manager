import { BalanceQuotaChip } from './BalanceQuotaChip'
import { useClaudeBalanceVisible, useGeminiBalanceVisible, useOpenAiBalanceVisible } from './balanceHooks'
import { OpenAiBalanceChip } from './OpenAiBalanceChip'
import { GeminiBalanceChip } from './GeminiBalanceChip'

export function ApiBalanceGroup() {
  const claude = useClaudeBalanceVisible()
  const openai = useOpenAiBalanceVisible()
  const gemini = useGeminiBalanceVisible()
  if (!claude && !openai && !gemini) return null
  return (
    <div className="quota-api-group" data-k="quota-api-group">
      {claude ? <BalanceQuotaChip /> : null}
      {openai ? <OpenAiBalanceChip /> : null}
      {gemini ? <GeminiBalanceChip /> : null}
    </div>
  )
}
