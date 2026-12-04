import { AGY_DEFAULT_IDENTITY, isBuiltinDefaultIdentity } from '../lib/defaultIdentity'
import type { BotKind } from '../api/types'
import { useT } from '../lib/i18n'
import './identityBadge.css'

export function IdentityBadge({
  name,
  showDefault,
  kind,
  unknown,
}: {
  name: string | null
  showDefault?: boolean
  kind?: BotKind
  unknown?: boolean
}) {
  const t = useT()
  if (unknown) {
    return (
      <span className="identity-badge is-unknown" title={t('身份：未知（這個 Run 沒有記錄啟動身份）')}>
        {t('未知')}
      </span>
    )
  }
  if (kind === 'agy' && (name ? isBuiltinDefaultIdentity(kind, name) : showDefault)) {
    return (
      <span className="identity-badge" title={t('身份：ag0（agy 預設帳號）')}>
        {AGY_DEFAULT_IDENTITY}
      </span>
    )
  }
  if (!name) {
    if (!showDefault) return null
    if (kind && kind !== 'claude') {
      return (
        <span className="identity-badge is-default" title={t('身份：不指定（本機預設）')}>
          {t('預設')}
        </span>
      )
    }
    return (
      <span className="identity-badge" title={t('身份：不指定（本機預設 cc0）')}>
        cc0
      </span>
    )
  }
  return (
    <span className="identity-badge" title={t('身份：{name}', { name })}>
      {name}
    </span>
  )
}
