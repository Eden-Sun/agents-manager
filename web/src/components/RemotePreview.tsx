import { useCallback, useEffect, useState } from 'react'
import type { ReactNode } from 'react'
import { ApiError } from '../api/types'
import { fetchPreviewTicket, previewReasonText, type Preview } from '../api/preview'
import { isMock } from '../api'
import { useT } from '../lib/i18n'

interface Props {
  botId: string
  botName: string
  p: Preview
  busy: boolean
  connected: boolean
  stopping: boolean
  list: ReactNode
  errNote: ReactNode
  headStart?: ReactNode
  headEnd?: ReactNode
  mockDoc: string
  onStop: () => void
  onReload: () => void
}

type TicketState = { url: string } | { error: string; needsPublicUrl: boolean } | null

function ticketError(e: unknown, t: ReturnType<typeof useT>): { error: string; needsPublicUrl: boolean } {
  if (e instanceof ApiError) {
    const reason = String(e.body.reason ?? e.body.error ?? '')
    return { error: previewReasonText(reason, e.body) ?? t('{reason}（HTTP {status}）', { reason, status: e.status }), needsPublicUrl: reason === 'preview_public_url_required' }
  }
  return { error: e instanceof Error ? e.message : String(e), needsPublicUrl: false }
}

export function RemotePreview({ botId, botName, p, busy, connected, stopping, list, errNote, headStart, headEnd, mockDoc, onStop, onReload }: Props) {
  const t = useT()
  const host = p.host ?? t('遠端主機')
  const [ticket, setTicket] = useState<TicketState>(null)
  const [nonce, setNonce] = useState(0)
  const running = p.status === 'running'

  useEffect(() => {
    if (!running || !connected) return
    let alive = true
    fetchPreviewTicket(botId)
      .then((r) => alive && setTicket({ url: r.url }))
      .catch((e) => alive && setTicket(ticketError(e, t)))
    return () => {
      alive = false
    }
  }, [botId, running, connected, nonce, t])

  const refresh = () => {
    setTicket(null)
    setNonce((n) => n + 1)
  }

  const openTab = useCallback(async () => {
    const w = window.open('', '_blank')
    try {
      const r = await fetchPreviewTicket(botId)
      if (w) {
        w.opener = null
        w.location.href = r.url
      }
    } catch (e) {
      w?.close()
      setTicket(ticketError(e, t))
    }
  }, [botId, t])

  if (running) {
    const failed = ticket && 'error' in ticket ? ticket : null
    const url = ticket && 'url' in ticket ? ticket.url : null
    return (
      <div className="preview-pane remote-preview">
        <div className="preview-bar merged">
          {headStart}
          <span className="preview-url">{`${host} :${p.port ?? ''}`}</span>
          <span className="preview-src" title={p.dir ?? undefined}>{t('經 daemon 代理接上 {host} 的 dev server', { host })}</span>
          <span className="spacer" />
          <button type="button" className="btn preview-btn" disabled={busy} onClick={refresh} title={t('重新取票再開；在別處開了另一個遠端預覽後，回來按這個重新接上')}>
            {t('重新整理')}
          </button>
          <button type="button" className="btn preview-btn" disabled={busy || !!failed} onClick={() => void openTab()}>
            {t('在新分頁開')}
          </button>
          <button type="button" className="btn preview-btn" disabled={busy} title={t('只斷開連結，不會關掉遠端的 dev server')} onClick={onStop}>
            {stopping ? t('中斷中…') : t('中斷連接')}
          </button>
          {headEnd}
        </div>
        <p className="preview-note soft remote-preview-single" role="note">
          {t('同一個瀏覽器同時只能看一個遠端預覽：在別的 bot 開了遠端預覽，這裡就會失效，按「重新整理」重新接上即可。')}
        </p>
        {errNote}
        {failed ? (
          <div className="preview-empty" role="alert">
            <h2 className="preview-title">{failed.needsPublicUrl ? t('需要設定預覽的 https 網址') : t('開不了這個遠端預覽')}</h2>
            <p className="preview-body">{failed.error}</p>
            {failed.needsPublicUrl ? null : (
              <div className="preview-actions">
                <button type="button" className="btn primary" onClick={refresh}>{t('重試')}</button>
              </div>
            )}
          </div>
        ) : url ? (
          <iframe
            key={url}
            className="preview-frame"
            title={t('{name} 預覽', { name: botName })}
            {...(isMock ? { srcDoc: mockDoc } : { src: url })}
          />
        ) : (
          <div className="preview-empty" role="status">
            <p className="preview-body">{t('取得預覽通行票中…')}</p>
          </div>
        )}
      </div>
    )
  }

  return (
    <div className="preview-pane">
      <div className="preview-empty" role="status">
        <h2 className="preview-title">{t('預覽（{host}）', { host })}</h2>
        {p.status === 'failed' && p.error ? <pre className="preview-log">{p.error}</pre> : null}
        {p.status === 'off' && p.error ? <p className="preview-note soft">{p.error}</p> : null}
        <p className="preview-body">
          {t('{bot} 在 {host} 上。遠端主機的預覽只能「接上」那台已經在跑的 dev server，由 daemon 代理給這個瀏覽器；AG Man 不會在遠端替你起新的。', { bot: botName, host })}
        </p>
        {p.others.length > 0 ? (
          list
        ) : (
          <p className="preview-body">
            {t('在 {host} 上沒有偵測到在跑的 dev server。請先在那台機器的專案目錄起一個（綁 127.0.0.1 即可），再按重新整理。', { host })}
          </p>
        )}
        <div className="preview-actions">
          <button type="button" className="btn" disabled={busy || !connected} onClick={onReload}>
            {t('重新整理清單')}
          </button>
        </div>
        {errNote}
      </div>
    </div>
  )
}
