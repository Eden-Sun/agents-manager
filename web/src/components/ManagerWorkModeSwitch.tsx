import { useEffect } from 'react'
import { useStore } from '../store/store'
import { useT } from '../lib/i18n'
import { useProjectWorkMode, WorkModeCompactAskDialog } from './useWorkModeSwitch'
import './managerWorkModeSwitch.css'

export function ManagerWorkModeSwitch({ botId, variant }: { botId: string; variant: 'phone' | 'desktop' }) {
  const t = useT()
  const notify = useStore((s) => s.notify)
  const bot = useStore((s) => s.bots.find((b) => b.id === botId))
  const project = useStore((s) => s.projects.find((p) => p.id === bot?.project_id))
  const { saving, failed, pendingTargets, compacting, flip, compactAll, cancelCompact, clearFailed } = useProjectWorkMode(project?.id ?? '')

  useEffect(() => {
    if (!failed) return
    notify('error', t('儲存失敗，請再試一次'))
    clearFailed()
  }, [failed, notify, t, clearFailed])

  if (!bot || !project || project.mode !== 'expert' || bot.role !== 'manager' || project.work_mode === undefined) return null
  const on = project.work_mode
  const dialog = pendingTargets ? (
    <WorkModeCompactAskDialog targets={pendingTargets} compacting={compacting} onCancel={cancelCompact} onConfirm={(targets) => void compactAll(targets)} />
  ) : null

  if (variant === 'phone') {
    return (
      <>
        <div className="mgr-work-mode-strip" data-on={on ? '1' : '0'}>
          <span className="mgr-work-mode-dot" aria-hidden="true" />
          <span className="mgr-work-mode-labels">
            <span className="mgr-work-mode-title">{t('工作模式')}</span>
            <span className="mgr-work-mode-sub">{on ? t('顧問保溫中') : t('已關閉')}</span>
          </span>
          <button
            type="button"
            className="mgr-work-mode-toggle"
            role="switch"
            aria-checked={on}
            data-k="manager-work-mode"
            disabled={saving}
            onClick={() => flip(!on)}
          >
            <span className="mgr-work-mode-state">{on ? t('開啟') : t('關閉')}</span>
            <span className="mgr-work-mode-track" aria-hidden="true">
              <span className="mgr-work-mode-knob" />
            </span>
          </button>
        </div>
        {dialog}
      </>
    )
  }

  return (
    <>
      <button
        type="button"
        className="mgr-work-mode-pill"
        role="switch"
        aria-checked={on}
        data-k="manager-work-mode"
        data-on={on ? '1' : '0'}
        disabled={saving}
        title={t('開啟時，這個專案的顧問會持續保溫，直到關閉')}
        onClick={() => flip(!on)}
      >
        <span className="mgr-work-mode-dot" aria-hidden="true" />
        {on ? t('工作模式：開啟') : t('工作模式：關閉')}
      </button>
      {dialog}
    </>
  )
}
