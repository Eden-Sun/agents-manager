import { coldChipShort, coldChipText } from '../lib/composerCost'
import { resumeCacheChip } from '../lib/resumeCache'
import { useCostHint } from '../hooks/useCostHint'
import './composerCostHint.css'

export function ComposerCostHint({ botId, chip = false, short = false }: { botId: string; chip?: boolean; short?: boolean }) {
  const { input, view, resumed, text } = useCostHint(botId)
  if (!text) return null
  if (chip) {
    const label = resumed ? (resumeCacheChip(input.resumeCache, input.working) ?? resumed) : short ? (coldChipShort(view) ?? text) : input.kind === 'claude-api' ? text : (coldChipText(view) ?? text)
    return (
      <span className="composer-cost-chip" role="status" title={text}>
        <span>{label}</span>
      </span>
    )
  }
  return (
    <div className="composer-cost cold" role="status" title={text}>
      <span>{text}</span>
    </div>
  )
}
