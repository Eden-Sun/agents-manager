import { apiColdWarning, apiRewriteUsd, cacheView, coldWarning } from '../lib/composerCost'
import { resumeCacheWarning } from '../lib/resumeCache'
import { useStore } from '../store/store'
import { useCacheInput } from './useCacheInput'

export function useCostHint(botId: string) {
  const input = useCacheInput(botId)
  const fast = useStore((s) => s.bots.find((b) => b.id === botId)?.fast ?? false)
  const view = cacheView(input)
  const resumed = resumeCacheWarning(input.resumeCache, input.working)
  const text = resumed ?? (input.kind === 'openai-api' ? null : input.kind === 'claude-api' ? apiColdWarning(view, input.model, input.ttlSecs, fast, input.apiLastTokens) : coldWarning(view))
  const billed = input.kind === 'claude-api' && view?.state === 'cold' && view.rewriteTokens !== null ? apiRewriteUsd(view.rewriteTokens, input.model, input.ttlSecs, fast) : null
  return { input, view: billed === null ? view : { ...view!, coldUsd: billed, billed: true }, resumed, text }
}
