import type { Project } from '../api/types'
import { useT } from '../lib/i18n'
import { useProjectWorkMode, WorkModeCompactAskDialog } from './useWorkModeSwitch'

export function ProjectWorkModeSwitch({ project }: { project: Project }) {
  const t = useT()
  const { saving, failed, pendingTargets, compacting, flip, compactAll, cancelCompact } = useProjectWorkMode(project.id)
  if (project.work_mode === undefined || project.mode !== 'expert') return null

  return (
    <div className="project-work-mode">
      <label>
        <input type="checkbox" role="switch" checked={project.work_mode} disabled={saving} onChange={(e) => flip(e.target.checked)} /> {t('工作模式')}
      </label>
      <p className="hint">{t('開啟時，這個專案的顧問會持續保溫，直到關閉')}</p>
      {failed ? <p className="hint">{t('儲存失敗，請再試一次')}</p> : null}
      {pendingTargets ? (
        <WorkModeCompactAskDialog targets={pendingTargets} compacting={compacting} onCancel={cancelCompact} onConfirm={(targets) => void compactAll(targets)} />
      ) : null}
    </div>
  )
}
