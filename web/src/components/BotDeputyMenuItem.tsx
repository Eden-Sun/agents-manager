import type { Bot } from '../api/types'
import { deputyMenuAction } from '../lib/deputyMenu'
import { useT } from '../lib/i18n'
import { useStore } from '../store/store'

export function BotDeputyMenuItem({ bot }: { bot: Bot }) {
  const t = useT()
  const project = useStore((s) => s.projects.find((p) => p.id === bot.project_id))
  const action = deputyMenuAction(bot, project)
  const replacedName = useStore((s) => (action?.replacesBotId ? s.bots.find((b) => b.id === action.replacesBotId)?.name : undefined))
  if (!action || !project) return null
  const clear = action.kind === 'clear'

  const apply = () => {
    const { patchProject, notify } = useStore.getState()
    void patchProject(project.id, action.patch).then((ok) => {
      if (ok) notify('info', clear ? t('{name} 不再是副管理者', { name: bot.name }) : t('{name} 已設為副管理者', { name: bot.name }))
    })
  }

  const title = clear
    ? t('取消後，管理者回合中排隊的請求不再改送副管理者')
    : action.replacesBotId
      ? t('一個專案只有一位副管理者：會取代目前的 {name}', { name: replacedName ?? action.replacesBotId })
      : t('管理者回合中太久時，由這位專家代收排隊中的請求')

  return (
    <button type="button" className="head-menu-item" role="menuitem" title={title} onClick={apply}>
      {clear ? t('取消副管理者') : t('設為副管理者')}
    </button>
  )
}
