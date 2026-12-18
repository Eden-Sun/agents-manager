import { apiColdWarning, cacheView, coldChipShort, coldChipText, coldWarning } from '../lib/composerCost'
import { resumeCacheChip, resumeCacheWarning } from '../lib/resumeCache'
import { useCacheInput } from '../hooks/useCacheInput'
import { useStore } from '../store/store'
import { CompactButton } from './CompactButton'
import './composerCostHint.css'

export function ComposerCostHint({ botId, chip = false, short = false }: { botId: string; chip?: boolean; short?: boolean }) {
  const input = useCacheInput(botId)
  const fast = useStore((s) => s.bots.find((b) => b.id === botId)?.fast ?? false)
  const view = cacheView(input)
  const resumed = resumeCacheWarning(input.resumeCache, input.working)
  const text = resumed ?? (input.kind === 'openai-api' ? null : input.kind === 'claude-api' ? apiColdWarning(view, input.model, input.ttlSecs, fast, input.apiLastTokens) : coldWarning(view))
  if (!text) return null
  const showCompact = Boolean(view && view.state === 'hot' && view.mins !== null && view.mins <= 2)
  if (chip) {
    const label = resumed ? (resumeCacheChip(input.resumeCache, input.working) ?? resumed) : short ? (coldChipShort(view) ?? text) : input.kind === 'claude-api' ? text : (coldChipText(view) ?? text)
    return (
      <span className="composer-cost-chip" role="status" title={text}>
        <span>{label}</span>
        {showCompact ? <CompactButton botId={botId} /> : null}
      </span>
    )
  }
  return (
    <div className="composer-cost cold" role="status" title={text}>
      <span>{text}</span>
      {showCompact ? <CompactButton botId={botId} /> : null}
    </div>
  )
}
