import { useEffect, useRef, useState, type FormEvent } from 'react'
import { useT } from '../lib/i18n'
import { useMeetingEntry } from './entry'
import { joinMeetingAction, minimizeMeetingSheet, prepareMeetingBrowser, useMeetingStore } from './store'
import { isHttpsLink, type MeetingRoleId } from './types'
import { meetingCodeMessage } from './copy'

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
  const roles = useMeetingEntry((s) => s.roles)
  const retryDraft = useMeetingStore((s) => s.retryDraft)
  const busy = useMeetingStore((s) => s.busy)
  const localError = useMeetingStore((s) => s.localError)

  const initialDraft = retryDraft?.botId === botId ? retryDraft : null
  const [roleId, setRoleId] = useState<MeetingRoleId>(loadSavedRole)
  const [link, setLink] = useState(() => initialDraft?.link ?? '')
  const [password, setPassword] = useState('')
  const [formError, setFormError] = useState<string | null>(null)
  const pwRef = useRef<HTMLInputElement>(null)
  const focusPasswordOnMount = useRef(Boolean(initialDraft))

  const joining = useRef(false)
  const activeRole = roles.find((r) => r.id === roleId) ?? roles[0]
  const name = activeRole.name

  const pickRole = (id: MeetingRoleId) => {
    setRoleId(id)
    try {
      window.localStorage.setItem(ROLE_STORAGE_KEY, id)
    } catch {
    }
  }

  useEffect(() => {
    prepareMeetingBrowser(botId, true)
    return () => {
      if (!joining.current) prepareMeetingBrowser(botId, false)
    }
  }, [botId])

  const hasLink = link.trim().length > 0
  const hasPassword = password.trim().length > 0

  useEffect(() => {
    if (focusPasswordOnMount.current) pwRef.current?.focus()
    return () => setPassword('')
  }, [])

  const disabledReason =
    !hasLink && !hasPassword
      ? t('請先輸入會議連結與密碼。')
      : !hasLink
        ? t('請先輸入會議連結。')
        : !hasPassword
          ? t('請先輸入會議密碼。')
          : null

  const joinDisabled = busy || !hasPassword

  const onSubmit = async (e: FormEvent) => {
    e.preventDefault()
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
          {busy ? t('加入中…') : t('加入')}
        </button>
      </div>
    </form>
  )
}
