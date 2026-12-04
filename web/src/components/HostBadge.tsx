import { useT } from '../lib/i18n'

export function HostBadge({ host, connected }: { host: string; connected: boolean }) {
  const t = useT()
  if (!host || host === 'local') return null
  return (
    <span
      className={`host-badge${connected ? '' : ' down'}`}
      title={connected ? t('遠端主機 {host}（已連線）', { host }) : t('遠端主機 {host}（未連線）', { host })}
    >
      @{host}
      {connected ? null : t(' 離線')}
    </span>
  )
}
