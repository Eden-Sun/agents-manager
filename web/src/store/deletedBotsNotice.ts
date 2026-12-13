import { t } from '../lib/i18n'
import type { StoreState } from './store'

export interface DeletedBot {
  id: string
  name: string
}

export function notifyDeletedBots(get: () => StoreState, deleted: readonly DeletedBot[]): void {
  if (deleted.length === 0) return
  const only = deleted.length === 1 ? deleted[0] : null
  get().notify('info', only ? t('已刪除 {name}', { name: only.name }) : t('已刪除 {n} 顆 bot', { n: deleted.length }), {
    label: only ? t('復原') : t('全部復原'),
    run: async () => {
      const ok = await Promise.all(deleted.map((b) => get().restoreBot(b.id)))
      const first = deleted.find((_, i) => ok[i])
      if (first) get().selectBot(first.id)
    },
  })
}

export function inOrder(ids: readonly string[], deleted: readonly DeletedBot[]): DeletedBot[] {
  return [...deleted].sort((a, b) => ids.indexOf(a.id) - ids.indexOf(b.id))
}
