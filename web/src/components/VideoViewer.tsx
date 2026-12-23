import { useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { useDialogFocus } from '../hooks/useDialogFocus'
import { useT } from '../lib/i18n'
import { loadOutboxBlob, loadOutboxTicketUrl } from '../lib/outboxFileBlob'
import { splitOutboxName, videoMimeType, type OutboxRow } from '../lib/outboxList'
import { MAX_SHARE_BYTES, openOutboxTicket, openOutboxVideoWindow, outboxShareStatus, prepareOutboxShare, primeOutboxShare, shareFailureText, shareOutboxFileNow } from '../lib/outboxShare'
import { useStore } from '../store/store'
import './videoViewer.css'

export function NewWindowIcon({ size }: { size: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" aria-hidden="true">
      <rect x="1.75" y="4.75" width="9.5" height="9.5" rx="1.5" />
      <path d="M5 2.5h7a1.5 1.5 0 0 1 1.5 1.5v7" />
    </svg>
  )
}

type State = { status: 'loading' } | { status: 'error' } | { status: 'ready'; url: string; via: 'ticket' | 'blob' }
type Plan = { via: 'ticket' | 'blob'; turn: number }

const TICKET_FRESH_MS = 100_000

export function VideoViewer({ botId, row, onClose }: { botId: string; row: OutboxRow; onClose: () => void }) {
  const t = useT()
  const [state, setState] = useState<State>({ status: 'loading' })
  const [plan, setPlan] = useState<Plan>({ via: 'ticket', turn: 0 })
  const [preparing, setPreparing] = useState(false)
  const root = useRef<HTMLDivElement>(null)
  const close = useRef(onClose)
  const resumeAt = useRef(0)
  const ticketAt = useRef(0)
  useEffect(() => {
    close.current = onClose
  }, [onClose])
  const shown = splitOutboxName(row.name).base
  const notify = useStore((s) => s.notify)

  useDialogFocus(true, root)

  useEffect(() => {
    let alive = true
    let url: string | null = null
    const ctl = new AbortController()
    if (plan.via === 'ticket') {
      loadOutboxTicketUrl(botId, row, true).then(
        (ticket) => {
          if (!alive) return
          ticketAt.current = Date.now()
          setState({ status: 'ready', url: ticket, via: 'ticket' })
        },
        () => {
          if (alive) setPlan((p) => ({ via: 'blob', turn: p.turn + 1 }))
        },
      )
    } else {
      loadOutboxBlob(botId, row, ctl.signal).then(
        (file) => {
          if (!alive) return
          primeOutboxShare(row, file.blob, file.name)
          url = URL.createObjectURL(new Blob([file.blob], { type: videoMimeType(file.name) }))
          setState({ status: 'ready', url, via: 'blob' })
        },
        () => {
          if (alive) setState({ status: 'error' })
        },
      )
    }
    return () => {
      alive = false
      ctl.abort()
      if (url) URL.revokeObjectURL(url)
    }
  }, [botId, row, plan])

  useEffect(() => {
    const key = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.isComposing) return
      if (event.key === 'Escape') {
        event.preventDefault()
        close.current()
      }
    }
    window.addEventListener('keydown', key)
    return () => window.removeEventListener('keydown', key)
  }, [])

  const playbackFailed = (player: HTMLVideoElement) => {
    if (state.status !== 'ready') return
    if (state.via === 'blob') {
      setState({ status: 'error' })
      return
    }
    resumeAt.current = player.currentTime
    const expired = Date.now() - ticketAt.current >= TICKET_FRESH_MS
    setState({ status: 'loading' })
    setPlan((p) => ({ via: expired ? 'ticket' : 'blob', turn: p.turn + 1 }))
  }

  const resume = (player: HTMLVideoElement) => {
    if (resumeAt.current <= 0) return
    player.currentTime = resumeAt.current
    resumeAt.current = 0
  }

  const share = () => {
    const failed = (e: unknown) => notify('error', shareFailureText(row.name, e))
    const ticket = () => openOutboxTicket(botId, row)
    const now = outboxShareStatus(row)
    if (now.state === 'ready') {
      shareOutboxFileNow(now.file, ticket).catch(failed)
      return
    }
    if (typeof navigator.share !== 'function' || row.size > MAX_SHARE_BYTES) {
      ticket().catch(failed)
      return
    }
    setPreparing(true)
    prepareOutboxShare(botId, row)
      .then((file) => shareOutboxFileNow(file, ticket))
      .catch(failed)
      .finally(() => setPreparing(false))
  }

  return createPortal(
    <div
      ref={root}
      className="video-viewer"
      role="dialog"
      aria-modal="true"
      aria-label={t('預覽 {name}', { name: shown })}
      tabIndex={-1}
      onClick={(event) => {
        if (event.target === event.currentTarget) close.current()
      }}
    >
      <div className="video-viewer-panel">
        <header className="video-viewer-bar">
          <span className="video-viewer-name" title={row.name}>{shown}</span>
          <button
            type="button"
            className="video-viewer-window"
            aria-label={t('開新視窗播放 {name}', { name: shown })}
            onClick={() => openOutboxVideoWindow(botId, row, (text) => notify('error', text))}
          >
            {t('開新視窗')}
          </button>
          <button
            type="button"
            disabled={state.status !== 'ready' || preparing}
            aria-busy={preparing}
            aria-label={t('分享 {name}', { name: shown })}
            onClick={share}
          >
            {preparing ? t('準備中…') : t('分享')}
          </button>
          <button type="button" aria-label={t('關閉')} onClick={() => close.current()}>
            ✕
          </button>
        </header>
        <div className="video-viewer-stage">
          {state.status === 'ready' ? (
            <video
              key={state.url}
              controls
              playsInline
              preload="metadata"
              src={state.url}
              onError={(event) => playbackFailed(event.currentTarget)}
              onLoadedMetadata={(event) => resume(event.currentTarget)}
            />
          ) : state.status === 'error' ? (
            <p role="alert">{t('影片載不出來，請稍後再試')}</p>
          ) : (
            <p role="status">{t('讀取中…')}</p>
          )}
        </div>
      </div>
    </div>,
    document.body,
  )
}
