import './cacheClock.css'
import { useCacheInput } from '../hooks/useCacheInput'
import { cacheLabel, cacheView, contextFallback, type CostStatus } from '../lib/composerCost'
import { t, useT } from '../lib/i18n'

export function StatusCache({ botId, status, context = true }: { botId: string; status: CostStatus | null; context?: boolean }) {
  useT()
  const input = useCacheInput(botId)
  const ctx = context ? contextFallback({ ...input, status }) : null
  const view = cacheView(input)
  if (!ctx && !view) return null
  return (
    <>
      {ctx ? (
        <span className="sl-item" data-k="context" title={ctx.title ?? undefined}>
          <span className="sl-k">context</span>
          <span className="sl-v">{ctx.text}</span>
        </span>
      ) : null}
      {view ? (
        <span className={`sl-item${view.state === 'api' ? ' cache-api' : ''}`} data-k={t('快取')} title={view.approx ? t('依 codex 的 rollout 推估，實際以 API 為準') : undefined}>
          <span className="sl-k">{t('快取')}</span>
          <span className="sl-v">{cacheLabel(view)}</span>
        </span>
      ) : null}
    </>
  )
}
