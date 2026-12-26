import { useId, useLayoutEffect, useRef, type ReactNode } from 'react'
import { useT } from '../lib/i18n'
import { useDismiss } from '../lib/useDismiss'
import './queuedNoticeBell.css'

const MIN_PANEL_PX = 104

function placePanel(panel: HTMLElement, composer: HTMLElement) {
  const header = document.querySelector('.main > .main-head')
  const top = header ? header.getBoundingClientRect().bottom : 0
  const box = composer.querySelector('.composer-box')!.getBoundingClientRect().top
  const bottom = Math.min(box, Math.max(composer.getBoundingClientRect().top, top + MIN_PANEL_PX))
  panel.style.bottom = `${window.innerHeight - bottom}px`
  panel.style.maxHeight = `${Math.max(0, Math.min(bottom - top, window.innerHeight * 0.4))}px`
}

export function QueuedNoticeBell({ sentence, count, open, onToggle, onClose, children }: { sentence: string; count: number; open: boolean; onToggle: () => void; onClose: () => void; children: ReactNode }) {
  const panelId = useId()
  const wrap = useRef<HTMLSpanElement>(null)
  const bell = useRef<HTMLButtonElement>(null)
  const panel = useRef<HTMLDivElement>(null)

  useDismiss(open, wrap, (via) => {
    onClose()
    if (via === 'escape') bell.current?.focus()
  }, 'pointerdown')

  useLayoutEffect(() => {
    const composer = wrap.current?.closest<HTMLElement>('.bot-composer')
    if (!open || !composer) return
    const place = () => {
      if (panel.current) placePanel(panel.current, composer)
    }
    place()
    const observer = new ResizeObserver(place)
    observer.observe(composer)
    const chat = composer.closest('.chat')
    if (chat) observer.observe(chat)
    window.addEventListener('resize', place)
    return () => {
      observer.disconnect()
      window.removeEventListener('resize', place)
    }
  }, [open])

  return (
    <span className="queued-bell-wrap" ref={wrap}>
      <button
        ref={bell}
        type="button"
        className="queued-bell"
        aria-expanded={open}
        aria-controls={open ? panelId : undefined}
        aria-label={sentence}
        title={sentence}
        onClick={onToggle}
      >
        <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
          <path d="M18 8a6 6 0 0 0-12 0c0 7-3 9-3 9h18s-3-2-3-9" />
          <path d="M13.7 21a2 2 0 0 1-3.4 0" />
        </svg>
        <span className="queued-bell-n" aria-hidden="true">{count > 99 ? '99+' : count}</span>
      </button>
      {open ? (
        <div className="queued-bell-panel" id={panelId} ref={panel}>
          <p>{sentence}</p>
          {children}
        </div>
      ) : null}
    </span>
  )
}

export function QueuedNoticeList({ notices, busyTurn, onWithdraw }: { notices: { turnId: string; lane: string; text: string }[]; busyTurn: string | null; onWithdraw: (turnId: string) => void }) {
  const t = useT()
  return (
    <div className="composer-queued-notice-list">
      {notices.map((notice) => (
        <div className="composer-queued-notice-item" key={notice.turnId}>
          <span className="composer-queued-notice-text" title={notice.text}>
            {notice.lane === 'relay' ? t('其他 bot：') : t('通知：')}
            {notice.text}
          </span>
          {notice.lane === 'relay' ? (
            <button
              type="button"
              className="mini-btn"
              disabled={busyTurn === notice.turnId}
              title={t('撤回這則排隊中的通知')}
              onClick={() => onWithdraw(notice.turnId)}
            >
              {busyTurn === notice.turnId ? t('撤回中…') : t('撤回')}
            </button>
          ) : null}
        </div>
      ))}
    </div>
  )
}
