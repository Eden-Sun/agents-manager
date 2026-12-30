import { useEffect, useState } from 'react'
import type { ReactNode } from 'react'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { suppressClicksBriefly } from '../lib/clickSuppress'
import { DESKTOP_POINTER_QUERY, useMediaQuery } from '../hooks/useMediaQuery'
import { useT } from '../lib/i18n'
import { leaveMeetingAction } from './store'

export function MeetingLeaveButton({
  name,
  dataK,
  className,
  icon,
  label,
  labelClass,
  disabled,
}: {
  name: string
  dataK: string
  className: string
  icon: ReactNode
  label: string
  labelClass: string
  disabled: boolean
}) {
  const t = useT()
  const desktop = useMediaQuery(DESKTOP_POINTER_QUERY)
  const [open, setOpen] = useState(false)
  useEffect(() => {
    if (desktop) setOpen(false)
  }, [desktop])
  return (
    <>
      <button
        type="button"
        className={className}
        data-k={dataK}
        aria-label={t('離開會議')}
        disabled={disabled}
        onClick={() => {
          if (desktop) {
            suppressClicksBriefly()
            void leaveMeetingAction()
          } else {
            setOpen(true)
          }
        }}
      >
        {icon}
        <span className={labelClass}>{label}</span>
      </button>
      <ConfirmDialog
        open={open}
        title={t('讓 {name} 離開會議？', { name })}
        body={null}
        confirmLabel={t('離開會議')}
        danger
        onConfirm={() => {
          setOpen(false)
          void leaveMeetingAction()
        }}
        onCancel={() => setOpen(false)}
      />
    </>
  )
}
