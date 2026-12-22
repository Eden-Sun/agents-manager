import { quotaKey } from '../api/types'
import { useTurboModeSync } from '../hooks/useTurboModeSync'
import { openEnvTab } from '../lib/envTabs'
import { useT } from '../lib/i18n'
import { turboAccountBots, turboGlobalMark } from '../lib/turboMarks'
import { quotaBaseKey } from '../store/quotaLookup'
import { projectHostName, useStore } from '../store/store'
import { useTurboMode, useTurboOn } from '../store/turboMode'
import './turboMode.css'

function TurboBolt() {
  return (
    <svg className="turbo-bolt" viewBox="0 0 10 14" width="0.75em" height="1em" aria-hidden="true">
      <path d="M6.2.6 1 8h3.2L3.4 13.4 9 5.6H5.6L6.2.6Z" />
    </svg>
  )
}

export function TurboGlobal() {
  useTurboModeSync()
  return useTurboOn() ? <div className="turbo-accent" aria-hidden="true" /> : null
}

export function TurboPill({ short = false, beforeOpen }: { short?: boolean; beforeOpen?: () => void }) {
  const t = useT()
  const mark = turboGlobalMark(useTurboMode((s) => s.settings))
  if (!mark) return null
  const title =
    mark.kind === 'on'
      ? t('極速模式開啟中：已切換 {switched} 顆、等待中 {waiting} 顆。點一下開啟設定', { switched: mark.switched, waiting: mark.waiting })
      : t('極速模式已關：還有 {n} 顆等著換回原本的模型。點一下開啟設定', { n: mark.waiting })
  const brief = t('極速')
  const full = t('極速模式')
  const rest = !short && full.startsWith(brief) ? full.slice(brief.length) : ''
  return (
    <button
      type="button"
      className={`turbo-pill ${mark.kind}`}
      title={title}
      aria-label={title}
      onClick={() => {
        beforeOpen?.()
        openEnvTab('identities')
      }}
    >
      <TurboBolt />
      {mark.kind === 'returning' ? (
        <span className="turbo-pill-text">{t('換回中 {n}', { n: mark.waiting })}</span>
      ) : (
        <span className="turbo-pill-text">
          <span>{short || rest ? brief : full}</span>
          {rest ? <span>{rest}</span> : null}
        </span>
      )}
    </button>
  )
}

export function TurboEnvMark() {
  const t = useT()
  if (!useTurboOn()) return null
  return (
    <span className="turbo-chip" title={t('極速模式開啟中')}>
      {t('極速')}
    </span>
  )
}

export function TurboFableMark({ host, entryKey }: { host: string; entryKey: string }) {
  const t = useT()
  const n = useStore((s) =>
    turboAccountBots(
      s.bots,
      (b) => projectHostName(s, b.project_id) === host && quotaKey(host, quotaBaseKey(s.quota, host, 'claude', b.identity ?? null, s.identities)) === entryKey,
    ),
  )
  if (n === 0) return null
  return (
    <span className="turbo-chip" title={t('極速模式：這個帳號有 {n} 顆 bot 用 Fable', { n })}>
      {t('極速')}
    </span>
  )
}
