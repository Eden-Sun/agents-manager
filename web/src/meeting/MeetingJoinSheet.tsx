import { useEffect, useRef, useState, type FormEvent } from 'react'
import { useT } from '../lib/i18n'
import { fmtTime, useUserTimeZone } from '../lib/userTime'
import { useMeetingEntry } from './entry'
import { joinMeetingAction, minimizeMeetingSheet, prepareMeetingBrowser, useMeetingStore } from './store'
import { isHttpsLink, type MeetingRoleId } from './types'
import { meetingCodeMessage } from './copy'
import { useUpcomingMeetings } from './useUpcomingMeetings'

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
  const retryDraft = useMeetingStore((s) => s.retryDraft)
  const busy = useMeetingStore((s) => s.busy)
  const localError = useMeetingStore((s) => s.localError)
  const { items, loaded, now, saving, error: upcomingError, update } = useUpcomingMeetings(botId)

  const initialDraft = retryDraft?.botId === botId ? retryDraft : null
  const [roleId, setRoleId] = useState<MeetingRoleId>(loadSavedRole)
  const [selectedId, setSelectedId] = useState<string | null>(null)
  const [manualLinkOpen, setManualLinkOpen] = useState<boolean | null>(() => (initialDraft ? true : null))
  const [link, setLink] = useState(() => initialDraft?.link ?? '')
  const [password, setPassword] = useState('')
  const [formError, setFormError] = useState<string | null>(null)
  const pwRef = useRef<HTMLInputElement>(null)
  const focusPasswordOnMount = useRef(Boolean(initialDraft))

  const joining = useRef(false)
  const prepared = useRef(false)
  const activeRole = roles.find((r) => r.id === roleId) ?? roles[0]
  const name = activeRole.name

  const hasList = Boolean(items && items.length > 0)
  const linkOpen = manualLinkOpen ?? (loaded && !hasList)
  const selectedItem = !linkOpen && items ? items.find((m) => m.id === selectedId && !m.auto) ?? null : null
  const selectedIsRunning = selectedItem ? Date.parse(selectedItem.start) <= now : false
  const selectedTime = selectedItem ? fmtTime(new Date(selectedItem.start), { hour: '2-digit', minute: '2-digit', hour12: false }) : ''
  const needBrowser = linkOpen || Boolean(selectedItem?.guest && selectedIsRunning)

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
    } else if (!needBrowser && prepared.current && !joining.current) {
      prepared.current = false
      prepareMeetingBrowser(botId, false)
    }
  }, [botId, needBrowser])

  useEffect(() => {
    return () => {
      if (prepared.current && !joining.current) {
        prepared.current = false
        prepareMeetingBrowser(botId, false)
      }
    }
  }, [botId])

  const hasLink = link.trim().length > 0
  const hasPassword = password.trim().length > 0

  useEffect(() => {
    if (focusPasswordOnMount.current) pwRef.current?.focus()
    return () => setPassword('')
  }, [])

  const disabledReason = linkOpen
    ? !hasLink && !hasPassword
      ? t('請先輸入會議連結與密碼。')
      : !hasLink
        ? t('請先輸入會議連結。')
        : !hasPassword
          ? t('請先輸入會議密碼。')
          : null
    : null

  const submitLabel = selectedItem
    ? selectedIsRunning
      ? t('加入')
      : t('{time} 自動加入', { time: selectedTime })
    : busy
      ? t('加入中…')
      : t('加入')

  const joinDisabled = selectedItem ? Boolean(saving) : linkOpen ? busy || !hasPassword : true

  const onSubmit = async (e: FormEvent) => {
    e.preventDefault()
    if (selectedItem) {
      const ok = await update(selectedItem, true, roleId)
      if (ok) setSelectedId(null)
      return
    }
    if (!linkOpen) return
    if (!hasPassword) {
      setFormError(t('請輸入有效的會議密碼。'))
      return
    }
    const trimmed = link.trim()
    if (!isHttpsLink(trimmed)) {
      setFormError(t('請輸入有效的 https:// 會議連結。'))
      return
    }
    setFormError(null)
    joining.current = true
    const ok = await joinMeetingAction(botId, {
      link: trimmed,
      password,
      role: roleId,
    })
    if (ok) {
      setPassword('')
    } else {
      joining.current = false
    }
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
                const selectable = !item.auto
                const isSelected = selectedItem?.id === item.id
                const reason = item.failure && meetingCodeMessage(item.failure, t, itemRoleName, true)
                return (
                  <div
                    key={item.id}
                    className={`mtg-pick-row${isSelected ? ' selected' : ''}`}
                    data-k={`meeting-pick-row-${item.id}`}
                  >
                    <button
                      type="button"
                      className="mtg-pick-main"
                      disabled={!selectable}
                      aria-pressed={isSelected}
                      onClick={() => {
                        setSelectedId(isSelected ? null : item.id)
                        setManualLinkOpen(false)
                      }}
                    >
                      <time dateTime={item.start}>{time}</time>
                      <span className="mtg-pick-title" title={item.title}>{item.title}</span>
                    </button>
                    {item.auto ? (
                      <div className="mtg-pick-status" data-k={`meeting-pick-status-${item.id}`}>
                        {!isRunning ? (
                          <span>{t('{time} 自動加入', { time })}</span>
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
                    {!item.guest ? <small className="mtg-pick-warn">{t('訪客連結還沒開，請先到會議裡打開')}</small> : null}
                    {reason ? <small className="mtg-pick-warn">{reason}</small> : null}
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

        {hasList ? (
          <button
            type="button"
            className="mtg-link-toggle"
            data-k="meeting-link-toggle"
            aria-expanded={linkOpen}
            onClick={() => {
              const next = !linkOpen
              setManualLinkOpen(next)
              if (next) setSelectedId(null)
            }}
          >
            {t('改用連結加入')}
          </button>
        ) : null}

        {linkOpen ? (
          <>
            <div className="mtg-cred-row">
              <label className="mtg-field">
                <span className="mtg-label">{t('會議連結')}</span>
                <input
                  type="url"
                  name="meeting-link"
                  autoComplete="off"
                  spellCheck={false}
                  placeholder="https://…"
                  value={link}
                  onFocus={(e) => e.currentTarget.scrollIntoView({ block: 'nearest' })}
                  onChange={(e) => {
                    setLink(e.target.value)
                    if (formError) setFormError(null)
                  }}
                  required
                />
              </label>

              <label className="mtg-field">
                <span className="mtg-label">{t('會議密碼（不會儲存）')}</span>
                <input
                  ref={pwRef}
                  type="password"
                  name="meeting-password"
                  autoComplete="off"
                  value={password}
                  onFocus={(e) => e.currentTarget.scrollIntoView({ block: 'nearest' })}
                  onChange={(e) => {
                    setPassword(e.target.value)
                    if (formError) setFormError(null)
                  }}
                  required
                />
              </label>
            </div>

            {formError || localError ? (
              <div className="mtg-inline-error" role="alert">
                <span>{formError ?? meetingCodeMessage(localError?.code, t, name, true, localError?.message)}</span>
              </div>
            ) : null}
          </>
        ) : null}
      </div>

      {disabledReason ? (
        <p className="mtg-join-hint" role="status" data-k="meeting-join-hint">
          {disabledReason}
        </p>
      ) : null}

      <p className="mtg-note" data-k="meeting-self-note">
        {t('{name}就是這個 Bot 本人，聽到的要求會真的去做。會議中的任何人都能向它提出要求。', { name })}
      </p>

      <div className="vc-controls mtg-form-actions">
        <button
          type="button"
          className="btn vc-ended-btn"
          onClick={() => {
            setPassword('')
            minimizeMeetingSheet()
          }}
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
