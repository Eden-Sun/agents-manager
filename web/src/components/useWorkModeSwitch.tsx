import { useCallback, useState } from 'react'
import * as api from '../api'
import { ApiError } from '../api/types'
import { useStore } from '../store/store'
import { tokenAmountLabel } from '../lib/compactHint'
import { compactRefusal } from '../lib/compactRefusal'
import { workModeOffCompactTargets } from '../lib/keepWarmCompactAsk'
import type { WorkModeCompactTarget } from '../lib/keepWarmCompactAsk'
import { useLang, useT } from '../lib/i18n'
import { ConfirmDialog } from './ConfirmDialog'
import './workModeCompactList.css'

export function useProjectWorkMode(projectId: string) {
  const t = useT()
  const notify = useStore((s) => s.notify)
  const [saving, setSaving] = useState(false)
  const [failed, setFailed] = useState(false)
  const [pendingTargets, setPendingTargets] = useState<WorkModeCompactTarget[] | null>(null)
  const [compacting, setCompacting] = useState(false)

  const flip = useCallback(
    (on: boolean) => {
      if (!projectId) return
      const targets = on ? [] : workModeOffCompactTargets(projectId, useStore.getState().bots, useStore.getState().runs, Date.now())
      setSaving(true)
      setFailed(false)
      void api
        .setWorkMode(projectId, on)
        .then(() => {
          if (targets.length > 0) setPendingTargets(targets)
        })
        .catch(() => setFailed(true))
        .finally(() => setSaving(false))
    },
    [projectId],
  )

  const compactAll = useCallback(
    async (targets: WorkModeCompactTarget[]) => {
      setCompacting(true)
      try {
        const results = await Promise.allSettled(targets.map((item) => api.compactBot(item.botId)))
        const failedItems: string[] = []
        results.forEach((r, i) => {
          if (r.status !== 'rejected') return
          const e = r.reason
          const reason = e instanceof ApiError ? String(e.body.reason ?? e.message) : String(e)
          failedItems.push(`${targets[i]!.name}（${compactRefusal(reason)}）`)
        })
        if (failedItems.length > 0) notify('error', t('部分顧問沒有送出壓縮：{list}', { list: failedItems.join('、') }))
      } finally {
        setCompacting(false)
        setPendingTargets(null)
      }
    },
    [notify, t],
  )

  const cancelCompact = useCallback(() => setPendingTargets(null), [])
  const clearFailed = useCallback(() => setFailed(false), [])

  return { saving, failed, pendingTargets, compacting, flip, compactAll, cancelCompact, clearFailed }
}

export function WorkModeCompactAskDialog({
  targets,
  compacting,
  onCancel,
  onConfirm,
}: {
  targets: WorkModeCompactTarget[]
  compacting: boolean
  onCancel: () => void
  onConfirm: (targets: WorkModeCompactTarget[]) => void
}) {
  const t = useT()
  const lang = useLang()
  return (
    <ConfirmDialog
      open
      title={t('要順便壓縮這些顧問嗎？')}
      body={
        <>
          <p>{t('現在快取還是熱的，先壓縮成本低；之後冷掉再重開會重寫整段對話。')}</p>
          <ul className="work-mode-compact-list">
            {targets.map((item) => (
              <li key={item.botId}>
                <span className="work-mode-compact-name">{item.name}</span>
                <span className="work-mode-compact-tokens">{tokenAmountLabel(item.usedTokens, lang)}</span>
              </li>
            ))}
          </ul>
          {targets.some((item) => item.belowThreshold) ? <p>{t('目前低於預先整理門檻，現在壓縮會需要一兩分鐘。')}</p> : null}
        </>
      }
      cancelLabel={t('略過')}
      onCancel={onCancel}
      confirmLabel={compacting ? t('送出中…') : t('全部立即壓縮')}
      confirmDisabled={compacting}
      onConfirm={() => onConfirm(targets)}
    />
  )
}
