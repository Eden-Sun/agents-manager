import { useEffect, useRef, useState, type FormEvent } from 'react'
import { useT } from '../lib/i18n'
import { fmtTime, useUserTimeZone } from '../lib/userTime'
import { useStore } from '../store/store'
import { useMeetingEntry } from './entry'
import { minimizeMeetingSheet, prepareMeetingBrowser } from './store'
import type { MeetingRoleId } from './types'
import { meetingCodeMessage } from './copy'
import { joinTime, useUpcomingMeetings } from './useUpcomingMeetings'

const ROLE_STORAGE_KEY = 'agm.meeting.role'

function loadSavedRole(): MeetingRoleId {
  try {
    return window.localStorage.getItem(ROLE_STORAGE_KEY) === 'b' ? 'b' : 'a'
  } catch {
    return 'a'
  }
}

export function MeetingJoinSheet({ botId, botName }: { botId: string; botName: string }) {
  const t = useT()
  useUserTimeZone()
  const roles = useMeetingEntry((s) => s.roles)
  const { items, loaded, now, saving, error: upcomingError, update, skip, replacedBotId } = useUpcomingMeetings(botId)
  const bots = useStore((s) => s.bots)
  const otherBotName = (id: string) => bots.find((b) => b.id === id)?.name ?? id

  const [roleId, setRoleId] = useState<MeetingRoleId>(loadSavedRole)
  const [selectedId, setSelectedId] = useState<string | null>(null)
  const [silent, setSilent] = useState(false)

  const prepared = useRef(false)
  const activeRole = roles.find((r) => r.id === roleId) ?? roles[0]
  const name = activeRole.name

  const selectedItem = items ? items.find((m) => m.id === selectedId && !m.auto && !m.skipped) ?? null : null
  const selectedIsRunning = selectedItem ? Date.parse(selectedItem.start) <= now : false
  const needBrowser = Boolean(selectedItem?.guest && selectedIsRunning)

  const pickRole = (id: MeetingRoleId) => {
    setRoleId(id)
    try {
      window.localStorage.setItem(ROLE_STORAGE_KEY, id)
    } catch {
    }
  }

  useEffect(() => {
    if (needBrowser && !prepared.current) {
      prepared.current = true
      prepareMeetingBrowser(botId, true)
    } else if (!needBrowser && prepared.current) {
      prepared.current = false
      prepareMeetingBrowser(botId, false)
    }
  }, [botId, needBrowser])

  useEffect(() => {
    return () => {
      if (prepared.current) {
        prepared.current = false
        prepareMeetingBrowser(botId, false)
      }
    }
  }, [botId])

  const submitLabel = selectedItem
    ? selectedIsRunning
      ? silent
        ? t('靜音加入')
        : t('加入並聆聽，點名才發言')
      : selectedItem.join_at
        ? t('{time} 自動加入', { time: joinTime(selectedItem) })
        : t('自動加入')
    : t('加入')

  const joinDisabled = selectedItem ? Boolean(saving) : true

  const onSubmit = async (e: FormEvent) => {
    e.preventDefault()
    if (!selectedItem) return
    const res = await update(selectedItem, true, roleId, silent)
    if (res.ok) setSelectedId(null)
  }

  return (
    <form className="mtg-form" onSubmit={(e) => void onSubmit(e)} noValidate>
      <div className="vc-head mtg-head-center">
        <div className="vc-head-title">
          <span className="vc-bot-name">{t('加入會議')}</span>
          <span className="mtg-head-sub">{botName}</span>
        </div>
      </div>

      <div className="mtg-notice" role="note">
        {t('獨處 3 分鐘後，{name} 會自動離開。', { name })}
      </div>

      <div className="mtg-form-body">
        <div className="mtg-field" role="group" aria-label={t('用哪個角色')}>
          <span className="mtg-label">{t('用哪個角色')}</span>
          <div className="mtg-role-picker">
            {roles.map((r) => (
              <button
                key={r.id}
                type="button"
                className={r.id === roleId ? 'mtg-role-btn active' : 'mtg-role-btn'}
                data-k={`meeting-role-${r.id}`}
                aria-pressed={r.id === roleId}
                onClick={() => pickRole(r.id)}
              >
                <span className="mtg-role-name">{r.name}</span>
                <span className="mtg-role-style">{r.style || t('原本的聲音')}</span>
              </button>
            ))}
          </div>
        </div>

        <div className="mtg-field" data-k="meeting-pick-section">
          <span className="mtg-label">{t('接下來的會議')}</span>
          {replacedBotId ? (
            <div className="mtg-inline-note" role="status" data-k="meeting-replaced-notice">
              {t('已改由此 Bot 自動加入，並取消 {name} 的設定', { name: otherBotName(replacedBotId) })}
            </div>
          ) : null}
          {!loaded ? (
            <p className="mtg-pick-empty">{t('讀取中…')}</p>
          ) : items === null ? (
            <p className="mtg-pick-empty" data-k="meeting-pick-missing">{t('目前讀不到會議清單')}</p>
          ) : items.length === 0 ? (
            <p className="mtg-pick-empty" data-k="meeting-pick-empty">{t('今天沒有其他會議')}</p>
          ) : (
            <div className="mtg-pick-list" data-k="meeting-pick-list">
              {items.map((item) => {
                const time = fmtTime(new Date(item.start), { hour: '2-digit', minute: '2-digit', hour12: false })
                const isRunning = Date.parse(item.start) <= now
                const itemRoleId: MeetingRoleId = item.role === 'b' ? 'b' : 'a'
                const itemRoleName = (roles.find((r) => r.id === itemRoleId) ?? roles[0]).name
                const selectable = !item.auto && !item.skipped
                const isSelected = selectedItem?.id === item.id
                const guestBlocked = item.auto && !item.guest
                const reason = item.failure && !(guestBlocked && item.failure === 'guest_disabled') && meetingCodeMessage(item.failure, t, itemRoleName, true)
                return (
                  <div
                    key={item.id}
                    className={`mtg-pick-row${isSelected ? ' selected' : ''}${item.skipped ? ' is-skipped' : ''}`}
                    data-k={`meeting-pick-row-${item.id}`}
                  >
                    <button
                      type="button"
                      className="mtg-pick-main"
                      disabled={!selectable}
                      aria-pressed={isSelected}
                      onClick={() => setSelectedId(isSelected ? null : item.id)}
                    >
                      <time dateTime={item.start}>{time}</time>
                      <span className="mtg-pick-title" title={item.title}>{item.title}</span>
                    </button>
                    <label className="upcoming-choice mtg-pick-skip">
                      <input type="checkbox" data-k={`meeting-pick-skip-${item.id}`} checked={Boolean(item.skipped)} disabled={!!saving} onChange={() => void skip(item, !item.skipped)} />
                      <span>{t('不用參加')}</span>
                    </label>
                    {item.skipped ? null : (
                      <>
                        {item.auto ? (
                          <div className="mtg-pick-status" data-k={`meeting-pick-status-${item.id}`}>
                            {!isRunning ? (
                              <span>{item.join_at ? t('{time} 自動加入', { time: joinTime(item) }) : t('自動加入')}</span>
                            ) : item.guest ? (
                              <span>{t('等它加入，最多約 1 分鐘')}</span>
                            ) : null}
                            <span className="mtg-pick-role-tag">{itemRoleName}</span>
                            <button
                              type="button"
                              className="btn mtg-pick-cancel"
                              data-k={`meeting-pick-cancel-${item.id}`}
                              disabled={!!saving}
                              onClick={() => void update(item, false, itemRoleId)}
                            >
                              {t('取消')}
                            </button>
                          </div>
                        ) : null}
                        {!item.auto && item.auto_bot_id ? (
                          <small className="mtg-pick-warn upcoming-conflict" data-k={`meeting-pick-conflict-${item.id}`}>
                            {t('目前由 {name} 自動加入，勾選會改由此 Bot', { name: otherBotName(item.auto_bot_id) })}
                          </small>
                        ) : null}
                        {guestBlocked ? (
                          <small className="mtg-pick-warn upcoming-guest-warn" data-k={`meeting-pick-guest-warn-${item.id}`} role="alert">
                            {t('訪客無法加入，請開放訪客或手動處理')}
                          </small>
                        ) : null}
                        {!item.auto && !item.guest ? <small className="mtg-pick-warn">{t('訪客連結還沒開，請先到會議裡打開')}</small> : null}
                        {reason ? <small className="mtg-pick-warn">{reason}</small> : null}
                      </>
                    )}
                  </div>
                )
              })}
            </div>
          )}
          {upcomingError ? (
            <div className="mtg-inline-error" role="alert">
              <span>{t('無法更新自動加入設定')}</span>
            </div>
          ) : null}
        </div>
      </div>

      {selectedItem ? (
        <label className="mtg-silent">
          <input type="checkbox" data-k="meeting-join-silent" checked={silent} onChange={(e) => setSilent(e.target.checked)} />
          <span>{t('靜音加入（先不開啟聽取與發言）')}</span>
        </label>
      ) : null}

      <p className="mtg-note" data-k="meeting-self-note">
        {t('{name}就是這個 Bot 本人，聽到的要求會真的去做。會議中的任何人都能向它提出要求。', { name })}
      </p>

      <div className="vc-controls mtg-form-actions">
        <button
          type="button"
          className="btn vc-ended-btn"
          onClick={minimizeMeetingSheet}
        >
          {t('取消')}
        </button>
        <button type="submit" className="btn primary vc-ended-btn" data-k="meeting-submit" disabled={joinDisabled}>
          {submitLabel}
        </button>
      </div>
    </form>
  )
}
