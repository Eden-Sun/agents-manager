import { t } from './i18n'
import { withProjectInitial } from './projectLabel'

export function relaySource(input: {
  fromId: string
  fromName: string
  toName: string
  unverified: boolean
  cluster?: string | null
  fromIsAssignee?: boolean
  toIsAssignee?: boolean
  projects?: { fromLabel: string; toLabel: string } | null
}): { text: string; title: string; daemon: boolean } {
  const { fromId, fromName, unverified, cluster } = input
  if (fromId === 'daemon') {
    return { text: t('daemon 自動觸發'), title: t('daemon 自動觸發的訊息（排程／自動化，不是人送的）'), daemon: true }
  }
  const tag = (name: string, on?: boolean) => (cluster && on && name ? t('{name}（{cluster} 群集）', { name, cluster }) : name)
  const projects = input.projects
  const from = tag(projects ? withProjectInitial(fromName || fromId, projects.fromLabel) : fromName || fromId, input.fromIsAssignee)
  const toName = tag(projects ? withProjectInitial(input.toName, projects.toLabel) : input.toName, input.toIsAssignee)
  const text = unverified
    ? toName
      ? t('{from} → {to}（未驗證）', { from, to: toName })
      : t('{from}（未驗證）', { from })
    : toName
      ? t('{from} → {to}', { from, to: toName })
      : from
  const base = unverified
    ? t('寄件端自稱是這顆 bot，但沒有帶它自己的 bot token 證明（不是你送的；來源未驗證）')
    : t('由其他 agent 代為交辦的訊息（不是你送的）')
  const title = projects ? `${base}\n${t('{from} → {to}', { from: projects.fromLabel, to: projects.toLabel })}` : base
  return { text, title, daemon: false }
}

export function relayProjectLabels(
  fromProjectId: string | null | undefined,
  toProjectId: string | null | undefined,
  projects: readonly { id: string; label: string }[],
): { cross: boolean; fromLabel: string; toLabel: string } {
  const label = (id: string) => projects.find((p) => p.id === id)?.label ?? ''
  if (!fromProjectId || !toProjectId || fromProjectId === toProjectId) return { cross: false, fromLabel: '', toLabel: '' }
  const fromLabel = label(fromProjectId)
  const toLabel = label(toProjectId)
  return { cross: !!fromLabel && !!toLabel, fromLabel, toLabel }
}
