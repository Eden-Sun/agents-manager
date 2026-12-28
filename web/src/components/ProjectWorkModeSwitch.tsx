import { useState } from 'react'
import * as api from '../api'
import type { Project } from '../api/types'
import { useT } from '../lib/i18n'

export function ProjectWorkModeSwitch({ project }: { project: Project }) {
  const t = useT()
  const [saving, setSaving] = useState(false)
  const [failed, setFailed] = useState(false)
  if (project.work_mode === undefined) return null

  const flip = (on: boolean) => {
    setSaving(true)
    setFailed(false)
    void api
      .setWorkMode(project.id, on)
      .catch(() => setFailed(true))
      .finally(() => setSaving(false))
  }

  return (
    <div className="project-work-mode">
      <label>
        <input type="checkbox" role="switch" checked={project.work_mode} disabled={saving} onChange={(e) => flip(e.target.checked)} /> {t('工作模式')}
      </label>
      <p className="hint">{t('開啟時，這個專案的顧問會持續保溫，直到關閉')}</p>
      {failed ? <p className="hint">{t('儲存失敗，請再試一次')}</p> : null}
    </div>
  )
}
