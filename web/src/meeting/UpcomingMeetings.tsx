import { useLayoutEffect, useMemo, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { dialogOpen } from '../lib/dialogOpen'
import { useT } from '../lib/i18n'
import { useDismiss } from '../lib/useDismiss'
import { fmtTime, useUserTimeZone } from '../lib/userTime'
import { useStore } from '../store/store'
import { meetingCodeMessage } from './copy'
import { isMeetingEntryBot, useMeetingEntry } from './entry'
import { useMeetingFloatSlot } from './floatSlot'
import { openMeetingSheet, useMeetingStore } from './store'
import { isMeetingLive, type MeetingRoleId } from './types'
import { joinTime, useUpcomingMeetings, type UpcomingItem } from './useUpcomingMeetings'
import './meeting.css'

export function UpcomingMeetings({ botId }: { botId: string }) {
  const project = useMeetingEntry(s => s.project)
  const show = useStore(s => {
    const bot = s.bots.find(b => b.id === botId)
    return Boolean(bot?.voiceCall) && isMeetingEntryBot(s.projects.find(p => p.id === project), s.bots, botId)
  })
  return show ? <Card key={botId} botId={botId} /> : null
}

function Card({ botId }: { botId: string }) {
  const t = useT()
  useUserTimeZone()
  const roles = useMeetingEntry(s => s.roles)
  const meeting = useMeetingStore(s => s.meeting)
  const { items, now, saving, error, update, skip, replacedBotId } = useUpcomingMeetings(botId)
  const bots = useStore(s => s.bots)
  const botName = (id: string) => bots.find(b => b.id === id)?.name ?? id
  const [laterOpen, setLaterOpen] = useState(false)
  const slot = useMeetingFloatSlot(s => s.els[botId])
  const fabRef = useRef<HTMLButtonElement>(null)
  const popRef = useRef<HTMLDivElement>(null)
  const floating = Boolean(items?.length) && !items?.some(m => Date.parse(m.start) <= now + 1800000)
  const popOpen = floating && laterOpen
  const [sheet, setSheet] = useState(false)
  useLayoutEffect(() => {
    const wrap = slot?.parentElement
    if (!popOpen || !wrap || typeof ResizeObserver === 'undefined') return
    const measure = () => {
      const pop = popRef.current
      const fab = fabRef.current
      if (!pop || !fab) return
      const need = [...pop.querySelectorAll<HTMLElement>(':scope > .upcoming-pop-head, :scope > .upcoming-row')]
        .slice(0, 3)
        .reduce((sum, el) => sum + el.offsetHeight, 0)
      setSheet(fab.getBoundingClientRect().top - wrap.getBoundingClientRect().top - 16 < need)
    }
    measure()
    const observer = new ResizeObserver(measure)
    observer.observe(wrap)
    observer.observe(slot)
    return () => observer.disconnect()
  }, [popOpen, slot, items?.length])
  const placeRef = useRef<{ top: number; end: boolean; client: number } | null>(null)
  const sheetRef = useRef(sheet)
  useLayoutEffect(() => {
    placeRef.current = null
  }, [items?.length])
  useLayoutEffect(() => {
    const pop = popRef.current
    if (!popOpen) {
      placeRef.current = null
      sheetRef.current = sheet
      return
    }
    if (!pop || sheetRef.current === sheet) return
    sheetRef.current = sheet
    const place = placeRef.current
    if (place) pop.scrollTop = place.end ? pop.scrollHeight - pop.clientHeight : place.top
  }, [popOpen, sheet])
  const floatRef = useMemo(() => ({ current: slot ?? null }), [slot])
  useDismiss(popOpen, floatRef, via => {
    if (dialogOpen() || document.querySelector('[role="menu"]')) return
    setLaterOpen(false)
    if (via === 'escape') fabRef.current?.focus({ preventScroll: true })
    else window.setTimeout(() => {
      if (document.activeElement === document.body) fabRef.current?.focus({ preventScroll: true })
    })
  }, 'pointerdown')
  if (!items?.length) return null
  const liveOwn = Boolean(meeting && meeting.bot_id === botId && isMeetingLive(meeting.state))
  const isSoon = (m: UpcomingItem) => Date.parse(m.start) <= now + 1800000
  const liveSoon = items.filter(m => !m.skipped && isSoon(m))
  const nearLive = liveSoon.slice(0, 3)
  const nearSkipped = items.filter(m => m.skipped && isSoon(m)).slice(0, 3 - nearLive.length)
  const near = items.filter(m => nearLive.includes(m) || nearSkipped.includes(m))
  const rest = items.filter(m => !near.includes(m) && (m.skipped || !isSoon(m)))
  const later = items.filter(m => !m.skipped && !isSoon(m))
  const laterAuto = later.filter(m => m.auto).length
  const skippedCount = items.filter(m => m.skipped).length
  const footer = [
    later.length > 0 && (laterAuto > 0
      ? t('今天還有 {n} 場會議 · {auto} 場自動加入', { n: later.length, auto: laterAuto })
      : t('今天還有 {n} 場會議', { n: later.length })),
    skippedCount > 0 && t('已略過 {n}', { n: skippedCount }),
  ].filter(Boolean).join(' · ')
  const renderRow = (item: UpcomingItem) => {
    const time = fmtTime(new Date(item.start), { hour: '2-digit', minute: '2-digit', hour12: false })
    const roleId: MeetingRoleId = item.role === 'b' ? 'b' : 'a'
    const roleName = (roles.find(r => r.id === roleId) ?? roles[0]).name
    const guestBlocked = item.auto && !item.guest
    const reason = item.failure && !(guestBlocked && item.failure === 'guest_disabled') && meetingCodeMessage(item.failure, t, roleName, true)
    const skipBox = <label className="upcoming-choice upcoming-skip">
      <input type="checkbox" data-k={`upcoming-skip-${item.id}`} checked={Boolean(item.skipped)} disabled={!!saving} onChange={() => void skip(item, !item.skipped)} />
      <span>{t('不用參加')}</span>
    </label>
    if (item.skipped) {
      return <div key={item.id} className="upcoming-row is-skipped">
        <time dateTime={item.start}>{time}</time>
        <span className="upcoming-title" title={item.title}>{item.title}</span>
        {skipBox}
      </div>
    }
    return <div key={item.id} className="upcoming-row">
      <time dateTime={item.start}>{time}</time>
      <span className="upcoming-title" title={item.title}>{item.title}</span>
      <div className="upcoming-actions">
        <span className="upcoming-role-wrap">
          <select
            className="upcoming-role"
            aria-label={t('用哪個角色')}
            value={roleId}
            disabled={!!saving}
            onChange={e => void update(item, item.auto, e.target.value === 'b' ? 'b' : 'a')}
          >
            {roles.map(r => <option key={r.id} value={r.id}>{r.name}</option>)}
          </select>
        </span>
        <label className="upcoming-choice">
          <input type="checkbox" checked={item.auto} disabled={!!saving} onChange={() => void update(item, !item.auto, roleId)} />
          <span>{item.auto && item.join_at ? t('{time} 自動加入', { time: joinTime(item) }) : t('自動加入')}</span>
        </label>
        {skipBox}
      </div>
      {guestBlocked && (
        <small className="upcoming-guest-warn" data-k={`upcoming-guest-warn-${item.id}`} role="alert">
          {t('訪客無法加入，請開放訪客或手動處理')}
        </small>
      )}
      {!item.auto && !item.guest && <small>{t('訪客連結還沒開，請先到會議裡打開')}</small>}
      {!item.auto && item.auto_bot_id && (
        <small className="upcoming-conflict" data-k={`upcoming-conflict-${item.id}`}>
          {t('目前由 {name} 自動加入，勾選會改由此 Bot', { name: botName(item.auto_bot_id) })}
        </small>
      )}
      {reason && <small>{reason}</small>}
    </div>
  }
  const returnRow = liveOwn && (
    <div className="upcoming-return-row">
      <button
        type="button"
        className="upcoming-return-btn"
        data-k="meeting-return"
        onClick={openMeetingSheet}
      >
        {t('回到會議')}
      </button>
    </div>
  )
  const notes = <>
    {replacedBotId && (
      <small className="upcoming-replaced" role="status" data-k="meeting-replaced-notice">
        {t('已改由此 Bot 自動加入，並取消 {name} 的設定', { name: botName(replacedBotId) })}
      </small>
    )}
    {error && <small role="alert">{t('無法更新自動加入設定')}</small>}
  </>
  if (floating) {
    const warn = later.some(m => m.auto && (!m.guest || m.failure))
    const tone = warn ? 'is-warn' : laterAuto > 0 ? 'is-auto' : 'is-idle'
    const label = warn ? `${footer} · ${t('有會議無法自動加入')}` : footer
    const short = later.length > 0 && [
      t('{n} 場會議', { n: later.length }),
      laterAuto > 0 && t('{n} 自動', { n: laterAuto }),
    ].filter(Boolean).join(' · ')
    const close = () => {
      setLaterOpen(false)
      fabRef.current?.focus({ preventScroll: true })
    }
    return <>
      {(liveOwn || (!popOpen && (replacedBotId || error))) && (
        <div className="upcoming-meetings">
          {returnRow}
          {!popOpen && notes}
        </div>
      )}
      {slot && createPortal(<>
        {popOpen && (
          <div ref={popRef} className={`upcoming-meetings is-pop${sheet ? ' is-sheet' : ''}`} role="dialog" aria-label={label} data-k="upcoming-later-list" onScroll={e => {
            const el = e.currentTarget
            const max = el.scrollHeight - el.clientHeight
            const place = placeRef.current
            if (max <= 0 || (place && el.clientHeight !== place.client && el.scrollTop >= max - 1 && max < place.top)) return
            placeRef.current = { top: el.scrollTop, end: el.scrollTop >= max - 1, client: el.clientHeight }
          }}>
            <div className="upcoming-pop-head">
              <span data-k="upcoming-later-summary">{footer}</span>
              <button type="button" className="upcoming-pop-close" aria-label={t('關閉')} data-k="upcoming-pop-close" onClick={close}>✕</button>
            </div>
            {items.map(renderRow)}
            {notes}
          </div>
        )}
        <button
          ref={fabRef}
          type="button"
          className={`meeting-fab ${tone}`}
          data-k="upcoming-later-toggle"
          aria-expanded={popOpen}
          aria-label={label}
          title={label}
          onClick={() => setLaterOpen(v => !v)}
        >
          <svg viewBox="0 0 24 24" width="20" height="20" aria-hidden="true" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
            <rect x="3.5" y="5" width="17" height="15.5" rx="2.5" />
            <path d="M3.5 10h17M8 3v4M16 3v4" />
          </svg>
          {short && <span className="meeting-fab-text">{short}</span>}
          {later.length > 0 && <span className="meeting-fab-badge" aria-hidden="true">{warn ? '!' : later.length}</span>}
          {tone !== 'is-idle' && <span className="meeting-fab-dot" aria-hidden="true" />}
        </button>
      </>, slot)}
    </>
  }
  return <div className="upcoming-meetings">
    {near.map(renderRow)}
    {liveSoon.length > 3 && <span>{t('另有 {n} 場會議', { n: liveSoon.length - 3 })}</span>}
    {footer && (
      <div className={near.length > 0 ? 'upcoming-later has-soon' : 'upcoming-later'}>
        {rest.length > 0 ? (
          <button
            type="button"
            className="upcoming-later-toggle"
            data-k="upcoming-later-toggle"
            aria-expanded={laterOpen}
            onClick={() => setLaterOpen(v => !v)}
          >
            {footer}
          </button>
        ) : <div className="upcoming-later-toggle is-static" data-k="upcoming-later-summary">{footer}</div>}
        {laterOpen && rest.length > 0 && <div className="upcoming-later-list" data-k="upcoming-later-list">{rest.map(renderRow)}</div>}
      </div>
    )}
    {returnRow}
    {notes}
  </div>
}
