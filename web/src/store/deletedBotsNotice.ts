import { t } from '../lib/i18n'
import type { StoreState } from './store'

export interface DeletedBot {
  id: string
  name: string
}

let pending: { id: number; bots: DeletedBot[] } | null = null

export function notifyDeletedBots(get: () => StoreState, deleted: readonly DeletedBot[]): void {
  if (deleted.length === 0) return
  const state = get()
  const alive = pending !== null && state.notices.some((n) => n.id === pending!.id)
  const bots = alive ? [...pending!.bots] : []
  for (const b of deleted) if (!bots.some((x) => x.id === b.id)) bots.push(b)
  if (alive) state.dismiss(pending!.id)
  const only = bots.length === 1 ? bots[0] : null
  const id = state.notify('info', only ? t('已刪除 {name}', { name: only.name }) : t('已刪除 {n} 顆 bot', { n: bots.length }), {
    label: only ? t('復原') : t('全部復原'),
    run: async () => {
      const ok = await Promise.all(bots.map((b) => get().restoreBot(b.id)))
      const first = bots.find((_, i) => ok[i])
      if (first) get().selectBot(first.id)
    },
  })
  pending = { id, bots }
}

export function inOrder(ids: readonly string[], deleted: readonly DeletedBot[]): DeletedBot[] {
  return [...deleted].sort((a, b) => ids.indexOf(a.id) - ids.indexOf(b.id))
}
