import { useEffect, useState } from 'react'
import { listSchedules, rebindSchedules, type Schedule } from '../api/schedules'
import type { Bot } from '../api/types'
import { useT } from '../lib/i18n'
import { useStore } from '../store/store'
import { ConfirmDialog } from './ConfirmDialog'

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

export function BotDeleteDialog({ botId, open, onClose }: { botId: string; open: boolean; onClose: () => void }) {
  const t = useT()
  const bot = useStore((s) => s.bots.find((b) => b.id === botId))
  const projectBots = useStore((s) => s.bots)
  const project = useStore((s) => s.projects.find((p) => p.id === bot?.project_id))
  const removeBot = useStore((s) => s.removeBot)
  const notify = useStore((s) => s.notify)
  const [schedules, setSchedules] = useState<Schedule[] | null>(null)
  const [scheduleError, setScheduleError] = useState(false)
  const [target, setTarget] = useState('')
  const [busy, setBusy] = useState(false)
  useEffect(() => {
    if (!open) return
    let active = true
    setSchedules(null)
    setScheduleError(false)
    setTarget('')
    if (!bot?.project_id) { setSchedules([]); return }
    void listSchedules(bot.project_id).then((rows) => {
      if (active) setSchedules(rows.filter((s) => s.bot_id === botId))
    }).catch(() => { if (active) setScheduleError(true) })
    return () => { active = false }
  }, [open, bot?.project_id, botId])
  if (!bot) return null
  return (
    <ConfirmDialog
      open={open}
      title={t('刪除 Bot')}
      body={
        <>
          {t.x('確定刪除 {bot}{project}？會停止並關閉它的終端 pane，設定從 config.toml 移除；對話紀錄會保留。', { bot: <strong>{bot.name}</strong>, project: project ? t.x('（專案 {name}）', { name: <strong>{project.label}</strong> }) : '' })}
          {scheduleError && <p role="alert">{t('無法載入排程，請關閉後重試。')}</p>}
          {schedules === null && !scheduleError && <p>{t('載入排程中…')}</p>}
          {schedules && schedules.length > 0 && <div>
            <p>{t('此 Bot 綁定的排程：')}</p>
            <ul>{schedules.map((s) => <li key={s.id}>{s.name}</li>)}</ul>
            <label>{t('刪除前改綁到 Bot（選填）')}
              <select value={target} onChange={(e) => setTarget(e.target.value)}>
                <option value="">{t('不改綁')}</option>
                {projectBots.filter((b) => b.id !== botId && b.project_id === bot.project_id && b.managed_by === 'user' && !b.parent_bot_id && !b.share_profile).map((b) => <option key={b.id} value={b.id}>{b.name}</option>)}
              </select>
            </label>
            {!target && <p>{t('未改綁的排程將需要重新指定 Bot。')}</p>}
          </div>}
        </>
      }
      confirmLabel={t('刪除')}
      danger
      width={360}
      confirmDisabled={schedules === null || scheduleError || busy}
      onCancel={() => { if (!busy) onClose() }}
      onConfirm={() => {
        if (busy || !schedules) return
        setBusy(true)
        void (async () => {
          try {
            if (target && bot.project_id) await rebindSchedules(bot.project_id, schedules.map((s) => s.id), target)
            onClose()
            await removeBot(botId)
          } catch (e) { notify('error', String(e)) }
          finally { setBusy(false) }
        })()
      }}
    />
  )
}
