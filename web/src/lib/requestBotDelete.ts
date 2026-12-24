import { listSchedules } from '../api/schedules'
import type { Bot } from '../api/types'
import { useStore } from '../store/store'

export function requestBotDelete(bot: Bot, openConfirm: () => void): void {
  if (bot.role !== 'executor' || !bot.project_id) {
    openConfirm()
    return
  }
  void listSchedules(bot.project_id).then((rows) => {
    if (rows.some((s) => s.bot_id === bot.id)) openConfirm()
    else void useStore.getState().removeBot(bot.id)
  }).catch(() => openConfirm())
}
