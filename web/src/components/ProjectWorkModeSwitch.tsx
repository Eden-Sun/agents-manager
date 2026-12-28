import { useState } from 'react'
import * as api from '../api'
import { ApiError } from '../api/types'
import type { Project } from '../api/types'
import { useStore } from '../store/store'
import { tokenAmountLabel } from '../lib/compactHint'
import { compactRefusal } from '../lib/compactRefusal'
import { workModeOffCompactTargets } from '../lib/keepWarmCompactAsk'
import type { WorkModeCompactTarget } from '../lib/keepWarmCompactAsk'
import { useLang, useT } from '../lib/i18n'
import { ConfirmDialog } from './ConfirmDialog'
import './workModeCompactList.css'

export function ProjectWorkModeSwitch({ project }: { project: Project }) {
  const t = useT()
  const lang = useLang()
  const notify = useStore((s) => s.notify)
  const [saving, setSaving] = useState(false)
  const [failed, setFailed] = useState(false)
  const [pendingTargets, setPendingTargets] = useState<WorkModeCompactTarget[] | null>(null)
  const [compacting, setCompacting] = useState(false)
  if (project.work_mode === undefined) return null

  const flip = (on: boolean) => {
    const targets = on ? [] : workModeOffCompactTargets(project.id, useStore.getState().bots, useStore.getState().runs, Date.now())
    setSaving(true)
    setFailed(false)
    void api
      .setWorkMode(project.id, on)
      .then(() => {
        if (targets.length > 0) setPendingTargets(targets)
      })
      .catch(() => setFailed(true))
      .finally(() => setSaving(false))
  }

  const compactAll = async (targets: WorkModeCompactTarget[]) => {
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
  }

  return (
    <div className="project-work-mode">
      <label>
        <input type="checkbox" role="switch" checked={project.work_mode} disabled={saving} onChange={(e) => flip(e.target.checked)} /> {t('工作模式')}
      </label>
      <p className="hint">{t('開啟時，這個專案的顧問會持續保溫，直到關閉')}</p>
      {failed ? <p className="hint">{t('儲存失敗，請再試一次')}</p> : null}
      {pendingTargets ? (
        <ConfirmDialog
          open
          title={t('要順便壓縮這些顧問嗎？')}
          body={
            <>
              <p>{t('現在快取還是熱的，先壓縮成本低；之後冷掉再重開會重寫整段對話。')}</p>
              <ul className="work-mode-compact-list">
                {pendingTargets.map((item) => (
                  <li key={item.botId}>
                    <span className="work-mode-compact-name">{item.name}</span>
                    <span className="work-mode-compact-tokens">{tokenAmountLabel(item.usedTokens, lang)}</span>
                  </li>
                ))}
              </ul>
              {pendingTargets.some((item) => item.belowThreshold) ? <p>{t('目前低於預先整理門檻，現在壓縮會需要一兩分鐘。')}</p> : null}
            </>
          }
          cancelLabel={t('略過')}
          onCancel={() => setPendingTargets(null)}
          confirmLabel={compacting ? t('送出中…') : t('全部立即壓縮')}
          confirmDisabled={compacting}
          onConfirm={() => void compactAll(pendingTargets)}
        />
      ) : null}
    </div>
  )
}
