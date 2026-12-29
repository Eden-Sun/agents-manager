import { useEffect, useRef, useState, type CSSProperties } from 'react'
import { createPortal } from 'react-dom'
import { useStore } from '../store/store'
import { useT } from '../lib/i18n'
import { useProjectWorkMode, WorkModeCompactAskDialog } from './useWorkModeSwitch'
import './workModeChip.css'

export interface WorkModePopoverTarget {
  botId: string
  projectId: string
  label: string
  anchorRect: { left: number; bottom: number; width: number }
}

export function WorkModeFlameIcon() {
  return (
    <svg viewBox="0 0 16 16" fill="currentColor" aria-hidden="true">
      <path
        fillRule="evenodd"
        clipRule="evenodd"
        d="M8.5 1.3c.2 2.4-1.3 3.6-2.4 4.8-1 1.1-1.8 2.2-1.8 3.9a3.9 3.9 0 0 0 7.8 0c0-2.1-1.1-3.8-2.2-5.1-.1 1-.6 1.7-1.2 2.1.4-1.5.5-3.6-.2-5.7Zm-.4 7.7c.7.7 1.2 1.5 1.2 2.3a1.3 1.3 0 1 1-2.6 0c0-.8.5-1.6 1.4-2.3Z"
      />
    </svg>
  )
}

export function WorkModeCornerBadge() {
  return (
    <span className="unread-chip-wm-badge" aria-hidden="true">
      <WorkModeFlameIcon />
    </span>
  )
}

export function WorkModeChipController({
  target,
  onClose,
}: {
  target: WorkModePopoverTarget | null
  onClose: () => void
}) {
  const t = useT()
  const notify = useStore((s) => s.notify)
  const [lastProjectId, setLastProjectId] = useState('')
  const armed = useRef(false)
  const prevTarget = useRef<WorkModePopoverTarget | null>(null)
  if (prevTarget.current !== target) {
    prevTarget.current = target
    armed.current = false
  }
  const projectId = target?.projectId ?? lastProjectId
  const project = useStore((s) => s.projects.find((p) => p.id === projectId))
  const { saving, failed, pendingTargets, compacting, flip, compactAll, cancelCompact, clearFailed } = useProjectWorkMode(projectId)

  useEffect(() => {
    if (target?.projectId) setLastProjectId(target.projectId)
  }, [target?.projectId])

  useEffect(() => {
    if (!failed) return
    notify('error', t('儲存失敗，請再試一次'))
    clearFailed()
  }, [failed, notify, t, clearFailed])

  useEffect(() => {
    if (!target) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [target, onClose])

  const on = project?.work_mode === true
  const dialog = pendingTargets ? (
    <WorkModeCompactAskDialog targets={pendingTargets} compacting={compacting} onCancel={cancelCompact} onConfirm={(targets) => void compactAll(targets)} />
  ) : null

  if (!target) return dialog

  const vw = typeof window !== 'undefined' ? window.innerWidth || 390 : 390
  const popW = Math.min(248, Math.max(200, vw - 16))
  const chipMid = target.anchorRect.left + target.anchorRect.width / 2
  const left = Math.max(8, Math.min(vw - popW - 8, chipMid - popW / 2))
  const caretLeft = Math.max(16, Math.min(popW - 16, chipMid - left))
  const top = target.anchorRect.bottom + 8
  const style = {
    left: `${left}px`,
    top: `${top}px`,
    width: `${popW}px`,
    '--wm-caret-left': `${caretLeft}px`,
  } as CSSProperties

  return (
    <>
      {createPortal(
        <div
          className="wm-chip-pop-backdrop"
          data-k="wm-chip-popover-backdrop"
          onPointerDownCapture={() => {
            armed.current = true
          }}
          onClickCapture={(e) => {
            if (!armed.current && e.detail !== 0) e.stopPropagation()
          }}
          onClick={onClose}
        >
          <div
            className="wm-chip-pop"
            role="dialog"
            aria-label={t('工作模式')}
            data-k="wm-chip-popover"
            style={style}
            onClick={(e) => e.stopPropagation()}
          >
            <button
              type="button"
              className="wm-chip-pop-action"
              data-k="wm-chip-popover-toggle"
              disabled={saving}
              onClick={() => {
                flip(!on)
                onClose()
              }}
            >
              <span className="wm-chip-pop-ico" aria-hidden="true">
                <WorkModeFlameIcon />
              </span>
              <span>{on ? t('關閉工作模式') : t('開啟工作模式')}</span>
            </button>
            <div className="wm-chip-pop-hint">{t('{name} 專案顧問持續保溫 · 不放開直接拖曳可重排', { name: target.label })}</div>
          </div>
        </div>,
        document.body,
      )}
      {dialog}
    </>
  )
}
