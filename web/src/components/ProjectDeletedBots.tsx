import { useCallback, useEffect, useState } from 'react'
import { fetchDeletedBots, type DeletedBot } from '../api'
import { useT } from '../lib/i18n'
import { msgTimeLabel, msgTimeTitle } from '../lib/msgTime'
import { plainErrMsg } from '../lib/errText'
import { useStore } from '../store/store'

export function ProjectDeletedBots({ projectId }: { projectId: string }) {
  const t = useT()
  const restoreBot = useStore((s) => s.restoreBot)
  const notify = useStore((s) => s.notify)
  const [bots, setBots] = useState<DeletedBot[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState<string | null>(null)

  const reload = useCallback(() => {
    setError(null)
    fetchDeletedBots(projectId).then(setBots).catch((e) => setError(plainErrMsg(e)))
  }, [projectId])

  useEffect(() => {
    reload()
  }, [reload])

  const restore = async (b: DeletedBot) => {
    setBusy(b.id)
    const ok = await restoreBot(b.id)
    setBusy(null)
    if (!ok) return
    notify('info', t('已還原 {name}（未啟動）', { name: b.name }))
    reload()
  }

  return (
    <section className="project-expert-settings-section project-deleted-bots" aria-label={t('已刪除的 bot')}>
      <h3>{t('已刪除的 bot')}</h3>
      {error ? <p className="hint" role="alert">{t('載入失敗：{error}', { error })}</p> : null}
      {bots && bots.length === 0 ? <p className="hint">{t('沒有已刪除的 bot。')}</p> : null}
      {bots && bots.length > 0 ? (
        <ul className="project-deleted-bots-list">
          {bots.map((b) => (
            <li key={b.id} className="project-deleted-bot">
              <strong>{b.name}</strong>
              <span className="hint">{b.kind}{b.model ? ` · ${b.model}` : ''}</span>
              <span className="hint" title={msgTimeTitle(b.deleted_at)}>{t('刪除於 {time}', { time: msgTimeLabel(b.deleted_at) })}</span>
              <span className="spacer" />
              <button type="button" className="btn small" disabled={busy !== null} onClick={() => void restore(b)}>
                {busy === b.id ? t('還原中…') : t('還原 bot')}
              </button>
            </li>
          ))}
        </ul>
      ) : null}
    </section>
  )
}
